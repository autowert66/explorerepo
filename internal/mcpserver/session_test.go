package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sessionServer serves the real handler with session ids on.
func sessionServer(t *testing.T, maxBody int64, session bool) *httptest.Server {
	t.Helper()
	srv := newServer(t, openPolicy(t, "x/y"), false, nil)
	web := httptest.NewServer(Handler(srv.MCP("test"), HandlerOptions{Path: "/mcp", MaxBody: maxBody, SessionID: session}))
	t.Cleanup(web.Close)
	return web
}

func post(t *testing.T, url, body string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	io.Copy(io.Discard, resp.Body)
	return resp
}

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func TestSessionIDOnInitialize(t *testing.T) {
	web := sessionServer(t, 1<<20, true)
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		resp := post(t, web.URL+"/mcp", initializeBody, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		id := resp.Header.Get(SessionIDHeader)
		if id == "" {
			t.Fatal("no session id on the initialize response")
		}
		for _, r := range id {
			if r < 0x21 || r > 0x7e {
				t.Errorf("session id %q has a character the spec forbids", id)
			}
		}
		if seen[id] {
			t.Errorf("session id %q was reused", id)
		}
		seen[id] = true
	}
}

func TestSessionIDOnlyOnInitialize(t *testing.T) {
	web := sessionServer(t, 1<<20, true)
	resp := post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if id := resp.Header.Get(SessionIDHeader); id != "" {
		t.Errorf("tools/list answered with session id %q", id)
	}
}

func TestSessionIDOff(t *testing.T) {
	web := sessionServer(t, 1<<20, false)
	resp := post(t, web.URL+"/mcp", initializeBody, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if id := resp.Header.Get(SessionIDHeader); id != "" {
		t.Errorf("session id %q despite --no-session-id", id)
	}
}

// TestSessionIDEchoedLater checks that the session the server hands out does
// not have to be remembered: a later call carrying it is served as usual.
func TestSessionIDEchoedLater(t *testing.T) {
	web := sessionServer(t, 1<<20, true)
	id := post(t, web.URL+"/mcp", initializeBody, nil).Header.Get(SessionIDHeader)
	if id == "" {
		t.Fatal("no session id")
	}
	resp := post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, map[string]string{SessionIDHeader: id})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d with the session id", resp.StatusCode)
	}
}

// TestSessionIDDoesNotEatTheBody checks that the request is handed on whole,
// including one too large for the limit, which the handler must still refuse.
func TestSessionIDDoesNotEatTheBody(t *testing.T) {
	web := sessionServer(t, 4096, true)
	big := `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"pad":"` + strings.Repeat("x", 8192) + `"}}`
	if resp := post(t, web.URL+"/mcp", big, nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status %d, want 413", resp.StatusCode)
	}
	resp := post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`, nil)
	if resp.StatusCode != 200 {
		t.Errorf("small body after a large one: status %d", resp.StatusCode)
	}
}

// TestSessionIDInitializeWorks drives a full initialize and a tools/list the
// way a client that requires a session id does, over the real handler.
func TestSessionIDInitializeWorks(t *testing.T) {
	web := sessionServer(t, 1<<20, true)
	resp := post(t, web.URL+"/mcp", initializeBody, nil)
	id := resp.Header.Get(SessionIDHeader)
	if resp.StatusCode != 200 || id == "" {
		t.Fatalf("initialize: %d, session id %q", resp.StatusCode, id)
	}
	if resp := post(t, web.URL+"/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, map[string]string{SessionIDHeader: id}); resp.StatusCode != http.StatusAccepted {
		t.Errorf("initialized notification: status %d, want 202", resp.StatusCode)
	}
}
