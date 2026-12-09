package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/autowert66/explorerepo/internal/credential"
)

// userAgent identifies the client to the server. Git itself sends "git/<ver>".
const userAgent = "git/2.56.0"

// HTTP talks git protocol v2 to a remote upload-pack over smart HTTP, with no
// host API. It is anonymous unless Cred is set (or Ask supplies one after the
// server refuses the anonymous request); a credential is sent as HTTP Basic
// auth, only over https and never to a redirect target on another host.
type HTTP struct {
	Scheme string // "https" (default) or "http"
	Host   string // host[:port]
	Path   string // repository path, e.g. /owner/repo.git
	Client *http.Client

	Cred *credential.Cred
	// Ask, if set, is called after an anonymous request is refused with 401,
	// 403 or 404; a non-nil result is used for a retry. It should remember its
	// answer, as it can be called again for the bare-path retry.
	Ask func(ctx context.Context) *credential.Cred
	// NoCredHint completes the error for a refusal when no credential was sent.
	NoCredHint string
}

// redirectPolicy follows at most 10 redirects and drops the Authorization
// header unless the target is https on the host the request started at (Go
// would also forward it to subdomains and to plain http).
func redirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
		req.Header.Del("Authorization")
	}
	return nil
}

var defaultClient = &http.Client{CheckRedirect: redirectPolicy}

// authorize adds the credential to req; plain http never carries one.
func (h HTTP) authorize(req *http.Request) {
	if h.Cred != nil && h.scheme() == "https" {
		req.SetBasicAuth(h.Cred.User, h.Cred.Password)
	}
}

func (h HTTP) scheme() string {
	if h.Scheme != "" {
		return h.Scheme
	}
	return "https"
}

func (h HTTP) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return defaultClient
}

// base is the repository URL without a trailing slash.
func (h HTTP) base() string {
	return h.scheme() + "://" + h.Host + "/" + strings.TrimPrefix(h.Path, "/")
}

// authRefused reports a status hosts use for a repository the caller cannot
// read: 401, 403 or (to avoid leaking existence) 404.
func authRefused(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
}

// statusError describes a non-200 response. It names the credential's source,
// never its value.
func (h HTTP) statusError(resp *http.Response) error {
	base := h.base()
	if !authRefused(resp.StatusCode) {
		return fmt.Errorf("%s: HTTP %s", base, resp.Status)
	}
	if h.Cred != nil {
		return fmt.Errorf("%s: HTTP %s (repository not found or the credential from %s cannot read it)", base, resp.Status, h.Cred.Source)
	}
	hint := ""
	if h.NoCredHint != "" {
		hint = ": " + h.NoCredHint
	}
	return fmt.Errorf("%s: HTTP %s (repository not found, or private%s)", base, resp.Status, hint)
}

// Open fetches the capability advertisement; the returned Conn then posts one
// request per flush-terminated command, as stateless smart HTTP requires.
// Repository specs get a ".git" suffix, which most hosts accept; some (e.g.
// sourcehut) only serve the bare name, so a 404 is retried without it.
func (h HTTP) Open(ctx context.Context) (Conn, error) {
	c, status, err := h.openAuth(ctx)
	if bare, ok := strings.CutSuffix(h.Path, ".git"); ok && status == http.StatusNotFound {
		h.Path = bare
		if c2, _, err2 := h.openAuth(ctx); err2 == nil {
			return c2, nil
		}
	}
	return c, err
}

// openAuth is open, retried once with the credential Ask supplies when an
// anonymous request is refused, or once anonymously when Cred is refused.
func (h HTTP) openAuth(ctx context.Context) (Conn, int, error) {
	c, status, err := h.open(ctx)
	if err != nil && h.Cred != nil && authRefused(status) {
		// A rejected (say, expired) credential must not break a public
		// repository: retry without it, and report the credentialed error if
		// that fails too.
		anon := h
		anon.Cred = nil
		if c2, _, err2 := anon.open(ctx); err2 == nil {
			return c2, http.StatusOK, nil
		}
		return c, status, err
	}
	if err != nil && h.Cred == nil && h.Ask != nil && authRefused(status) {
		if cred := h.Ask(ctx); cred != nil {
			h.Cred = cred
			return h.open(ctx)
		}
	}
	return c, status, err
}

// open is Open for one path; status is the info/refs HTTP status, or 0.
func (h HTTP) open(ctx context.Context) (_ Conn, status int, _ error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base()+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Git-Protocol", "version=2")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	h.authorize(req)
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", h.base(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, h.statusError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, err
	}
	caps, err := stripService(body)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", h.base(), err)
	}
	return &httpConn{ctx: ctx, h: h, client: h.client(), caps: caps}, http.StatusOK, nil
}

// stripService removes the "# service=git-upload-pack" packet and the flush
// that follows it from the info/refs response, leaving the v2 capability
// advertisement. The announcement is optional in v2: git http-backend (as on
// kernel.org and googlesource) starts with "version 2" directly, as over ssh.
func stripService(b []byte) ([]byte, error) {
	r := bytes.NewReader(b)
	payload, flush, err := readPkt(r)
	if err != nil {
		return nil, err
	}
	if !flush && bytes.HasPrefix(payload, []byte("version 2")) {
		return b, nil
	}
	if flush || !bytes.HasPrefix(payload, []byte("# service=")) {
		return nil, fmt.Errorf("unexpected first packet %q", payload)
	}
	if _, flush, err = readPkt(r); err != nil {
		return nil, err
	}
	if !flush {
		return nil, errors.New("missing flush after service announcement")
	}
	rest, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return rest, nil
}

// readPkt reads one pkt-line from r. flush reports a flush packet; the other
// empty packets (delim, response-end) are reported as neither.
func readPkt(r *bytes.Reader) (payload []byte, flush bool, err error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, false, err
	}
	n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
	if err != nil {
		return nil, false, fmt.Errorf("malformed pkt-line length %q", hdr[:])
	}
	switch {
	case n == 0:
		return nil, true, nil
	case n == 1, n == 2:
		return nil, false, nil
	case n == 3, n > 65524:
		return nil, false, fmt.Errorf("malformed pkt-line length %d", n)
	}
	p := make([]byte, n-4)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, false, err
	}
	return p, false, nil
}

type httpConn struct {
	ctx    context.Context
	h      HTTP
	client *http.Client

	mu     sync.Mutex
	caps   []byte
	req    []byte
	resp   io.ReadCloser
	closed bool
}

func (c *httpConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if len(c.caps) > 0 {
		n := copy(p, c.caps)
		c.caps = c.caps[n:]
		c.mu.Unlock()
		return n, nil
	}
	resp := c.resp
	c.mu.Unlock()
	if resp == nil {
		return 0, io.EOF
	}
	n, err := resp.Read(p)
	if err == io.EOF {
		c.mu.Lock()
		if c.resp == resp {
			c.resp = nil
		}
		c.mu.Unlock()
		resp.Close()
	}
	return n, err
}

// Write buffers request packets and, once the command's terminating flush-pkt
// arrives, posts them and makes the response the read stream.
func (c *httpConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.req = append(c.req, p...)
	if !endsWithFlush(c.req) {
		c.mu.Unlock()
		return len(p), nil
	}
	body := c.req
	c.req = nil
	c.mu.Unlock()
	if err := c.post(body); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *httpConn) post(body []byte) error {
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.h.base()+"/git-upload-pack", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	req.Header.Set("Accept", "application/x-git-upload-pack-result")
	req.Header.Set("Git-Protocol", "version=2")
	req.Header.Set("User-Agent", userAgent)
	c.h.authorize(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", c.h.base(), err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if msg := strings.TrimSpace(string(b)); msg != "" {
			return fmt.Errorf("%s: HTTP %s: %s", c.h.base(), resp.Status, msg)
		}
		return c.h.statusError(resp)
	}
	c.mu.Lock()
	if c.resp != nil {
		c.resp.Close()
	}
	c.resp = resp.Body
	c.mu.Unlock()
	return nil
}

// CloseWrite posts any request still buffered without its terminating flush.
func (c *httpConn) CloseWrite() error {
	c.mu.Lock()
	body := c.req
	c.req = nil
	c.mu.Unlock()
	if len(body) == 0 {
		return nil
	}
	return c.post(body)
}

func (c *httpConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.resp != nil {
		c.resp.Close()
		c.resp = nil
	}
	return nil
}

func (c *httpConn) Stderr() string { return "" }

// endsWithFlush reports whether b is a whole number of pkt-lines ending in a
// flush-pkt. The v2 client terminates every command with a flush, so this marks
// the boundary at which smart HTTP must issue a POST.
func endsWithFlush(b []byte) bool {
	for i := 0; i+4 <= len(b); {
		n, err := strconv.ParseUint(string(b[i:i+4]), 16, 16)
		if err != nil {
			return false
		}
		switch {
		case n == 0:
			return i+4 == len(b)
		case n == 1, n == 2:
			i += 4
		case n == 3, n > 65524, i+int(n) > len(b):
			return false
		default:
			i += int(n)
		}
	}
	return false
}
