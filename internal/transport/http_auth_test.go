package transport

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/autowert66/explorerepo/internal/credential"
)

// tlsHTTP targets a test TLS server, whatever its certificate, with the
// production redirect policy.
func tlsHTTP(ts *httptest.Server) HTTP {
	u, _ := url.Parse(ts.URL)
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	return HTTP{Host: u.Host, Path: "/o/r.git", Client: &http.Client{Transport: tr, CheckRedirect: redirectPolicy}}
}

// authServer serves a repository that needs Basic auth with the given password
// and records the Authorization header of every request.
func authServer(t *testing.T, password string, seen *[]string) *httptest.Server {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.Header.Get("Authorization"))
		if _, pw, ok := r.BasicAuth(); !ok || pw != password {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		io.WriteString(w, pkt("# service=git-upload-pack\n")+"0000"+testAdvert)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestHTTPSendsCredential(t *testing.T) {
	var seen []string
	h := tlsHTTP(authServer(t, "tok", &seen))
	h.Cred = &credential.Cred{User: "x-access-token", Password: "tok", Source: "GH_TOKEN"}
	conn, err := h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "Basic ") {
		t.Fatalf("Authorization = %q", seen)
	}
}

func TestHTTPRefusalNamesSourceNotSecret(t *testing.T) {
	var seen []string
	h := tlsHTTP(authServer(t, "right", &seen))
	h.Cred = &credential.Cred{User: "u", Password: "wrong-secret", Source: "GITHUB_TOKEN"}
	_, err := h.Open(context.Background())
	if err == nil || !strings.Contains(err.Error(), "GITHUB_TOKEN") || strings.Contains(err.Error(), "wrong-secret") {
		t.Fatalf("err = %v", err)
	}
	h.Cred = nil
	h.NoCredHint = "no credential for host"
	if _, err = h.Open(context.Background()); err == nil || !strings.Contains(err.Error(), "private: no credential for host") {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPRejectedCredentialFallsBackToAnonymous(t *testing.T) {
	var seen []string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		io.WriteString(w, pkt("# service=git-upload-pack\n")+"0000"+testAdvert)
	}))
	defer ts.Close()
	h := tlsHTTP(ts)
	h.Cred = &credential.Cred{User: "u", Password: "expired", Source: "GH_TOKEN"}
	conn, err := h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if len(seen) != 2 || seen[0] == "" || seen[1] != "" {
		t.Fatalf("Authorization = %q", seen)
	}
	var seen2 []string
	h = tlsHTTP(authServer(t, "right", &seen2))
	h.Cred = &credential.Cred{User: "u", Password: "expired", Source: "GH_TOKEN"}
	if _, err = h.Open(context.Background()); err == nil || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPAskRetriesOnce(t *testing.T) {
	var seen []string
	h := tlsHTTP(authServer(t, "tok", &seen))
	var asked atomic.Int32
	h.Ask = func(context.Context) *credential.Cred {
		asked.Add(1)
		return &credential.Cred{User: "u", Password: "tok", Source: "git credential helper"}
	}
	conn, err := h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if asked.Load() != 1 || len(seen) != 2 || seen[0] != "" || seen[1] == "" {
		t.Fatalf("asked %d times, Authorization = %q", asked.Load(), seen)
	}
}

func TestRedirectToOtherHostDropsCredential(t *testing.T) {
	var got atomic.Value
	got.Store("untouched")
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		io.WriteString(w, pkt("# service=git-upload-pack\n")+"0000"+testAdvert)
	}))
	defer other.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer origin.Close()
	h := tlsHTTP(origin) // the two servers listen on different ports, so their hosts differ
	h.Cred = &credential.Cred{User: "u", Password: "tok", Source: "GH_TOKEN"}
	conn, err := h.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if v := got.Load(); v != "" {
		t.Fatalf("redirect target received Authorization %q", v)
	}
}

func TestPlainHTTPNeverCarriesCredential(t *testing.T) {
	h := HTTP{Scheme: "http", Host: "example.org", Path: "/o/r.git", Cred: &credential.Cred{User: "u", Password: "tok"}}
	req, _ := http.NewRequest("GET", h.base(), nil)
	h.authorize(req)
	if req.Header.Get("Authorization") != "" {
		t.Fatal("credential attached to a plain http request")
	}
}
