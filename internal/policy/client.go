package policy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrNonPublic is returned, wrapped, when a connection to a non-public
// address is refused.
var ErrNonPublic = errors.New("refusing to connect to a non-public address")

// control is a net.Dialer Control function: it runs on the resolved address
// just before the socket connects, so a name that resolves (or later
// re-resolves) to an internal address is refused whatever it was called.
func control(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %q is not an IP address", ErrNonPublic, host)
	}
	if !IsPublic(ip) {
		return fmt.Errorf("%w (%s)", ErrNonPublic, ip)
	}
	return nil
}

// NewClient returns an HTTP client for long-lived, shared use by a server. It
// keeps connections alive, bounds connection setup and response headers (the
// body is bounded by the caller's context), ignores proxy environment
// variables, follows redirects only to https on the same host and, unless
// allowPrivate is set, refuses non-public addresses at dial time.
func NewClient(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		d.Control = control
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   8,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr, CheckRedirect: SameHostRedirect}
}

// SameHostRedirect follows at most 10 redirects, each to https on the host and
// at the repository path the request started at (compared exactly, except on
// GitHub where names are case-insensitive), so a renamed or transferred
// repository cannot lead a call outside the operator's allowlist. A host may
// add or drop the .git suffix.
func SameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
		return fmt.Errorf("refusing redirect to %s: redirects must stay on %s over https", req.URL.Redacted(), via[0].URL.Host)
	}
	a, b := bareGit(req.URL.Path), bareGit(via[0].URL.Path)
	if isGitHub(strings.ToLower(via[0].URL.Host)) {
		a, b = asciiLower(a), asciiLower(b)
	}
	if a != b {
		return fmt.Errorf("refusing redirect to %s: the repository moved; use its new name", req.URL.Redacted())
	}
	return nil
}

// bareGit drops the smart-HTTP endpoint from a request path and then a
// trailing .git suffix from the repository path that remains.
func bareGit(p string) string {
	for _, ep := range []string{"/info/refs", "/git-upload-pack"} {
		if q, ok := strings.CutSuffix(p, ep); ok {
			p = q
			break
		}
	}
	return strings.TrimSuffix(p, ".git")
}
