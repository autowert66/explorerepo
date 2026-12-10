package mcpserver

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// CORS is the cross-origin policy of the MCP endpoint. A browser only reads a
// response for a page from another origin when it carries an
// Access-Control-Allow-Origin for that origin, so a web app on another host
// needs the operator to name it with --allow-origin.
//
// The endpoint has no cookies and no session, so nothing here is credentialed:
// the policy decides which pages may use the server, not which user they act
// as.
type CORS struct {
	// origins holds the accepted origins, normalized, or a single "*".
	origins []string
}

// NewCORS parses --allow-origin values: an origin (scheme://host[:port]) or
// "*" for any origin. No value disables CORS, which is the default.
func NewCORS(values []string) (CORS, error) {
	var c CORS
	for _, v := range values {
		v = strings.TrimSpace(v)
		switch v {
		case "":
			continue
		case "*":
			c.origins = append(c.origins, "*")
			continue
		}
		o, err := normalizeOrigin(v)
		if err != nil {
			return CORS{}, err
		}
		c.origins = append(c.origins, o)
	}
	return c, nil
}

// Enabled reports whether any origin was configured.
func (c CORS) Enabled() bool { return len(c.origins) > 0 }

// Any reports whether any origin is accepted, the one policy that must not be
// combined with a server-side credential.
func (c CORS) Any() bool {
	for _, o := range c.origins {
		if o == "*" {
			return true
		}
	}
	return false
}

// allow returns the Access-Control-Allow-Origin value to send for an Origin
// header, and whether that origin is accepted. A wildcard answers "*", checked
// first so it really means any origin; a match echoes the header, which a
// browser has already serialized (echoing a re-serialized form can differ, for
// example for an IPv4-mapped IPv6 address).
func (c CORS) allow(origin string) (string, bool) {
	o, err := normalizeOrigin(origin)
	for _, want := range c.origins {
		if want == "*" {
			return "*", true
		}
		if err == nil && want == o {
			return origin, true
		}
	}
	return "", false
}

// normalizeOrigin turns an origin into the form a browser sends and rejects
// anything that is not one: another scheme, a path, query, fragment or
// credentials. The default port of the scheme is dropped, because a browser
// never serializes it, and a wildcard inside a name is refused because it
// would silently match nothing (only a lone "*" is a pattern).
func normalizeOrigin(v string) (string, error) {
	bad := func() (string, error) {
		return "", fmt.Errorf("invalid origin %q: want scheme://host[:port], e.g. https://app.example.com, or *", v)
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" {
		return bad()
	}
	host := strings.ToLower(u.Hostname())
	if !hostOK(host) {
		return bad()
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String() // one spelling for ::1 and 0:0:0:0:0:0:0:1
	}
	port := ""
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return bad()
		}
		// A leading zero is not a port a browser ever sends.
		if !(u.Scheme == "https" && n == 443) && !(u.Scheme == "http" && n == 80) {
			port = strconv.Itoa(n)
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host, nil
}

// hostOK reports whether h is an IP address or a DNS name, the only hosts an
// origin can name.
func hostOK(h string) bool {
	if h == "" || len(h) > 253 || strings.HasPrefix(h, ".") || strings.Contains(h, "..") ||
		strings.Contains(h, "*") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return false
		}
	}
	return true
}

// wrap answers preflight requests and marks allowed responses so a browser
// lets the page read them. A request from an origin that is not allowed is
// refused: CORS says which pages may use the endpoint, not merely which ones
// may read the reply. Requests without an Origin header (every non-browser
// client) pass through untouched.
func (c CORS) wrap(next http.Handler, logf func(string, ...any)) http.Handler {
	if !c.Enabled() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The answer depends on the Origin header, so caches must too.
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		allow, ok := c.allow(origin)
		if !ok {
			hint := "--allow-origin naming the page's origin"
			if o, err := normalizeOrigin(origin); err == nil {
				hint = "--allow-origin " + o
				// A browser hides the body of a failed preflight, so the hint
				// is for the log and for tools; this header still lets a plain
				// request from that origin read it. No repository data is in
				// the body.
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
			if logf != nil {
				logf("rejected request from origin %q: start with %s", origin, hint)
			}
			http.Error(w, fmt.Sprintf("Forbidden: origin %q is not allowed. Start the server with %s.", origin, hint), http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", allow)
		// A stateless server sets no session id, but a client that keeps one
		// must be allowed to read it.
		h.Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			// POST carries a call, and GET and DELETE are answered with 405:
			// the spec's own "this endpoint offers no stream, and can keep no
			// session". Listing them lets a browser see that answer.
			h.Set("Access-Control-Allow-Methods", "POST, GET, DELETE, OPTIONS")
			// Mcp-Method and Mcp-Name are required on a POST of the current
			// protocol revision; without them a browser call never leaves.
			h.Set("Access-Control-Allow-Headers", "Content-Type, Accept, Authorization, Mcp-Session-Id, Mcp-Protocol-Version, Mcp-Method, Mcp-Name, Last-Event-ID")
			h.Set("Access-Control-Max-Age", "600")
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
