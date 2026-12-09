package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/autowert66/explorerepo/internal/builtins"
	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/mcpserver"
	"github.com/autowert66/explorerepo/internal/policy"
	"github.com/autowert66/explorerepo/internal/store"
)

// Environment variables that set the server's policy. The CLI's own settings
// (EXPLOREREPO_AUTH, the config file) are deliberately not consulted: they
// describe one user's machine, not what strangers may be offered.
const (
	envMCPAuth      = "EXPLOREREPO_MCP_AUTH"
	envMCPAllowHost = "EXPLOREREPO_MCP_ALLOW_HOST"
	envMCPAllowRepo = "EXPLOREREPO_MCP_ALLOW_REPO"
	envMCPHTTP      = "EXPLOREREPO_MCP_HTTP"
)

// listFlag is a repeatable flag whose values may also be comma-separated.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error { *l = append(*l, s); return nil }

// mcpCmd runs "explorerepo mcp": an MCP server over stdio, or over Streamable
// HTTP with --http.
func mcpCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("explorerepo mcp", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {}
	var (
		authFlag     = fl.String("auth", os.Getenv(envMCPAuth), "none or auto")
		allowPrivate = fl.Bool("allow-private-network", false, "allow loopback, private and link-local hosts")
		cacheDir     = fl.String("cache-dir", "", "cache directory")
		noCache      = fl.Bool("no-cache", false, "memory-only cache")
		refsTTL      = fl.Duration("refs-ttl", 30*time.Second, "how long resolved refs are reused")
		concurrent   = fl.Int("max-concurrent", 8, "calls running at once")
		timeout      = fl.Duration("timeout", 60*time.Second, "time limit per call")
		maxFiles     = fl.Int("max-files", 20000, "max files per content scan")
		maxOutput    = byteSize(200 << 10)
		maxFetch     = byteSize(defaultMaxFetch)
		allowHosts   listFlag
		allowRepos   listFlag
	)
	fl.Var(&maxOutput, "max-output", "max stdout bytes per call")
	fl.Var(&maxFetch, "max-fetch", "max pack bytes fetched per call")
	fl.Var(&allowHosts, "allow-host", "host a call may reach (repeatable)")
	fl.Var(&allowRepos, "allow-repo", "repository pattern a call may open (repeatable)")
	if err := fl.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, mcpUsage)
			return 0
		}
		fmt.Fprint(stderr, mcpUsage)
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "explorerepo mcp: "+format+"\n", a...)
		return exitSetup
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(stderr, "explorerepo mcp: unexpected argument %q\n", fl.Arg(0))
		return 2
	}

	auth := config.None
	if *authFlag != "" {
		var err error
		if auth, err = config.ParseAuth(*authFlag); err != nil || auth == config.Git {
			return fail("--auth: want none or auto")
		}
	}
	hosts := append(policy.SplitList([]string{os.Getenv(envMCPAllowHost)}), policy.SplitList(allowHosts)...)
	repos := append(policy.SplitList([]string{os.Getenv(envMCPAllowRepo)}), policy.SplitList(allowRepos)...)
	pol, err := policy.New(hosts, repos)
	if err != nil {
		return fail("%v", err)
	}
	if auth == config.Auto && len(hosts) == 0 && len(repos) == 0 {
		return fail("--auth auto sends credentials to whichever host a caller names; restrict it with --allow-host or --allow-repo")
	}

	dir := *cacheDir
	if !*noCache && dir == "" {
		base, err := store.DefaultDir()
		if err != nil {
			return fail("cache dir: %v", err)
		}
		dir = filepath.Join(base, "mcp-"+auth) // credentialed and public caches never mix
	}
	max, err := store.DefaultMax()
	if err != nil {
		return fail("EXPLOREREPO_CACHE_MAX: %v", err)
	}
	if *noCache || max == 0 {
		dir = ""
	}
	st, err := store.Open(dir, 0)
	if err != nil {
		return fail("opening cache: %v", err)
	}
	st.SetMaxBytes(max)
	defer st.Close()

	logf := func(f string, a ...any) { fmt.Fprintf(stderr, "explorerepo mcp: "+f+"\n", a...) }
	srv, err := mcpserver.New(mcpserver.Config{
		Policy: pol, Auth: auth, Getenv: os.Getenv, Client: policy.NewClient(*allowPrivate), Store: st,
		RefsTTL: *refsTTL, MaxConcurrent: *concurrent, Timeout: *timeout,
		MaxOutput: int64(maxOutput), MaxFetch: int64(maxFetch), MaxFiles: *maxFiles, Logf: logf,
	})
	if err != nil {
		return fail("%v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.MCP(builtins.ModuleVersion()).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		return fail("%v", err)
	}
	return 0
}

const mcpUsage = `explorerepo mcp: serve the explore tool over the Model Context Protocol.

usage: explorerepo mcp [options]              stdio (for an MCP client that starts this command)

policy (set by the operator; callers cannot change it; HTTPS only, public hosts only):
  --auth none|auto            none (default): public repositories only. auto: send a credential from
                              the environment or netrc; needs --allow-host or --allow-repo
  --allow-host HOST           only these hosts (repeatable or comma-separated)
  --allow-repo PATTERN        only these repositories: github.com/o/r, github.com/o/*, gitlab.com/g/s/*
  --allow-private-network     also reach loopback, private and link-local addresses (off by default)
resources:
  --cache-dir DIR | --no-cache   default: the cache directory plus /mcp-AUTH
  --refs-ttl DUR (30s)  --max-concurrent N (8)  --timeout DUR (60s)
  --max-output BYTES (200K)  --max-fetch BYTES (256M)  --max-files N (20000)
env: EXPLOREREPO_MCP_AUTH  EXPLOREREPO_MCP_ALLOW_HOST  EXPLOREREPO_MCP_ALLOW_REPO  HTTPS tokens (see 'help repos')
`
