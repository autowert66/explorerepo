// Command explorerepo lets an agent explore a remote git repository without
// cloning it: Git protocol v2 over https or ssh, lazy filtered
// fetches, and an embedded read-only shell over the commit's virtual tree.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/autowert66/explorerepo/internal/builtins"
	"github.com/autowert66/explorerepo/internal/color"
	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/object"
	"github.com/autowert66/explorerepo/internal/pack"
	"github.com/autowert66/explorerepo/internal/protocol"
	"github.com/autowert66/explorerepo/internal/repo"
	"github.com/autowert66/explorerepo/internal/repospec"
	"github.com/autowert66/explorerepo/internal/shell"
	"github.com/autowert66/explorerepo/internal/transport"
	"github.com/autowert66/explorerepo/internal/vfs"
)

const (
	exitSetup       = 128
	exitInternal    = 70
	defaultMaxFetch = 256 << 20
)

// byteSize is a flag.Value accepting K/M/G suffixes.
type byteSize int64

func (b *byteSize) String() string { return strconv.FormatInt(int64(*b), 10) }
func (b *byteSize) Set(s string) error {
	orig := s
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	for suffix, m := range map[string]int64{"K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30} {
		if strings.HasSuffix(s, suffix) {
			mult, s = m, strings.TrimSuffix(s, suffix)
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return fmt.Errorf("invalid size %q: want a size like 512M or 2G", orig)
	}
	*b = byteSize(n * mult)
	return nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) (status int) {
	// A panic on hostile repository data must become an error, not a crash.
	// Builtins are guarded individually; this catches the setup and network
	// paths that run before the shell.
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintf(stderr, "explorerepo: internal error: %v\n", v)
			status = exitInternal
		}
	}()
	if len(args) > 0 && args[0] == "mcp" {
		return mcpCmd(args[1:], stdout, stderr)
	}
	fl := flag.NewFlagSet("explorerepo", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {} // printed after Parse, to stdout for --help
	var (
		repoArg    = fl.String("repo", os.Getenv("EXPLOREREPO_REPO"), "repository")
		rev        = fl.String("rev", "", "revision")
		script     = fl.String("c", "", "script")
		refresh    = fl.Bool("refresh", false, "ignore cached refs")
		noCache    = fl.Bool("no-cache", false, "memory-only cache")
		noMux      = fl.Bool("no-mux", false, "disable ssh ControlMaster")
		forceHTTPS = fl.Bool("https", false, "alias for --transport https")
		noHTTPS    = fl.Bool("no-https", false, "alias for --transport ssh")
		transFlag  = fl.String("transport", "", "auto, https or ssh")
		authFlag   = fl.String("auth", "", "auto, none or git")
		maxOutput  = byteSize(200 << 10)
		maxFetch   = byteSize(defaultMaxFetch)
		maxFiles   = fl.Int("max-files", 20000, "max files per content scan")
		timeout    = fl.Duration("timeout", 60*time.Second, "overall timeout")
		version    = fl.Bool("version", false, "print the version")
		check      = fl.Bool("check", false, "check each transport against the repository")
		colorMode  = fl.String("color", color.Auto, "auto, always or never")
	)
	fl.StringVar(rev, "hash", "", "alias for --rev")
	fl.Var(&maxOutput, "max-output", "max stdout bytes")
	fl.Var(&maxFetch, "max-fetch", "max pack bytes fetched")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// `--help TOPIC` shows that topic; bare --help is the short usage,
			// the same text a bare invocation prints.
			out := color.Styler{On: color.Enabled(stdout, *colorMode)}
			if topic := fl.Args(); len(topic) > 0 {
				return printHelp(stdout, out, topic)
			}
			fmt.Fprint(stdout, out.Help(usage)) // requested output, not an error
			return 0
		}
		fmt.Fprint(stderr, color.Styler{On: color.Enabled(stderr, color.Auto)}.Help(usage))
		return exitSetup
	}
	rest := fl.Args()
	mode, err := color.ParseMode(*colorMode)
	if err != nil {
		fmt.Fprintf(stderr, "explorerepo: %v\n", err)
		return 2
	}
	outC, errC := color.Styler{On: color.Enabled(stdout, mode)}, color.Styler{On: color.Enabled(stderr, mode)}

	if *version || len(rest) == 1 && rest[0] == "version" {
		fmt.Fprint(stdout, builtins.Version())
		return 0
	}
	if len(rest) > 0 && rest[0] == "help" {
		return printHelp(stdout, outC, rest[1:])
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, errC.Err("explorerepo:")+" "+format+"\n", a...)
		return exitSetup
	}
	if len(rest) > 0 && rest[0] == "cache" {
		return cacheCmd(rest[1:], *noCache, stdout, stderr)
	}
	if *repoArg == "" {
		fail("--repo is required (or set EXPLOREREPO_REPO)")
		fmt.Fprint(stderr, errC.Help(usage))
		return 2 // usage error, not a setup error
	}
	spec, err := repospec.Parse(*repoArg)
	if err != nil {
		return fail("%v", err)
	}
	if *forceHTTPS && *noHTTPS {
		fmt.Fprintln(stderr, "explorerepo: --https and --no-https are mutually exclusive")
		return 2
	}

	flagTransport, flagAuth := *transFlag, *authFlag
	if flagTransport != "" {
		if flagTransport, err = config.ParseTransport(flagTransport); err != nil {
			fmt.Fprintf(stderr, "explorerepo: --transport: %v\n", err)
			return 2
		}
	}
	if flagAuth != "" {
		if flagAuth, err = config.ParseAuth(flagAuth); err != nil {
			fmt.Fprintf(stderr, "explorerepo: --auth: %v\n", err)
			return 2
		}
	}
	for _, alias := range []struct {
		on        bool
		name, val string
	}{{*forceHTTPS, "--https", config.HTTPS}, {*noHTTPS, "--no-https", config.SSH}} {
		if !alias.on {
			continue
		}
		if flagTransport != "" && flagTransport != alias.val {
			fmt.Fprintf(stderr, "explorerepo: %s conflicts with --transport %s\n", alias.name, flagTransport)
			return 2
		}
		flagTransport = alias.val
	}
	set, err := config.Resolve(flagTransport, flagAuth, os.Getenv)
	if err != nil {
		return fail("%v", err)
	}
	if !spec.Local {
		if err := set.Check(); err != nil {
			return fail("%v", err)
		}
	}
	key := cacheKey(spec, set)

	if *check {
		return checkCmd(context.Background(), spec, *rev, key, buildTransports(spec, set, *noMux, os.Getenv, nil), *timeout, stdout, outC)
	}

	st, err := openCache(*noCache)
	if err != nil {
		return fail("%v", err)
	}
	defer st.Close()
	var logf func(string, ...any)
	if os.Getenv("EXPLOREREPO_DEBUG") != "" {
		logf = func(f string, a ...any) { fmt.Fprintf(stderr, "[debug] "+f+"\n", a...) }
	}

	tr := combine(buildTransports(spec, set, *noMux, os.Getenv, logf), logf)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	if len(rest) > 0 && rest[0] == "debug" {
		return debugCmd(ctx, tr, rest[1:], stdout, stderr, int64(maxFetch))
	}

	r := repo.New(repo.Config{
		Transport: tr, Store: st, CacheKey: key, Display: spec.Display,
		MaxFetch: int64(maxFetch), Refresh: *refresh, Logf: logf,
	})
	defer r.Close()
	if err := r.Open(ctx, *rev); err != nil {
		return fail("%v", err)
	}
	fsys := vfs.New(r)
	fsys.Warn = func(m string) { fmt.Fprintf(stderr, "%s %s\n", errC.Yellow("explorerepo: warning:"), m) }

	name := spec.Display
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	opt := shell.Options{
		Repo: r, FS: fsys, Stdin: stdin, Stdout: stdout, Stderr: stderr, MaxOutput: int64(maxOutput),
		Color: outC.On, Human: color.IsTerminal(stdout),
		Cfg: &builtins.Config{MaxFiles: *maxFiles, RepoName: name, Rev: *rev},
	}

	var res shell.Result
	switch {
	case *script != "":
		res = shell.Run(ctx, opt, *script)
	case len(rest) > 0:
		res = shell.RunCommand(ctx, opt, rest)
	default:
		if isTerminal(stdin) {
			return fail("no command given: pass CMD [ARGS...], -c 'SCRIPT', or pipe a script on stdin (try: explorerepo --repo %s ls)", *repoArg)
		}
		b, err := io.ReadAll(stdin)
		if err != nil {
			return fail("reading script: %v", err)
		}
		opt.Stdin = strings.NewReader("")
		res = shell.Run(ctx, opt, string(b))
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && res.Status == 0 && !res.Truncated {
		// a command swallowed the cancellation; make the timeout visible
		fmt.Fprintln(stderr, "explorerepo: timed out")
		return 124
	}
	return res.Status
}

// printHelp writes the manual or the requested topic and returns the exit
// status: 0, or 2 for a name that is not a topic or command.
func printHelp(w io.Writer, s color.Styler, args []string) int {
	text, ok := builtins.Help(args)
	fmt.Fprint(w, builtins.HelpStyled(s, args, text, ok))
	if !ok {
		return 2
	}
	return 0
}

// isTerminal reports whether r is an interactive terminal (nothing to read as a script).
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func debugCmd(ctx context.Context, tr transport.Transport, args []string, stdout, stderr io.Writer, maxFetch int64) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: explorerepo --repo SPEC debug lsrefs [PREFIX...] | fetch OID [--filter F] [--deepen N]")
		return exitSetup
	}
	if maxFetch <= 0 {
		maxFetch = defaultMaxFetch
	}
	c, err := protocol.Dial(ctx, tr)
	if err != nil {
		fmt.Fprintf(stderr, "explorerepo: %v\n", err)
		return exitSetup
	}
	defer c.Close()
	switch args[0] {
	case "caps":
		for k, v := range c.Caps.Raw {
			fmt.Fprintf(stdout, "%s=%s\n", k, v)
		}
	case "lsrefs":
		refs, err := c.LsRefs(ctx, args[1:])
		if err != nil {
			fmt.Fprintf(stderr, "explorerepo: %v\n", err)
			return exitSetup
		}
		for _, r := range refs {
			fmt.Fprintf(stdout, "%s %s", r.OID, r.Name)
			if r.SymrefTarget != "" {
				fmt.Fprintf(stdout, " symref-target:%s", r.SymrefTarget)
			}
			if !r.Peeled.IsZero() {
				fmt.Fprintf(stdout, " peeled:%s", r.Peeled)
			}
			fmt.Fprintln(stdout)
		}
	case "fetch":
		fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
		filter := fs.String("filter", "", "filter spec")
		deepen := fs.Int("deepen", 0, "deepen")
		var oids []string
		for len(args) > 1 {
			args = args[1:]
			if strings.HasPrefix(args[0], "-") {
				if err := fs.Parse(args); err != nil {
					return exitSetup
				}
				args = append([]string{"fetch"}, fs.Args()...)
				continue
			}
			oids = append(oids, args[0])
			args = append([]string{"fetch"}, args[1:]...)
		}
		var wants []object.OID
		for _, s := range oids {
			o, err := object.ParseOID(s)
			if err != nil {
				fmt.Fprintf(stderr, "explorerepo: %v\n", err)
				return exitSetup
			}
			wants = append(wants, o)
		}
		res, err := c.Fetch(ctx, protocol.FetchReq{Wants: wants, Filter: *filter, Deepen: *deepen, MaxBytes: maxFetch}, func(o pack.Raw) error {
			fmt.Fprintf(stdout, "%s %s %d\n", o.OID, o.Type, len(o.Data))
			return nil
		})
		if err != nil {
			fmt.Fprintf(stderr, "explorerepo: %v\n", err)
			return exitSetup
		}
		fmt.Fprintf(stdout, "# %d objects, %d pack bytes\n", res.Objects, res.PackBytes)
	default:
		fmt.Fprintf(stderr, "explorerepo: unknown debug command %q\n", args[0])
		return exitSetup
	}
	return 0
}

const usage = `explorerepo: read or search a remote git repo without cloning it (read-only shell, HTTPS or ssh).

usage: explorerepo --repo SPEC [--rev REV] [options] -c 'SCRIPT'
       explorerepo --repo SPEC [--rev REV] [options] CMD [ARGS...]
       explorerepo --repo SPEC [--rev REV] [options] < script.sh

SPEC:    owner/repo (GitHub), gitlab.com/group/repo, gist:ID, any https:// ssh:// git@ URL, local path
options: --rev (alias --hash)  --refresh  --no-cache  --no-mux
         --transport auto|https|ssh (auto)  --auth auto|none|git (auto)  [--https, --no-https: aliases]
         --max-output BYTES (200K)  --max-fetch BYTES (256M)
         --max-files N (20000)  --timeout DUR (60s)  --color WHEN (auto)  --version
         --check   test each transport against SPEC step by step (does my host work?)
env:     EXPLOREREPO_REPO  EXPLOREREPO_TRANSPORT  EXPLOREREPO_AUTH  EXPLOREREPO_CONFIG
         EXPLOREREPO_TOKEN  GH_TOKEN/GITHUB_TOKEN  GITLAB_TOKEN  (HTTPS credentials, see 'help repos')
         EXPLOREREPO_CACHE  EXPLOREREPO_CACHE_MAX  EXPLOREREPO_DEBUG=1  NO_COLOR

more:    explorerepo help          shell commands and their flags
         explorerepo help flags    the command-line options
         explorerepo help repos    supported hosts, URL forms, private repos
         explorerepo help agents   the line to add to AGENTS.md / CLAUDE.md
         explorerepo mcp           serve the shell as an MCP server (stdio, or --http ADDR); 'help mcp'
         explorerepo help about    version, source, cache, exit codes
         explorerepo cache         cache size; 'cache gc' trims it, 'cache clear' empties it
`
