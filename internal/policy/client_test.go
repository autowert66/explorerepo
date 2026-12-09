package policy

import (
	"net/http"
	"net/url"
	"testing"
)

func TestSameHostRedirectPaths(t *testing.T) {
	cases := []struct {
		from, to string
		ok       bool
	}{
		{"https://gitlab.com/g/s.git/info/refs", "https://gitlab.com/g/s/info/refs", true},
		{"https://gitlab.com/g/s/info/refs", "https://gitlab.com/g/s.git/info/refs", true},
		{"https://gitlab.com/g/s.git/info/refs", "https://gitlab.com/G/S.git/info/refs", false},
		{"https://github.com/o/r.git/info/refs", "https://github.com/O/R.git/info/refs", true},
		{"https://gitlab.com/g/s.git/git-upload-pack", "https://gitlab.com/g/s.git/x.git/git-upload-pack", false},
	}
	for _, c := range cases {
		from, _ := url.Parse(c.from)
		to, _ := url.Parse(c.to)
		err := SameHostRedirect(&http.Request{URL: to}, []*http.Request{{URL: from}})
		if (err == nil) != c.ok {
			t.Errorf("%s -> %s: err=%v, want ok=%v", c.from, c.to, err, c.ok)
		}
	}
}
