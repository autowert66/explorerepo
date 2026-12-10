package mcpserver

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
)

// SessionIDHeader carries the session id of the Streamable HTTP transport.
const SessionIDHeader = "Mcp-Session-Id"

// sessionID answers an initialize request with a fresh session id. Some clients
// will not call a tool until they have one, so the header is minted for them.
// The id is never checked on later requests and no state is kept: it is a
// compatibility token, not a session, and any instance can serve any id.
func sessionID(next http.Handler, maxBody int64) http.Handler {
	if maxBody <= 0 {
		maxBody = 1 << 20
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil || r.ContentLength > maxBody {
			next.ServeHTTP(w, r)
			return
		}
		// Read one byte past the limit so an oversized body is still whole
		// when it is handed on, as the handler reports it.
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
		if err != nil || int64(len(body)) > maxBody {
			next.ServeHTTP(w, r)
			return
		}
		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Method == "initialize" {
			w.Header().Set(SessionIDHeader, rand.Text())
		}
		next.ServeHTTP(w, r)
	})
}
