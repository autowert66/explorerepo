package mcpserver

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/autowert66/explorerepo/internal/testutil"
)

func TestNewCORS(t *testing.T) {
	good := map[string]string{
		"https://app.example.com":        "https://app.example.com",
		"HTTPS://App.Example.COM":        "https://app.example.com",
		"http://localhost:5173":          "http://localhost:5173",
		"http://localhost:5173/":         "http://localhost:5173",
		"https://app.example.com:8443/":  "https://app.example.com:8443",
		"https://app.example.com:443":    "https://app.example.com", // the browser omits it
		"http://app.example.com:80":      "http://app.example.com",
		"https://app.example.com:":       "https://app.example.com",
		"https://app.example.com:08443":  "https://app.example.com:8443",
		"https://[::1]:8443":             "https://[::1]:8443",
		"https://[0:0:0:0:0:0:0:1]:8443": "https://[::1]:8443",
		"*":                              "*",
	}
	for in, want := range good {
		c, err := NewCORS([]string{in})
		if err != nil || len(c.origins) != 1 || c.origins[0] != want {
			t.Errorf("NewCORS(%q) = %v, %v; want %q", in, c.origins, err, want)
		}
	}
	for _, in := range []string{
		"app.example.com",               // no scheme
		"ftp://app.example.com",         // not a browser origin
		"https://",                      // no host
		"https://app.example.com/x",     // a path is not an origin
		"https://app.example.com?q",     // nor is a query
		"https://user@app.example",      // nor credentials
		"https://*.example.com",         // a wildcard only works on its own
		"https://app.example.com:0",     // no such port
		"https://app.example.com:99999", // nor this one
		"https://app..example.com",      // an empty label
		"https://app.example.com;x",     // not a host
	} {
		if _, err := NewCORS([]string{in}); err == nil {
			t.Errorf("NewCORS(%q) accepted", in)
		}
	}
	if c, err := NewCORS(nil); err != nil || c.Enabled() || c.Any() {
		t.Errorf("NewCORS(nil) = %v, %v; want disabled", c, err)
	}
	if c, err := NewCORS([]string{"", "  "}); err != nil || c.Enabled() {
		t.Errorf("NewCORS(empty values) = %v, %v; want disabled", c, err)
	}
	if c, err := NewCORS([]string{"https://a.example", "*"}); err != nil || !c.Any() {
		t.Errorf("NewCORS(a, *) = %v, %v; want Any", c, err)
	}
}

// corsServer serves next behind the policy, as Handler does. logf, when not
// nil, receives what the policy logs.
func corsServer(t *testing.T, c CORS, logf func(string, ...any)) *httptest.Server {
	t.Helper()
	web := httptest.NewServer(c.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}), logf))
	t.Cleanup(web.Close)
	return web
}

func doRequest(t *testing.T, method, url string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestCORSHeaders(t *testing.T) {
	c, err := NewCORS([]string{"https://app.example.com", "http://localhost:5173"})
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	web := corsServer(t, c, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })

	t.Run("allowed origin", func(t *testing.T) {
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "https://app.example.com"})
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
			t.Errorf("allow-origin = %q", got)
		}
		if got := resp.Header.Get("Access-Control-Expose-Headers"); !strings.Contains(got, "Mcp-Session-Id") {
			t.Errorf("expose-headers = %q", got)
		}
		if got := resp.Header.Values("Vary"); len(got) != 1 || got[0] != "Origin" {
			t.Errorf("vary = %q", got)
		}
	})

	t.Run("the echo is the header", func(t *testing.T) {
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "https://APP.example.com"})
		// A 403 also echoes a parseable origin, so the status is part of the
		// claim: the request was allowed, not merely answered.
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://APP.example.com" {
			t.Errorf("allow-origin = %q", got)
		}
	})

	t.Run("preflight", func(t *testing.T) {
		resp := doRequest(t, "OPTIONS", web.URL, map[string]string{
			"Origin":                         "https://app.example.com",
			"Access-Control-Request-Method":  "POST",
			"Access-Control-Request-Headers": "content-type",
		})
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
			t.Errorf("allow-origin = %q", got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Methods"); got != "POST, GET, DELETE, OPTIONS" {
			t.Errorf("allow-methods = %q", got)
		}
		for _, want := range []string{"Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Mcp-Method", "Mcp-Name", "Authorization"} {
			if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(got, want) {
				t.Errorf("allow-headers = %q, lacks %s", got, want)
			}
		}
		vary := strings.Join(resp.Header.Values("Vary"), ",")
		for _, want := range []string{"Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers"} {
			if !strings.Contains(vary, want) {
				t.Errorf("vary = %q, lacks %s", vary, want)
			}
		}
		if got := resp.Header.Get("Access-Control-Max-Age"); got != "600" {
			t.Errorf("max-age = %q", got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
			t.Errorf("allow-credentials = %q, want none", got)
		}
	})

	t.Run("other origin", func(t *testing.T) {
		logs = nil
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "https://evil.example"})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status %d, want 403", resp.StatusCode)
		}
		// The header lets a non-preflighted request read the refusal; the log
		// carries the same hint for the browser case, where the body is hidden.
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://evil.example" {
			t.Errorf("allow-origin = %q", got)
		}
		b, _ := io.ReadAll(resp.Body)
		if want := "--allow-origin https://evil.example"; !strings.Contains(string(b), want) {
			t.Errorf("refusal does not say %q: %q", want, b)
		}
		if len(logs) != 1 || !strings.Contains(logs[0], "--allow-origin https://evil.example") {
			t.Errorf("log = %q, want the hint", logs)
		}
	})

	t.Run("garbage origin", func(t *testing.T) {
		// A bare "/" trims to nothing but is not a missing header: it must not
		// reach the endpoint.
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "/"})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status %d, want 403", resp.StatusCode)
		}
		resp = doRequest(t, "POST", web.URL, map[string]string{"Origin": "https://app.example.com//"})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("double slash: status %d, want 403", resp.StatusCode)
		}
	})

	t.Run("no origin", func(t *testing.T) {
		resp := doRequest(t, "POST", web.URL, nil)
		if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("status %d, allow-origin %q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
		}
	})

	t.Run("null origin", func(t *testing.T) {
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "null"})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status %d, want 403", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		// "null" is not an origin a server can be configured with, so the
		// refusal must not suggest the flag that would fail to start.
		if strings.Contains(string(b), "--allow-origin null") {
			t.Errorf("refusal suggests an unusable origin: %q", b)
		}
	})
}

func TestCORSWildcard(t *testing.T) {
	c, err := NewCORS([]string{"*"})
	if err != nil {
		t.Fatal(err)
	}
	web := corsServer(t, c, nil)
	for _, origin := range []string{"https://anything.example", "null", "/"} {
		resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": origin})
		// A wildcard is any origin, including the opaque ones a browser
		// sends for a sandboxed frame or a local file.
		if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("origin %q: %d, allow-origin %q", origin, resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
		}
	}
}

// TestCORSIPv4Mapped checks that the answer echoes the header a browser sends:
// a WHATWG URL serializes an IPv4-mapped address in hex, while Go prints it in
// dotted form, so a re-serialized echo would not compare equal in the browser.
func TestCORSIPv4Mapped(t *testing.T) {
	const origin = "http://[::ffff:7f00:1]:3000"
	c, err := NewCORS([]string{origin})
	if err != nil {
		t.Fatal(err)
	}
	web := corsServer(t, c, nil)
	resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": origin})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
		t.Errorf("allow-origin = %q, want the origin as sent", got)
	}
}

func TestCORSDisabled(t *testing.T) {
	web := corsServer(t, CORS{}, nil)
	resp := doRequest(t, "POST", web.URL, map[string]string{"Origin": "https://app.example.com"})
	if resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("allow-origin = %q, want none", got)
	}
	if got := resp.Header.Values("Vary"); len(got) != 0 {
		t.Errorf("vary = %q, want none", got)
	}
}

// TestCORSEndToEnd drives the real handler the way a browser does: a preflight,
// then a tools/call from the same origin against a repository served by git's
// own smart HTTP, checking the answer arrives and the headers let a page read
// it.
func TestCORSEndToEnd(t *testing.T) {
	spec := gitHTTPServer(t, testutil.NewFixture(t).Bare)
	cors, err := NewCORS([]string{"https://app.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(newServer(t, openPolicy(t, spec), true, nil).MCP("test"), HandlerOptions{Path: "/mcp", MaxBody: 1 << 20, CORS: cors})
	web := httptest.NewServer(h)
	defer web.Close()

	pre := doRequest(t, "OPTIONS", web.URL+"/mcp", map[string]string{
		"Origin":                         "https://app.example.com",
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "content-type",
	})
	if pre.StatusCode != http.StatusNoContent || pre.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight: %d %v", pre.StatusCode, pre.Header)
	}

	// A plain OPTIONS is not a preflight: it reaches the endpoint, which
	// answers 405 with Allow: POST.
	plain := doRequest(t, "OPTIONS", web.URL+"/mcp", map[string]string{"Origin": "https://app.example.com"})
	if plain.StatusCode != http.StatusMethodNotAllowed || plain.Header.Get("Allow") != "POST" {
		t.Errorf("plain OPTIONS: %d, Allow %q", plain.StatusCode, plain.Header.Get("Allow"))
	}
	if got := plain.Header.Get("Access-Control-Allow-Methods"); got != "" {
		t.Errorf("plain OPTIONS advertised %q", got)
	}

	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"explore","arguments":{"repo":"` + spec + `","script":"cat a/a.txt"}}}`
	req, err := http.NewRequest("POST", web.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("call: %d %s", resp.StatusCode, b)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("allow-origin = %q", got)
	}
	if !strings.Contains(string(b), "alpha v2") {
		t.Errorf("call did not reach the repository: %s", b)
	}

	// The same call as a client of the current revision sends it: no
	// initialize, protocol version and method in HTTP headers.
	modern := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"explore","arguments":{"repo":"` + spec + `","script":"cat a/a.txt"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err = http.NewRequest("POST", web.URL+"/mcp", strings.NewReader(modern))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "explore")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "alpha v2") {
		t.Errorf("current-revision call: %d %s", resp.StatusCode, b)
	}

	// The same call from an origin the operator did not name is refused.
	req, _ = http.NewRequest("POST", web.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("foreign origin: status %d, want 403", resp2.StatusCode)
	}
}
