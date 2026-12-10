package mcpserver

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/policy"
	"github.com/autowert66/explorerepo/internal/store"
	"github.com/autowert66/explorerepo/internal/testutil"
)

// gitHTTPServer serves a bare repository over TLS with git's own smart-HTTP
// plumbing (upload-pack, protocol v2) and returns the repo spec that names it.
func gitHTTPServer(t *testing.T, bare string) (spec string) {
	t.Helper()
	run := func(w http.ResponseWriter, r *http.Request, advertise bool) {
		args := []string{"upload-pack", "--stateless-rpc"}
		if advertise {
			args = append(args, "--advertise-refs")
		}
		cmd := exec.CommandContext(r.Context(), "git", append(args, bare)...)
		cmd.Env = append(cmd.Environ(), "GIT_PROTOCOL=version=2")
		cmd.Stdin = r.Body
		w.Header().Set("Content-Type", "application/x-git-upload-pack-"+map[bool]string{true: "advertisement", false: "result"}[advertise])
		cmd.Stdout = w
		if err := cmd.Run(); err != nil {
			t.Logf("upload-pack: %v", err)
		}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info/refs"):
			run(w, r, true)
		case strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
			run(w, r, false)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "https://") + "/o/r"
}

// testClient is the production client with the test server's certificate
// accepted and, if private is false, its address policy intact.
func testClient(private bool) *http.Client {
	c := policy.NewClient(private)
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return c
}

func newServer(t *testing.T, pol *policy.Policy, private bool, mod func(*Config)) *Server {
	t.Helper()
	st, err := store.Open("", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := Config{Policy: pol, Auth: config.None, Client: testClient(private), Store: st, Timeout: 30 * time.Second}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// openPolicy allows the host (with its port) that spec names, as an operator
// must for any port but 443.
func openPolicy(t *testing.T, spec string) *policy.Policy {
	host, _, _ := strings.Cut(spec, "/")
	p, err := policy.New([]string{host}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExploreThroughMCPClient(t *testing.T) {
	spec := gitHTTPServer(t, testutil.NewFixture(t).Bare)
	srv := newServer(t, openPolicy(t, spec), true, nil)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.MCP("test").Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "explore" {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	for _, want := range []string{"owner/repo", "help CMD", "grep", "sed -n", "stderr"} {
		if !strings.Contains(tools.Tools[0].Description, want) {
			t.Errorf("tool description lacks %q", want)
		}
	}
	if strings.Contains(tools.Tools[0].Description, "pull [-f]") {
		t.Error("tool description advertises pull")
	}

	call := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "explore", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}

	if text, isErr := call(map[string]any{"repo": spec, "script": "cat a/a.txt; echo ---; ls"}); isErr || !strings.HasPrefix(text, "alpha v2\n---\n") {
		t.Errorf("explore = %q (error %v)", text, isErr)
	}
	if text, isErr := call(map[string]any{"repo": spec, "rev": "v1", "script": "cat a/a.txt"}); isErr || text != "alpha\n" {
		t.Errorf("explore at v1 = %q (error %v)", text, isErr)
	}
	text, isErr := call(map[string]any{"repo": spec, "script": "echo out; cat nope.txt"})
	if isErr || !strings.HasPrefix(text, "out\n--- stderr ---\n") || !strings.HasSuffix(text, "[exit 1]\n") {
		t.Errorf("failing script = %q (error %v)", text, isErr)
	}
	if text, isErr := call(map[string]any{"repo": spec, "script": "pull a/a.txt /tmp/x"}); isErr || !strings.Contains(text, "disabled") {
		t.Errorf("pull = %q (error %v)", text, isErr)
	}
	for _, script := range []string{"help", "help repos", "help pull"} {
		text, isErr := call(map[string]any{"repo": spec, "script": script})
		if isErr {
			t.Errorf("%s: error %q", script, text)
		}
		for _, banned := range []string{"pull [-f]", "ssh", "file://", "--auth", "AGENTS"} {
			if strings.Contains(text, banned) {
				t.Errorf("%q advertises %q", script, banned)
			}
		}
	}
	if text, isErr := call(map[string]any{"repo": spec, "rev": "no-such-branch", "script": "ls"}); !isErr || !strings.Contains(text, "unknown revision") {
		t.Errorf("bad rev = %q (error %v)", text, isErr)
	}
}

func TestExploreRefusals(t *testing.T) {
	spec := gitHTTPServer(t, testutil.NewFixture(t).Bare)
	ctx := context.Background()

	// A loopback host is refused at dial time unless the operator allows it.
	public := newServer(t, openPolicy(t, spec), false, nil)
	if res := public.Explore(ctx, Input{Repo: spec, Script: "ls"}); !res.IsError || !strings.Contains(res.Text, "non-public address") {
		t.Errorf("loopback: %+v", res)
	}
	// The allowlist applies before any connection is made.
	pol, _ := policy.New(nil, []string{"github.com/octo/*"})
	locked := newServer(t, pol, true, nil)
	if res := locked.Explore(ctx, Input{Repo: spec, Script: "ls"}); !res.IsError || !strings.Contains(res.Text, "not allowed") {
		t.Errorf("allowlist: %+v", res)
	}
	for _, repo := range []string{"/etc", "file:///etc", "git@github.com:o/r.git", "ssh://git@github.com/o/r", ""} {
		if res := locked.Explore(ctx, Input{Repo: repo, Script: "ls"}); !res.IsError {
			t.Errorf("%q was accepted: %+v", repo, res)
		}
	}
}

func TestUnsupportedAuthRejected(t *testing.T) {
	st, _ := store.Open("", 0)
	defer st.Close()
	if _, err := New(Config{Policy: openPolicy(t, "x/y"), Auth: config.Git, Client: http.DefaultClient, Store: st}); err == nil {
		t.Error("auth git accepted")
	}
}

func TestBusyServerHonorsContext(t *testing.T) {
	srv := newServer(t, openPolicy(t, "x/y"), false, func(c *Config) { c.MaxConcurrent = 1 })
	srv.sem <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res := srv.Explore(ctx, Input{Repo: "o/r", Script: "ls"})
	if !res.IsError || !strings.Contains(res.Text, "busy") {
		t.Errorf("queued call: %+v", res)
	}
}

func TestMemoryWatchdogCancelsARunawayCall(t *testing.T) {
	spec := gitHTTPServer(t, testutil.NewFixture(t).Bare)
	srv := newServer(t, openPolicy(t, spec), true, nil)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	// The reported heap is over the limit while the first call runs.
	var fired atomic.Bool
	go srv.watchMemory(ctx, 1<<30, 5*time.Millisecond, func() uint64 {
		srv.calls.mu.Lock()
		defer srv.calls.mu.Unlock()
		if len(srv.calls.live) > 0 && !fired.Load() {
			return 2 << 30
		}
		return 0
	})
	defer fired.Store(true)
	res := srv.Explore(ctx, Input{Repo: spec, Script: "a=x; while true; do a=$a$a; a=x; done"})
	if !res.IsError || !strings.Contains(res.Text, "memory limit exceeded") {
		t.Errorf("runaway call: %+v", res)
	}
	fired.Store(true)
	if res := srv.Explore(ctx, Input{Repo: spec, Script: "ls"}); res.IsError {
		t.Errorf("a later call failed: %+v", res)
	}
}

func TestStatelessHTTP(t *testing.T) {
	spec := gitHTTPServer(t, testutil.NewFixture(t).Bare)
	h := Handler(newServer(t, openPolicy(t, spec), true, nil).MCP("test"), HandlerOptions{Path: "/mcp", MaxBody: 4096, Host: HostCheck{Enforce: true}})
	web := httptest.NewServer(h)
	defer web.Close()

	resp, err := http.Get(web.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(b) != "ok" {
		t.Errorf("healthz: %d %q", resp.StatusCode, b)
	}
	resp.Body.Close()

	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: web.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "explore", Arguments: map[string]any{"repo": spec, "script": "cat a/a.txt"}})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "alpha v2\n" {
		t.Errorf("call = %+v, %v", res, err)
	}

	big := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"` + strings.Repeat("x", 8192) + `"}}`)
	req, _ := http.NewRequest("POST", web.URL+"/mcp", big)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status %d", resp.StatusCode)
	}
}
