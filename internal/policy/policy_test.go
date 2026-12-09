package policy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/autowert66/explorerepo/internal/repospec"
)

func check(t *testing.T, p *Policy, spec string) (Target, error) {
	t.Helper()
	sp, err := repospec.Parse(spec)
	if err != nil {
		return Target{}, err
	}
	return p.Check(sp)
}

func TestTransportRules(t *testing.T) {
	p, _ := New(nil, nil)
	for _, spec := range []string{"/tmp/repo", "./repo", "file:///tmp/repo", "git@github.com:o/r.git", "ssh://git@github.com/o/r"} {
		if _, err := check(t, p, spec); err == nil {
			t.Errorf("%q was allowed", spec)
		}
	}
	for _, spec := range []string{"https://user@evil.com/o/r", "github.com/o/../x", "github.com/o/r?x=1", "github.com/o//r", "github.com/o/r%2f"} {
		if _, err := check(t, p, spec); err == nil {
			t.Errorf("%q was allowed", spec)
		}
	}
	got, err := check(t, p, "Octocat/Hello-World")
	if err != nil || got != (Target{"github.com", "Octocat/Hello-World"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err = check(t, p, "https://GitLab.com/g/s/r.git"); err != nil || got != (Target{"gitlab.com", "g/s/r"}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestAllowlists(t *testing.T) {
	p, err := New([]string{"github.com", "gitlab.com"}, []string{"github.com/octo/one", "github.com/org/*", "gitlab.com/g/sub/*"})
	if err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string]bool{
		"octo/one":                 true,
		"Octo/One.git":             true, // GitHub names are case-insensitive
		"octo/two":                 false,
		"org/anything":             true,
		"org/a/b":                  true,
		"orgx/a":                   false,
		"gitlab.com/g/sub/r":       true,
		"gitlab.com/g/sub/x/y":     true,
		"gitlab.com/G/sub/r":       false, // case-sensitive off GitHub
		"gitlab.com/g/other/r":     false,
		"codeberg.org/octo/one":    false,
		"github.com:8080/octo/one": false,
	} {
		if _, err := check(t, p, spec); (err == nil) != want {
			t.Errorf("%q: allowed=%v want %v (%v)", spec, err == nil, want, err)
		}
	}
	hostOnly, _ := New([]string{"gitlab.com"}, nil)
	if _, err := check(t, hostOnly, "o/r"); err == nil || !strings.Contains(err.Error(), "host github.com") {
		t.Errorf("host allowlist: %v", err)
	}
	for _, bad := range []string{"octo", "github.com/o/*/x", "github.com/o/r*", "bad host/o/r"} {
		if _, err := New(nil, []string{bad}); err == nil {
			t.Errorf("pattern %q accepted", bad)
		}
	}
	if got := SplitList([]string{"a, b", "c", ""}); strings.Join(got, "|") != "a|b|c" {
		t.Errorf("SplitList = %v", got)
	}
}

func TestPortsAndFolding(t *testing.T) {
	byHost, _ := New([]string{"git.example.com:8443"}, nil)
	byRepo, _ := New(nil, []string{"gitlab.example.org:9443/g/*"})
	for _, c := range []struct {
		p    *Policy
		spec string
		want bool
	}{
		{byHost, "https://git.example.com:8443/o/r", true},
		{byHost, "https://git.example.com:8444/o/r", false},
		{byHost, "https://git.example.com/o/r", false},
		{byRepo, "https://gitlab.example.org:9443/g/r", true},
		{byRepo, "https://gitlab.example.org:9444/g/r", false},
	} {
		if _, err := check(t, c.p, c.spec); (err == nil) != c.want {
			t.Errorf("%q: allowed=%v want %v (%v)", c.spec, err == nil, c.want, err)
		}
	}
	open, _ := New(nil, nil)
	if got, err := check(t, open, "https://github.com:443/o/r"); err != nil || got.Host != "github.com" {
		t.Errorf("443 = %+v, %v", got, err)
	}
	if _, err := check(t, open, "https://github.com:8080/o/r"); err == nil {
		t.Error("explicit port 8080 allowed")
	}
	// The Kelvin sign lower-cases to ASCII k under Unicode folding.
	pk, _ := New(nil, []string{"github.com/kelvin/*"})
	if _, err := check(t, pk, "github.com/\u212Aelvin/x"); err == nil {
		t.Error("Unicode lookalike matched an ASCII pattern")
	}
	if a, b := (Target{"github.com", "Octo/Repo"}).Key(), (Target{"github.com", "octo/repo"}).Key(); a != b {
		t.Errorf("keys differ: %q %q", a, b)
	}
}

func TestIsPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"140.82.112.3": true, "2606:50c0:8000::154": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "0.0.0.0": false, "100.64.0.1": false, "::1": false,
		"fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "::": false,
		"64:ff9b::a00:1": false, "2002:7f00:1::": false, "224.0.0.1": false,
	} {
		if got := IsPublic(netip.MustParseAddr(s)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestClientRefusesNonPublicAtDial(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	// "localhost" resolves at dial time, so a name cannot hide the address.
	for _, url := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		_, err := NewClient(false).Get(url)
		if !errors.Is(err, ErrNonPublic) {
			t.Errorf("%s: %v", url, err)
		}
	}
	c := NewClient(true)
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestRedirectsStayOnHost(t *testing.T) {
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer other.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			return
		}
		http.Redirect(w, r, other.URL+"/x", http.StatusFound)
	}))
	defer srv.Close()
	c := NewClient(true)
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	req, _ := http.NewRequestWithContext(context.Background(), "GET", srv.URL+"/away", nil)
	if _, err := c.Do(req); err == nil || !strings.Contains(err.Error(), "redirects must stay") {
		t.Errorf("cross-host redirect: %v", err)
	}
	moved := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/o/old.git/info/refs":
			http.Redirect(w, r, "/o/new.git/info/refs", http.StatusMovedPermanently)
		case "/o/r/info/refs":
			http.Redirect(w, r, "/o/r.git/info/refs", http.StatusMovedPermanently)
		}
	}))
	defer moved.Close()
	for path, wantErr := range map[string]bool{"/o/old.git/info/refs": true, "/o/r/info/refs": false} {
		resp, err := c.Get(moved.URL + path)
		if (err != nil) != wantErr || (err != nil && !strings.Contains(err.Error(), "moved")) {
			t.Errorf("%s: %v", path, err)
		}
		if err == nil {
			resp.Body.Close()
		}
	}
}
