package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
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
	envMCPOrigin    = "EXPLOREREPO_MCP_ALLOW_ORIGIN"
	envMCPHTTP      = "EXPLOREREPO_MCP_HTTP"
	envMCPTrusted   = "EXPLOREREPO_MCP_TRUSTED_HOST"
)

// defaultHTTPAddr is where --http listens when given no address.
const defaultHTTPAddr = "127.0.0.1:8080"

// httpFlag is --http, whose address is optional. It reports itself as a
// boolean flag so that a bare --http parses; mcpCmd then takes a following
// argument as the address.
type httpFlag struct {
	addr string // the resolved listen address; empty when HTTP is off
	bare bool   // set without an address
}

func (f *httpFlag) String() string   { return f.addr }
func (f *httpFlag) IsBoolFlag() bool { return true }
func (f *httpFlag) Set(s string) error {
	switch s {
	case "false":
		f.addr, f.bare = "", false
		return nil
	case "true", "":
		f.addr, f.bare = defaultHTTPAddr, true
		return nil
	}
	a, err := parseHTTPAddr(s)
	f.addr, f.bare = a, false
	return err
}

// parseHTTPAddr turns PORT, :PORT, HOST, HOST:PORT or [v6]:PORT into a listen
// address. A missing host means loopback and a missing port means 8080.
func parseHTTPAddr(s string) (string, error) {
	bad := func() (string, error) {
		return "", fmt.Errorf("invalid --http address %q: want PORT, :PORT, HOST or HOST:PORT", s)
	}
	host, port := s, "8080"
	if isDigits(s) {
		host, port = "127.0.0.1", s
	} else if h, p, err := net.SplitHostPort(s); err == nil {
		host = h
		if p != "" {
			port = p
		}
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		host = s[1 : len(s)-1]
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if !isDigits(port) || len(port) > 5 || mustAtoi(port) > 65535 {
		return bad()
	}
	// A host is an IP address, localhost or a dotted name: a bare word is
	// almost certainly a typo for a port.
	if _, err := netip.ParseAddr(host); err != nil && host != "localhost" &&
		(!strings.Contains(host, ".") || strings.ContainsAny(host, " /\\:[]")) {
		return bad()
	}
	return net.JoinHostPort(host, port), nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func mustAtoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}

// listFlag is a repeatable flag whose values may also be comma-separated.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error { *l = append(*l, s); return nil }

// mcpCmd runs "explorerepo mcp": an MCP server over stdio, or over Streamable
// HTTP with --http.
func mcpCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("explorerepo mcp", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	fl.Usage = func() {}
	var (
		authFlag     = fl.String("auth", os.Getenv(envMCPAuth), "none or auto")
		allowPrivate = fl.Bool("allow-private-network", false, "allow loopback, private and link-local hosts")
		cacheDir     = fl.String("cache-dir", "", "cache directory")
		noCache      = fl.Bool("no-cache", false, "memory-only cache")
		refsTTL      = durFlag(30 * time.Second)
		concurrent   = fl.Int("max-concurrent", 8, "calls running at once")
		timeout      = durFlag(60 * time.Second)
		maxFiles     = fl.Int("max-files", 20000, "max files per content scan")
		maxOutput    = byteSize(200 << 10)
		maxFetch     = byteSize(defaultMaxFetch)
		httpOpt      httpFlag
		httpPath     = fl.String("path", "/mcp", "URL path of the MCP endpoint")
		trustAny     = fl.Bool("trust-any-host", false, "accept any Host header")
		oldTrustAny  = fl.Bool("disable-localhost-protection", false, "alias of --trust-any-host")
		trustedHosts listFlag
		allowHosts   listFlag
		allowRepos   listFlag
		allowOrigins listFlag
		noSessionID  = fl.Bool("no-session-id", false, "do not answer initialize with a session id")
	)
	fl.Var(&refsTTL, "refs-ttl", "how long resolved refs are reused")
	fl.Var(&timeout, "timeout", "time limit per call")
	maxRequest := byteSize(1 << 20)
	fl.Var(&maxRequest, "max-request", "max HTTP request body bytes")
	maxMemory := byteSize(2 << 30)
	fl.Var(&maxMemory, "max-memory", "server-wide heap limit")
	fl.Var(&maxOutput, "max-output", "max stdout bytes per call")
	fl.Var(&maxFetch, "max-fetch", "max pack bytes fetched per call")
	fl.Var(&allowHosts, "allow-host", "git host the explore tool may read (repeatable)")
	fl.Var(&allowRepos, "allow-repo", "repository pattern the explore tool may read (repeatable)")
	fl.Var(&trustedHosts, "trusted-host", "Host header to accept (repeatable)")
	fl.Var(&allowOrigins, "allow-origin", "browser origin allowed to call the endpoint (repeatable)")
	fl.Var(&httpOpt, "http", "serve Streamable HTTP, optionally on ADDR, instead of stdio")
	var envErr error
	if v := os.Getenv(envMCPHTTP); v != "" {
		if envErr = httpOpt.Set(v); envErr != nil {
			envErr = fmt.Errorf("%s: %v", envMCPHTTP, envErr)
		}
	}
	err := fl.Parse(args)
	// A bare --http stops flag parsing at a following address; take it and
	// carry on with the flags after it.
	for err == nil && httpOpt.bare && fl.NArg() > 0 && looksLikeAddr(fl.Arg(0)) {
		rest := fl.Args()[1:]
		if err = httpOpt.Set(fl.Arg(0)); err != nil {
			return usageErr(stderr, err)
		}
		err = fl.Parse(rest)
	}
	if err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, mcpUsage)
			return 0
		}
		return usageErr(stderr, err)
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "explorerepo mcp: "+format+"\n", a...)
		return exitSetup
	}
	if envErr != nil {
		return usageErr(stderr, envErr)
	}
	httpAddr := &httpOpt.addr
	if *httpAddr == "" {
		var bad string
		fl.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "trusted-host", "trust-any-host", "disable-localhost-protection", "path", "max-request", "allow-origin", "no-session-id":
				bad = f.Name
			}
		})
		if bad != "" {
			fmt.Fprintf(stderr, "explorerepo mcp: flag --%s only applies with --http\nsee explorerepo mcp --help\n", bad)
			return 2
		}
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
	if !*noCache {
		if dir == "" {
			base, err := store.DefaultDir()
			if err != nil {
				return fail("cache dir: %v", err)
			}
			dir = base
		}
		dir = filepath.Join(dir, "mcp-"+auth) // credentialed and public caches never mix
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

	trusted := append(policy.SplitList([]string{os.Getenv(envMCPTrusted)}), policy.SplitList(trustedHosts)...)
	logf := func(f string, a ...any) { fmt.Fprintf(stderr, "explorerepo mcp: "+f+"\n", a...) }
	srv, err := mcpserver.New(mcpserver.Config{
		Policy: pol, Auth: auth, Getenv: os.Getenv, Client: policy.NewClient(*allowPrivate), Store: st,
		RefsTTL: time.Duration(refsTTL), MaxConcurrent: *concurrent, Timeout: time.Duration(timeout),
		MaxOutput: int64(maxOutput), MaxFetch: int64(maxFetch), MaxFiles: *maxFiles, Logf: logf,
	})
	if err != nil {
		return fail("%v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if maxMemory > 0 {
		debug.SetMemoryLimit(int64(maxMemory))
		go srv.WatchMemory(ctx, uint64(maxMemory))
	}
	server := srv.MCP(builtins.ModuleVersion())
	if *httpAddr == "" {
		if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			return fail("%v", err)
		}
		return 0
	}
	if !strings.HasPrefix(*httpPath, "/") || *httpPath == "/healthz" {
		return fail("--path must start with / and differ from /healthz")
	}
	origins := append(policy.SplitList([]string{os.Getenv(envMCPOrigin)}), policy.SplitList(allowOrigins)...)
	cors, err := mcpserver.NewCORS(origins)
	if err != nil {
		return fail("%v", err)
	}
	if auth == config.Auto && cors.Any() {
		return fail("--allow-origin '*' with --auth auto would let any page on the web read private repositories with the server's credential; name the origins instead")
	}
	// Without credentials there is nothing a rebinding page could steal from a
	// server that reads only public repositories, so the Host check is for
	// --auth auto alone.
	hc := mcpserver.HostCheck{Enforce: auth != config.None && !*trustAny && !*oldTrustAny, Trusted: trusted}
	h := mcpserver.Handler(server, mcpserver.HandlerOptions{
		Path: *httpPath, MaxBody: int64(maxRequest), Host: hc, CORS: cors,
		SessionID: !*noSessionID, Logf: logf,
	})
	if err := serveHTTPFn(ctx, *httpAddr, *httpPath, h, time.Duration(timeout), logf, func() int {
		stop() // a second signal now ends the process at once
		n := srv.Running()
		srv.Shutdown()
		return n
	}); err != nil {
		return fail("%v", err)
	}
	return 0
}

// shutdownGrace is how long in-flight calls get to finish after SIGINT or
// SIGTERM.
// durFlag is a time.Duration flag whose error says what a duration looks like.
type durFlag time.Duration

func (d *durFlag) String() string { return time.Duration(*d).String() }
func (d *durFlag) Set(s string) error {
	v, err := time.ParseDuration(s)
	if err != nil || v < 0 {
		return fmt.Errorf("invalid duration %q: want a duration with a unit, e.g. 5s or 2m", s)
	}
	*d = durFlag(v)
	return nil
}

var flagValueErr = regexp.MustCompile(`^invalid value "(?s:.*)" for flag -(\S+): (.*)$`)

// usageErr prints a flag error in one line, with a pointer to --help, and
// returns the usage exit status. The flag package's own wording is trimmed to
// "--name: reason".
func usageErr(stderr io.Writer, err error) int {
	msg := err.Error()
	if m := flagValueErr.FindStringSubmatch(msg); m != nil {
		msg = m[2]
		if !strings.HasPrefix(msg, "invalid --") {
			msg = "--" + m[1] + ": " + msg
		}
	}
	fmt.Fprintf(stderr, "explorerepo mcp: %s\nsee explorerepo mcp --help\n", msg)
	return 2
}

// looksLikeAddr reports whether an argument that follows a bare --http is
// meant as its address rather than being a stray argument.
func looksLikeAddr(s string) bool {
	return s != "" && !strings.HasPrefix(s, "-") && !strings.ContainsAny(s, " /")
}

const shutdownGrace = 30 * time.Second

// serveHTTPFn is serveHTTP, with a seam a test uses to capture the handler
// without opening a socket.
var serveHTTPFn = serveHTTP

// serveHTTP serves h on addr until ctx is cancelled, then shuts down
// gracefully. callTimeout is the longest a call runs, which bounds how long a
// response may take to be written.
func serveHTTP(ctx context.Context, addr, path string, h http.Handler, callTimeout time.Duration, logf func(string, ...any), onStop func() int) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	hs := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      callTimeout + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- hs.Serve(ln) }()
	logf("listening on http://%s%s", ln.Addr(), path)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	n := 0
	if onStop != nil {
		n = onStop()
	}
	if n == 0 {
		logf("shutting down")
	} else {
		logf("shutting down: waiting up to %v for %d running call(s); press Ctrl-C again to stop now", shutdownGrace, n)
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil {
		hs.Close()
	}
	return nil
}

const mcpUsage = `explorerepo mcp: serve the explore tool over the Model Context Protocol.

usage: explorerepo mcp [options]                 stdio, for an MCP client that starts this command
       explorerepo mcp --http [ADDR] [options]   Streamable HTTP at --path (default /mcp), stateless;
                                                 GET /healthz answers ok. No authentication: run it behind
                                                 a gateway that provides it.
  --http [ADDR] (or EXPLOREREPO_MCP_HTTP)  ADDR is PORT, :PORT, HOST, HOST:PORT or [v6]:PORT;
                              default 127.0.0.1:8080. --path /mcp  --max-request BYTES (1M)
  --trusted-host HOST         with --auth auto on a loopback listener, also accept this Host header
                              (repeatable or comma-separated; for a tunnel or reverse proxy)
  --trust-any-host            with --auth auto, accept any Host header (--auth none never checks it)
  --allow-origin ORIGIN       browser origin allowed to call the endpoint, e.g. https://app.example.com
                              (repeatable or comma-separated; * any, not with --auth auto;
                              off by default)
  --no-session-id             do not answer initialize with a session id (sent otherwise; never
                              checked, no state is kept)

policy (set by the operator; callers cannot change it; HTTPS only, public hosts only):
  --auth none|auto            none (default): public repositories only. auto: send a credential from
                              the environment or netrc; needs --allow-host or --allow-repo
  --allow-host HOST           git hosts the explore tool may read (repeatable or comma-separated)
  --allow-repo PATTERN        repositories the explore tool may read: github.com/o/r, github.com/o/*,
                              gitlab.com/g/s/*
  --allow-private-network     also reach loopback, private and link-local addresses (off by default)
resources:
  --cache-dir DIR | --no-cache   the cache lives in DIR/mcp-AUTH (default DIR: the cache directory)
  --max-memory BYTES (2G)   heap limit for the whole server; the newest running call is cancelled above it
  --refs-ttl DUR (30s)  --max-concurrent N (8)  --timeout DUR (60s)
  --max-output BYTES (200K)  --max-fetch BYTES (256M)  --max-files N (20000)
env: EXPLOREREPO_MCP_AUTH  EXPLOREREPO_MCP_ALLOW_HOST  EXPLOREREPO_MCP_ALLOW_REPO
     EXPLOREREPO_MCP_HTTP  EXPLOREREPO_MCP_TRUSTED_HOST  EXPLOREREPO_MCP_ALLOW_ORIGIN
     HTTPS tokens (see 'help repos')
`
