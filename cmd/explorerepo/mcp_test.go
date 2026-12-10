package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseHTTPAddr(t *testing.T) {
	good := map[string]string{
		"":              "127.0.0.1:8080",
		"true":          "127.0.0.1:8080",
		"9000":          "127.0.0.1:9000",
		":9000":         "127.0.0.1:9000",
		"0.0.0.0":       "0.0.0.0:8080",
		"example.org":   "example.org:8080",
		"0.0.0.0:80":    "0.0.0.0:80",
		"[::1]:9000":    "[::1]:9000",
		"[::1]":         "[::1]:8080",
		"localhost:":    "localhost:8080",
		"localhost:123": "localhost:123",
	}
	for in, want := range good {
		var f httpFlag
		if err := f.Set(in); err != nil || f.addr != want {
			t.Errorf("Set(%q) = %q, %v; want %q", in, f.addr, err, want)
		}
	}
	for _, in := range []string{"host:abc", "70000", "a b", "host:99999999"} {
		var f httpFlag
		if err := f.Set(in); err == nil {
			t.Errorf("Set(%q) accepted, got %q", in, f.addr)
		}
	}
}

func TestMCPUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--http", "abc"}, "invalid --http address \"abc\""},
		{[]string{"--http=808O"}, "invalid --http address"},
		{[]string{"--http", "not:an:addr:zz"}, "invalid --http address"},
		{[]string{"--http", "host.example:99999"}, "invalid --http address"},
		{[]string{"--timeout", "5"}, "want a duration with a unit, e.g. 5s or 2m"},
		{[]string{"--max-memory", "lots"}, "want a size like 512M or 2G"},
		{[]string{"--trusted-host", "x.example"}, "flag --trusted-host only applies with --http"},
		{[]string{"--path", "/x"}, "flag --path only applies with --http"},
		{[]string{"--allow-origin", "https://app.example.com"}, "flag --allow-origin only applies with --http"},
		{[]string{"--no-session-id"}, "flag --no-session-id only applies with --http"},
	} {
		var out, errb bytes.Buffer
		code := mcpCmd(tc.args, &out, &errb)
		s := errb.String()
		if code != 2 || !bytes.Contains(errb.Bytes(), []byte(tc.want)) || bytes.Contains(errb.Bytes(), []byte("usage:")) {
			t.Errorf("%v: exit %d, stderr %q; want exit 2 containing %q and no usage text", tc.args, code, s, tc.want)
		}
	}
}

func TestMCPHTTPFlagForms(t *testing.T) {
	for _, args := range [][]string{
		{"--http", "--bogus-flag"},
		{"--http=:1", "--bogus-flag"},
		{"--http", "9000", "--bogus-flag"},
		{"--http", "--auth", "auto", "--bogus-flag"},
	} {
		var out, errb bytes.Buffer
		// A bad later flag must be reported as a usage error, proving that the
		// parser got past --http and its optional address.
		if code := mcpCmd(args, &out, &errb); code != 2 || !bytes.Contains(errb.Bytes(), []byte("bogus-flag")) {
			t.Errorf("%v: exit %d, stderr %q", args, code, errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := mcpCmd([]string{"--http", "host:abc"}, &out, &errb); code != 2 {
		t.Errorf("bad address: exit %d, stderr %q", code, errb.String())
	}
}

// TestMCPAllowOrigin checks the flag's two failure modes before the server
// starts: it needs --http, and its value must be an origin.
func TestMCPAllowOrigin(t *testing.T) {
	var out, errb bytes.Buffer
	if code := mcpCmd([]string{"--allow-origin", "https://app.example.com"}, &out, &errb); code != 2 ||
		!bytes.Contains(errb.Bytes(), []byte("only applies with --http")) {
		t.Errorf("without --http: exit %d, stderr %q", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := mcpCmd([]string{"--http", "127.0.0.1:0", "--no-cache", "--allow-origin", "app.example.com"}, &out, &errb); code != 128 ||
		!bytes.Contains(errb.Bytes(), []byte("invalid origin")) {
		t.Errorf("bad origin: exit %d, stderr %q", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	// Any origin plus the server's own credential would let any page on the
	// web read the private repositories it can reach.
	args := []string{"--http", "127.0.0.1:0", "--no-cache", "--auth", "auto",
		"--allow-repo", "github.com/o/r", "--allow-origin", "*"}
	if code := mcpCmd(args, &out, &errb); code != 128 ||
		!bytes.Contains(errb.Bytes(), []byte("--allow-origin '*'")) {
		t.Errorf("wildcard with --auth auto: exit %d, stderr %q", code, errb.String())
	}
}

// TestMCPAllowOriginServes goes through mcpCmd, so it covers the whole wiring:
// the environment variable, NewCORS and the handler it hands to the HTTP
// server. A regression that dropped any of those would leave every other test
// passing. The requests run inside the seam, while mcpCmd still holds the
// server's cache open.
func TestMCPAllowOriginServes(t *testing.T) {
	t.Setenv("EXPLOREREPO_MCP_ALLOW_ORIGIN", "https://app.example.com")
	type answer struct {
		status int
		acao   string
	}
	var got []answer
	old := serveHTTPFn
	serveHTTPFn = func(_ context.Context, _, _ string, handler http.Handler, _ time.Duration, _ func(string, ...any), _ func() int) error {
		for _, origin := range []string{"https://app.example.com", "https://other.example"} {
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			got = append(got, answer{rec.Code, rec.Header().Get("Access-Control-Allow-Origin")})
		}
		return nil
	}
	t.Cleanup(func() { serveHTTPFn = old })

	var out, errb bytes.Buffer
	if code := mcpCmd([]string{"--http", "127.0.0.1:0", "--no-cache"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if len(got) != 2 {
		t.Fatalf("handler served %d requests, want 2", len(got))
	}
	if a := got[0]; a.status != 200 || a.acao != "https://app.example.com" {
		t.Errorf("configured origin: %d, allow-origin %q", a.status, a.acao)
	}
	if a := got[1]; a.status != http.StatusForbidden {
		t.Errorf("unlisted origin: %d, want 403", a.status)
	}
}

// TestMCPSessionIDWiring covers the flag: the handler mcpCmd builds answers
// initialize with a session id, unless --no-session-id is given.
func TestMCPSessionIDWiring(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--http", "127.0.0.1:0", "--no-cache"}, true},
		{[]string{"--http", "127.0.0.1:0", "--no-cache", "--no-session-id"}, false},
	} {
		var got string
		old := serveHTTPFn
		serveHTTPFn = func(_ context.Context, _, _ string, handler http.Handler, _ time.Duration, _ func(string, ...any), _ func() int) error {
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			got = rec.Header().Get("Mcp-Session-Id")
			return nil
		}
		var out, errb bytes.Buffer
		code := mcpCmd(tc.args, &out, &errb)
		serveHTTPFn = old
		if code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", tc.args, code, errb.String())
		}
		if (got != "") != tc.want {
			t.Errorf("%v: session id %q, want present=%v", tc.args, got, tc.want)
		}
	}
}
