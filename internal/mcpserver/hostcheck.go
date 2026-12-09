package mcpserver

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// HostCheck is the DNS-rebinding defence for a server that listens on a
// loopback address: a page on another origin can make a browser send requests
// to 127.0.0.1 under an attacker-controlled name, and the Host header is what
// gives that away.
type HostCheck struct {
	// Enforce turns the check on. When false every Host header is accepted.
	Enforce bool
	// Trusted lists extra Host values to accept: a bare host name, or host:port
	// to match the port too. Names compare case-insensitively.
	Trusted []string
}

// Allowed reports whether a request that arrived on the listener address
// localAddr with the given Host header is accepted.
func (c HostCheck) Allowed(localAddr, host string) bool {
	if !c.Enforce || !isLoopbackHost(localAddr) || isLoopbackHost(host) {
		return true
	}
	bare := hostOnly(host)
	for _, t := range c.Trusted {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == strings.ToLower(host) || t == bare {
			return true
		}
	}
	return false
}

func (c HostCheck) wrap(next http.Handler, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local := ""
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && a != nil {
			local = a.String()
		}
		if !c.Allowed(local, r.Host) {
			name := hostOnly(r.Host)
			msg := fmt.Sprintf("Forbidden: invalid Host header %q. This server listens on a loopback address and, with --auth auto, only accepts loopback Host headers. To accept this one, start it with --trusted-host %s (or --trust-any-host behind a proxy you control).", r.Host, name)
			if logf != nil {
				logf("rejected request with Host %q: pass --trusted-host %s", r.Host, name)
			}
			http.Error(w, msg, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostOnly lowercases h and drops any port and IPv6 brackets.
func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.Trim(h, "[]"))
}

// isLoopbackHost reports whether h, a host or host:port, is localhost or a
// loopback IP address.
func isLoopbackHost(h string) bool {
	name := hostOnly(h)
	if name == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(name)
	return err == nil && ip.IsLoopback()
}
