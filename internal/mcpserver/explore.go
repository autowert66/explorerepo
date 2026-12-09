// Package mcpserver serves explorerepo's read-only shell as a Model Context
// Protocol tool, for clients that have no shell of their own. One tool,
// "explore", opens a remote repository at one commit and runs a script in the
// embedded shell. The set of repositories a caller may reach is fixed by the
// operator's policy; nothing the caller sends can widen it.
package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/autowert66/explorerepo/internal/builtins"
	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/credential"
	"github.com/autowert66/explorerepo/internal/policy"
	"github.com/autowert66/explorerepo/internal/repo"
	"github.com/autowert66/explorerepo/internal/repospec"
	"github.com/autowert66/explorerepo/internal/shell"
	"github.com/autowert66/explorerepo/internal/store"
	"github.com/autowert66/explorerepo/internal/transport"
	"github.com/autowert66/explorerepo/internal/vfs"
)

// Config is everything a Server needs. Client and Store are shared by every
// call and must be safe for concurrent use; Store is not closed by Server.
type Config struct {
	Policy *policy.Policy
	// Auth is config.None (public repositories only) or config.Auto (send a
	// credential from the environment or netrc when one is found).
	Auth   string
	Getenv func(string) string
	Client *http.Client
	Store  *store.Store

	RefsTTL       time.Duration // how long resolved refs are reused (0 = repo default)
	MaxConcurrent int           // calls running at once; others wait (0 = 8)
	Timeout       time.Duration // per call, including the wait for a slot (0 = 60s)
	MaxOutput     int64         // bytes of stdout per call (0 = 200 KiB)
	MaxFetch      int64         // pack bytes fetched per call (0 = repo default)
	MaxFiles      int           // files per recursive content scan (0 = 20000)
	Logf          func(format string, args ...any)
}

// Server runs explore calls. It is safe for concurrent use.
type Server struct {
	cfg   Config
	sem   chan struct{}
	calls inflight

	down       context.Context // cancelled by Shutdown
	cancelDown context.CancelFunc
	active     atomic.Int64 // calls inside Explore, including those waiting for a slot
}

// Input is the argument of the explore tool.
type Input struct {
	Repo   string `json:"repo" jsonschema:"repository: owner/repo (GitHub), host/path such as gitlab.com/group/project, an https URL, or gist:ID"`
	Script string `json:"script" jsonschema:"shell script to run over the repository, e.g. 'ls; cat README.md'; run 'help' for the command list"`
	Rev    string `json:"rev,omitempty" jsonschema:"branch, tag, refs/... name or full 40-hex commit id; default is the repository's HEAD"`
}

// Result is the outcome of one call. IsError marks a failure to open the
// repository (bad spec, refused by policy, not found, no free slot); a script
// that runs and exits nonzero is a normal result with the status in Text.
type Result struct {
	Text    string
	IsError bool
}

const (
	defaultConcurrent = 8
	defaultTimeout    = 60 * time.Second
	defaultMaxOutput  = 200 << 10
	maxStderr         = 32 << 10
)

// New checks the configuration and returns a Server. Credentials are sent to
// whichever host a caller names, so --auth auto needs an allowlist.
func New(cfg Config) (*Server, error) {
	if cfg.Policy == nil || cfg.Client == nil || cfg.Store == nil {
		return nil, errors.New("mcpserver: Policy, Client and Store are required")
	}
	switch cfg.Auth {
	case "":
		cfg.Auth = config.None
	case config.None, config.Auto:
	default:
		return nil, fmt.Errorf("auth %q is not available in server mode (want none or auto)", cfg.Auth)
	}
	if cfg.Getenv == nil {
		cfg.Getenv = func(string) string { return "" }
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = defaultConcurrent
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.MaxOutput <= 0 {
		cfg.MaxOutput = defaultMaxOutput
	}
	if cfg.MaxFiles <= 0 {
		cfg.MaxFiles = 20000
	}
	s := &Server{cfg: cfg, sem: make(chan struct{}, cfg.MaxConcurrent)}
	s.down, s.cancelDown = context.WithCancel(context.Background())
	return s, nil
}

// Running is the number of calls in progress, including those waiting for a
// free slot.
func (s *Server) Running() int { return int(s.active.Load()) }

// Shutdown cancels every call now and any started later: each returns an
// error result saying the server is stopping instead of leaving its client
// without a reply.
func (s *Server) Shutdown() { s.cancelDown() }

func (s *Server) logf(f string, a ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(f, a...)
	}
}

// Explore opens the repository and runs the script. It waits for a free slot,
// honors ctx, and turns a panic into an error result.
func (s *Server) Explore(ctx context.Context, in Input) (res Result) {
	s.active.Add(1)
	defer s.active.Add(-1)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	ctx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	defer context.AfterFunc(s.down, func() { cancelCause(errShutdown) })()
	start := time.Now()
	slotted, ran := false, false // holding a call slot; the script has started
	defer func() {
		if v := recover(); v != nil {
			res = Result{Text: fmt.Sprintf("explorerepo: internal error: %v", v), IsError: true}
		}
		if res.IsError && slotted && !ran && errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			res = Result{Text: fmt.Sprintf("explorerepo: timed out after %v", s.cfg.Timeout), IsError: true}
		}
		outcome := "error=false"
		if res.IsError {
			outcome = "error: " + reason(res.Text)
		}
		s.logf("explore %s rev=%q: %v, %s", in.Repo, in.Rev, time.Since(start).Round(time.Millisecond), outcome)
	}()

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
		slotted = true
	case <-ctx.Done():
		return Result{Text: "explorerepo: server is busy; no free slot before the call's time limit", IsError: true}
	}

	defer s.calls.add(cancelCause)()
	defer func() {
		switch {
		case errors.Is(context.Cause(ctx), errMemory):
			res = Result{Text: "explorerepo: memory limit exceeded; the call was cancelled. Narrow the script.", IsError: true}
		case errors.Is(context.Cause(ctx), errShutdown):
			res = Result{Text: "explorerepo: the server is shutting down; the call was cancelled. Retry later.", IsError: true}
		}
	}()

	spec, err := repospec.Parse(in.Repo)
	if err != nil {
		return failure(err)
	}
	target, err := s.cfg.Policy.Check(spec)
	if err != nil {
		return failure(err)
	}
	tr, key := s.transport(spec, target)
	r := repo.New(repo.Config{
		Transport: tr, Store: s.cfg.Store, CacheKey: key, Display: target.Host + "/" + target.Path,
		MaxFetch: s.cfg.MaxFetch, RefsTTL: s.cfg.RefsTTL,
		// With credentials the store may hold another, private repository's
		// objects: a commit id alone must not unlock them.
		VerifyOID: s.cfg.Auth == config.Auto,
	})
	defer r.Close()
	if err := r.Open(ctx, in.Rev); err != nil {
		if ctx.Err() != nil {
			return Result{Text: fmt.Sprintf("explorerepo: timed out after %v", s.cfg.Timeout), IsError: true}
		}
		return failure(err)
	}
	// Whatever the script left in the store is flushed by the server's own
	// Close; flushing here keeps a long-running process from holding it.
	defer s.cfg.Store.Flush()

	var stdout bytes.Buffer
	stderr := &cappedBuffer{max: maxStderr}
	fsys := vfs.New(r)
	fsys.Warn = func(m string) { fmt.Fprintf(stderr, "explorerepo: warning: %s\n", m) }
	name := target.Path[strings.LastIndex(target.Path, "/")+1:]
	ran = true
	out := shell.Run(ctx, shell.Options{
		Repo: r, FS: fsys, Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: stderr, MaxOutput: s.cfg.MaxOutput,
		Cfg: &builtins.Config{MaxFiles: s.cfg.MaxFiles, RepoName: name, Rev: in.Rev, Hosted: true},
	}, in.Script)
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded) && errors.Is(context.Cause(ctx), context.DeadlineExceeded)
	if timedOut && !out.Truncated {
		// A fetch cut short by the deadline fails with transport noise; the
		// time limit is the cause worth reporting.
		stderr.Reset()
		fmt.Fprintf(stderr, "explorerepo: timed out after %v\n", s.cfg.Timeout)
		out.Status = 124
	}
	return Result{Text: format(stdout.String(), stderr.String(), out.Status), IsError: timedOut}
}

const stderrMarker = "--- stderr ---"

// reason is the first line of an error result, without the "explorerepo: "
// prefix and cut to a length that suits a log line.
func reason(text string) string {
	line := ""
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" && l != stderrMarker {
			line = l
			break
		}
	}
	line = strings.TrimPrefix(line, "explorerepo: ")
	if len(line) > 300 {
		line = line[:300] + "..."
	}
	return line
}

func failure(err error) Result {
	msg := err.Error()
	if !strings.HasPrefix(msg, "explorerepo:") {
		msg = "explorerepo: " + msg
	}
	return Result{Text: msg, IsError: true}
}

// format lays out a result: stdout, then stderr under a marker, then the exit
// status when it is not zero.
func format(stdout, stderr string, status int) string {
	var b strings.Builder
	b.WriteString(stdout)
	if stderr != "" {
		if b.Len() > 0 && !strings.HasSuffix(stdout, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(stderrMarker + "\n")
		b.WriteString(stderr)
		if !strings.HasSuffix(stderr, "\n") {
			b.WriteByte('\n')
		}
	}
	if status != 0 {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "[exit %d]\n", status)
	}
	if b.Len() == 0 {
		return "(no output)"
	}
	return b.String()
}

// transport builds the HTTPS transport for a checked target and the refs cache
// key. Calls that may send a credential get a key of their own, so refs listed
// anonymously and with a credential are never mixed.
func (s *Server) transport(spec *repospec.Spec, t policy.Target) (transport.Transport, string) {
	h := transport.HTTP{Host: t.Host, Path: "/" + t.Path + ".git", Client: s.cfg.Client}
	sum := sha1.Sum([]byte(t.Key()))
	key := hex.EncodeToString(sum[:8])
	if s.cfg.Auth == config.None {
		h.NoCredHint = "this server serves public repositories only"
		return h, key
	}
	key += "-auth"
	if c := credential.Find(t.Host, s.cfg.Getenv); c != nil {
		h.Cred = c
	} else {
		h.NoCredHint = "this server has no credential for " + t.Host
	}
	return h, key
}

// cappedBuffer keeps the first max bytes written and discards the rest.
type cappedBuffer struct {
	mu  sync.Mutex
	b   bytes.Buffer
	max int
}

func (c *cappedBuffer) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.b.Reset()
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.b.Len(); room > 0 {
		c.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}
