package builtins

import (
	"io"
	"testing"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
)

func TestLogPretty(t *testing.T) {
	env := &Env{Stderr: io.Discard}
	cases := []struct {
		args []string
		want logPrettyOpts
		ok   bool
	}{
		{nil, logPrettyOpts{}, true},
		{[]string{"--oneline"}, logPrettyOpts{oneline: true, abbrev: true}, true},
		{[]string{"--pretty=oneline"}, logPrettyOpts{oneline: true}, true},
		{[]string{"--pretty", "format:%h %s"}, logPrettyOpts{custom: true, tmpl: "%h %s"}, true},
		{[]string{"--pretty=tformat:%h"}, logPrettyOpts{custom: true, tmpl: "%h", tformat: true}, true},
		{[]string{"--format=%H"}, logPrettyOpts{custom: true, tmpl: "%H", tformat: true}, true},
		{[]string{"--format", "%H"}, logPrettyOpts{custom: true, tmpl: "%H", tformat: true}, true},
		{[]string{"--format="}, logPrettyOpts{custom: true, tformat: true}, true},
		{[]string{"--pretty="}, logPrettyOpts{custom: true, tformat: true}, true},
		{[]string{"--pretty=format:"}, logPrettyOpts{custom: true}, true},
		{[]string{"--pretty=medium"}, logPrettyOpts{}, true},
		{[]string{"--oneline", "--pretty=oneline"}, logPrettyOpts{oneline: true, abbrev: true}, true},
		{[]string{"--pretty=oneline", "--oneline"}, logPrettyOpts{oneline: true, abbrev: true}, true},
		{[]string{"--format=%H", "--oneline"}, logPrettyOpts{oneline: true, abbrev: true}, true},
		{[]string{"--oneline", "--format=%H"}, logPrettyOpts{custom: true, tmpl: "%H", tformat: true}, true},
		{[]string{"--format=%H", "--", "--oneline"}, logPrettyOpts{custom: true, tmpl: "%H", tformat: true}, true},
		{[]string{"--pretty=bogus"}, logPrettyOpts{}, false},
	}
	for _, c := range cases {
		got, ok := env.logPretty(c.args)
		if ok != c.ok || got != c.want {
			t.Errorf("logPretty(%v) = %+v, %v; want %+v, %v", c.args, got, ok, c.want, c.ok)
		}
	}
}

func TestParseLogDate(t *testing.T) {
	cases := map[string]struct {
		mode  string
		local bool
		ok    bool
	}{
		"":               {"", false, false},
		"default":        {"default", false, true},
		"short":          {"short", false, true},
		"iso":            {"iso", false, true},
		"iso8601":        {"iso", false, true},
		"iso-strict":     {"iso-strict", false, true},
		"iso8601-strict": {"iso-strict", false, true},
		"rfc":            {"rfc", false, true},
		"rfc2822":        {"rfc", false, true},
		"relative":       {"relative", false, true},
		"raw":            {"raw", false, true},
		"unix":           {"unix", false, true},
		"iso-local":      {"iso", true, true},
		"local":          {"default", true, true},
		"bogus":          {"", false, false},
	}
	for in, want := range cases {
		got, ok := parseLogDate(in)
		if ok != want.ok {
			t.Errorf("parseLogDate(%q) ok = %v, want %v", in, ok, want.ok)
			continue
		}
		if ok && (got.mode != want.mode || got.local != want.local) {
			t.Errorf("parseLogDate(%q) = %+v, want mode %q local %v", in, got, want.mode, want.local)
		}
	}
}

func TestFormatLogDate(t *testing.T) {
	tm := time.Unix(1112911993, 0).In(time.FixedZone("", -7*3600)) // Thu Apr 7 15:13:13 2005 -0700
	now := tm
	cases := []struct{ mode, want string }{
		{"default", "Thu Apr 7 15:13:13 2005 -0700"},
		{"short", "2005-04-07"},
		{"iso", "2005-04-07 15:13:13 -0700"},
		{"iso-strict", "2005-04-07T15:13:13-07:00"},
		{"rfc", "Thu, 7 Apr 2005 15:13:13 -0700"},
		{"raw", "1112911993 -0700"},
		{"unix", "1112911993"},
	}
	for _, c := range cases {
		d, _ := parseLogDate(c.mode)
		if got := formatLogDate(tm, d, now); got != c.want {
			t.Errorf("formatLogDate %s = %q, want %q", c.mode, got, c.want)
		}
	}
	// iso-strict uses Z at UTC.
	d, _ := parseLogDate("iso-strict")
	if got := formatLogDate(tm.UTC(), d, now); got != "2005-04-07T22:13:13Z" {
		t.Errorf("utc iso-strict = %q", got)
	}
}

func TestRelativeLogDate(t *testing.T) {
	base := time.Unix(1700000000, 0)
	cases := []struct {
		delta int64
		want  string
	}{
		{-5, "in the future"},
		{1, "1 second ago"},
		{89, "89 seconds ago"},
		{90, "2 minutes ago"},
		{5400, "2 hours ago"},
		{129600, "2 days ago"},
		{1209600, "2 weeks ago"},
		{2592000, "4 weeks ago"},
		{8640000, "3 months ago"},
		{34560000, "1 year, 1 month ago"},
		{172800000, "5 years ago"},
	}
	for _, c := range cases {
		got := relativeLogDate(base, base.Add(time.Duration(c.delta)*time.Second))
		if got != c.want {
			t.Errorf("relativeLogDate(delta %d) = %q, want %q", c.delta, got, c.want)
		}
	}
}

func TestMessageParts(t *testing.T) {
	cases := []struct {
		msg, subject, body string
	}{
		{"first line\nsecond line\n\nbody para\nmore body\n", "first line second line", "body para\nmore body\n"},
		{"\n\nbody only\n", "body only", ""},
		{"solo\n", "solo", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		subj, body := messageParts(c.msg)
		if subj != c.subject || body != c.body {
			t.Errorf("messageParts(%q) = %q, %q; want %q, %q", c.msg, subj, body, c.subject, c.body)
		}
	}
}

func TestSanitizeSubject(t *testing.T) {
	cases := map[string]string{
		"  Weird: Subject?! (with) /slashes/ and   spaces  ": "Weird-Subject-with-slashes-and-spaces",
		"foo.bar..baz":     "foo.bar.baz",
		"trailing...":      "trailing",
		"under_score-dash": "under_score-dash",
		"":                 "",
	}
	for in, want := range cases {
		if got := sanitizeSubject(in); got != want {
			t.Errorf("sanitizeSubject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderLogFormat(t *testing.T) {
	oid, _ := object.ParseOID("0123456789abcdef0123456789abcdef01234567")
	tree, _ := object.ParseOID("1111111111111111111111111111111111111111")
	parent, _ := object.ParseOID("2222222222222222222222222222222222222222")
	tm := time.Unix(1700000000, 0).In(time.FixedZone("", 2*3600))
	ci := &object.CommitInfo{
		Tree:       tree,
		Parents:    []object.OID{parent},
		Author:     "Ada Lovelace <ada@example.com>",
		Committer:  "Grace Hopper <grace@example.com>",
		Time:       tm,
		AuthorTime: tm,
		Message:    "subject line\nsecond\n\nbody\n",
	}
	env := &Env{}
	v := logView{oid: oid, ci: ci}
	cases := []struct{ tmpl, want string }{
		{"%H", "0123456789abcdef0123456789abcdef01234567"},
		{"%h", "0123456"},
		{"%T", "1111111111111111111111111111111111111111"},
		{"%P", "2222222222222222222222222222222222222222"},
		{"%p", "2222222"},
		{"%an <%ae> %al", "Ada Lovelace <ada@example.com> ada"},
		{"%cn %ce", "Grace Hopper grace@example.com"},
		{"%s", "subject line second"},
		{"%f", "subject-line"},
		{"%b", "body\n"},
		{"%B", "subject line\nsecond\n\nbody\n"},
		{"%n%%%x41", "\n%A"},
		{"%q", "%q"},
		{"%Cred%h%Creset", "0123456"},
		{"%Cbogus", "%Cbogus"},
		{"x%C", "x%C"},
		{"%C(red", "%C(red"},
		{"%G?", "N"},
		{"%GT", "undefined"},
		{"%gD%gd%gs", ""},
		{"%m", ">"},
	}
	for _, c := range cases {
		if got := env.renderLogFormat(c.tmpl, v, logDate{mode: "default"}, tm); got != c.want {
			t.Errorf("renderLogFormat(%q) = %q, want %q", c.tmpl, got, c.want)
		}
	}
}
