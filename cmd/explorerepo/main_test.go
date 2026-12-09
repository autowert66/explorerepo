package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/autowert66/explorerepo/internal/builtins"
	"github.com/autowert66/explorerepo/internal/color"
	"github.com/autowert66/explorerepo/internal/testutil"
)

func exec(t *testing.T, stdin string, args ...string) (out, errOut string, code int) {
	t.Helper()
	t.Setenv("EXPLOREREPO_CACHE", t.TempDir())
	t.Setenv("EXPLOREREPO_CONFIG", filepath.Join(t.TempDir(), "config")) // never the developer's own
	t.Setenv("EXPLOREREPO_TRANSPORT", "")
	t.Setenv("EXPLOREREPO_AUTH", "")
	t.Setenv("FORCE_COLOR", "") // the developer's shell must not color test output
	t.Setenv("CLICOLOR_FORCE", "")
	var o, e bytes.Buffer
	code = run(args, strings.NewReader(stdin), &o, &e)
	return o.String(), e.String(), code
}

func TestModes(t *testing.T) {
	f := testutil.NewFixture(t)
	base := []string{"--repo", f.Bare}
	with := func(rest ...string) []string { return append(append([]string{}, base...), rest...) }

	out, _, code := exec(t, "", with("-c", "cat a/a.txt")...)
	if out != "alpha v2\n" || code != 0 {
		t.Errorf("-c: %q %d", out, code)
	}
	out, _, code = exec(t, "", with("cat", "a/a.txt")...)
	if out != "alpha v2\n" || code != 0 {
		t.Errorf("argv: %q %d", out, code)
	}
	// argv form needs no quoting: the pattern reaches grep untouched
	out, _, code = exec(t, "", with("grep", "-rn", "needle in", "a")...)
	if out != "a/b/c/d/needle.txt:2:needle in a haystack\n" || code != 0 {
		t.Errorf("argv grep: %q %d", out, code)
	}
	out, _, code = exec(t, "cd a\nls | wc -l\nexit 3\n", base...)
	if out != "4\n" || code != 3 {
		t.Errorf("stdin script: %q %d", out, code)
	}
	out, _, code = exec(t, "", with("--rev", "v1", "-c", "cat a/a.txt")...)
	if out != "alpha\n" || code != 0 {
		t.Errorf("--rev: %q %d", out, code)
	}
	out, _, code = exec(t, "", with("--hash", f.Commit1.String(), "cat", "a/a.txt")...)
	if out != "alpha\n" || code != 0 {
		t.Errorf("--hash: %q %d", out, code)
	}
	t.Setenv("EXPLOREREPO_REPO", f.Bare)
	out, _, code = exec(t, "", "cat", "a/a.txt")
	if out != "alpha v2\n" || code != 0 {
		t.Errorf("EXPLOREREPO_REPO: %q %d", out, code)
	}
}

// TestLocalNonBareRepo runs --repo against a normal checkout (not the bare
// clone). The local transport used to pass --strict, which refused any
// repository that was not itself a git directory.
func TestMCPRejectsUnsafeSettings(t *testing.T) {
	for _, args := range [][]string{
		{"mcp", "--auth", "auto"},             // credentials need an allowlist
		{"mcp", "--auth", "git"},              // never runs git
		{"mcp", "--allow-repo", "github.com"}, // not a pattern
		{"mcp", "--allow-host", "bad host"},   // not a host
	} {
		if out, errOut, code := exec(t, "", args...); code == 0 {
			t.Errorf("%v accepted: %q %q", args, out, errOut)
		}
	}
	if out, _, code := exec(t, "", "mcp", "--help"); code != 0 || !strings.Contains(out, "--allow-repo") {
		t.Errorf("mcp --help: %q %d", out, code)
	}
}

func TestServeHTTPShutsDownOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, addr, "/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }), time.Second, func(string, ...any) {}, nil)
	}()
	var resp *http.Response
	for i := 0; i < 50; i++ {
		if resp, err = http.Get("http://" + addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveHTTP: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no shutdown after cancel")
	}
}

func TestLocalNonBareRepo(t *testing.T) {
	f := testutil.NewFixture(t)
	out, errOut, code := exec(t, "", "--repo", f.Work, "-c", "cat a/a.txt")
	if out != "alpha v2\n" || code != 0 {
		t.Fatalf("--repo <non-bare>: %q (code %d) stderr %q", out, code, errOut)
	}
}

func TestExitCodes(t *testing.T) {
	f := testutil.NewFixture(t)
	cases := []struct {
		args []string
		code int
		err  string
	}{
		{[]string{}, 2, "--repo is required"},
		{[]string{"--repo", f.Bare, "--rev", "nope", "ls"}, 128, `unknown revision "nope"`},
		{[]string{"--repo", f.Bare, "--rev", f.Commit1.String()[:10], "ls"}, 128, "use a full 40-character OID"},
		{[]string{"--repo", "/does/not/exist", "ls"}, 128, "does not appear to be a git repository"},
		{[]string{"--repo", f.Bare, "--max-output", "abc", "ls"}, 128, "invalid size"},
		{[]string{"--repo", f.Bare, "nosuchcmd"}, 127, "command not available"},
		{[]string{"--repo", f.Bare, "cat", "nope"}, 1, "No such file or directory"},
		{[]string{"--repo", f.Bare, "-c", "exit 7"}, 7, ""},
		{[]string{"--repo", f.Bare, "-c", "false"}, 1, ""},
		{[]string{"--repo", f.Bare, "-c", "if then"}, 2, "syntax error"},
		{[]string{"--repo", f.Bare, "grep", "needle", "a/b/c/d/d.txt"}, 1, ""},
	}
	for _, c := range cases {
		_, errOut, code := exec(t, "", c.args...)
		if code != c.code || !strings.Contains(errOut, c.err) {
			t.Errorf("%v: code %d (want %d) stderr %q", c.args, code, c.code, errOut)
		}
	}
}

func TestHelpNeedsNoRepo(t *testing.T) {
	out, _, code := exec(t, "", "help")
	if code != 0 || !strings.Contains(out, "grep") || !strings.Contains(out, "pull") {
		t.Errorf("help: %d %q", code, out[:min(80, len(out))])
	}
	if n := strings.Count(out, "\n"); n > 60 {
		t.Errorf("help is %d lines; keep it under ~60", n)
	}
	out, _, _ = exec(t, "", "help", "pull")
	if !strings.Contains(out, "REAL disk") {
		t.Errorf("help pull: %q", out)
	}
	for topic, want := range map[string]string{"repos": "gitlab.com", "flags": "--max-fetch", "about": "Exit", "agents": "explorerepo --repo"} {
		out, _, code := exec(t, "", "help", topic)
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("help %s: %d %q", topic, code, out)
		}
	}
	if out, _, _ := exec(t, "", "help", "agents"); strings.Count(out, "\n") != 1 {
		t.Errorf("help agents must be exactly one line: %q", out)
	}
	// A name that is neither a topic nor a command is a usage error, not silence.
	if out, _, code := exec(t, "", "help", "nonsense"); code != 2 || !strings.Contains(out, "no such command or topic") {
		t.Errorf("help nonsense: %d %q", code, out)
	}
	if _, _, code := exec(t, "", "help", "repos", "extra"); code != 2 {
		t.Errorf("help repos extra: %d, want 2", code)
	}
}

func TestUsageAndVersion(t *testing.T) {
	out, errOut, code := exec(t, "", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "help repos") || !strings.Contains(out, "help flags") {
		t.Errorf("--help: %d stdout %q stderr %q", code, out, errOut)
	}
	// --help TOPIC is the topic, like `help TOPIC`; bare --help stays the usage.
	topic, _, _ := exec(t, "", "help", "repos")
	out, _, code = exec(t, "", "--help", "repos")
	if code != 0 || out != topic || strings.Contains(out, "usage: explorerepo") {
		t.Errorf("--help repos: %d %q", code, out)
	}
	if out, _, code := exec(t, "", "--help", "nonsense"); code != 2 || !strings.Contains(out, "no such command or topic") {
		t.Errorf("--help nonsense: %d %q", code, out)
	}
	_, errOut, code = exec(t, "", "--no-such-flag")
	if code == 0 || !strings.Contains(errOut, "usage:") {
		t.Errorf("bad flag: %d %q", code, errOut)
	}
	for _, args := range [][]string{{"--version"}, {"version"}} {
		out, _, code := exec(t, "", args...)
		if code != 0 || !strings.HasPrefix(out, "explorerepo ") || !strings.Contains(out, builtins.Source) {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
}

func TestReadmeQuotesAgentsLine(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), builtins.AgentsLine) {
		t.Errorf("README.md does not contain builtins.AgentsLine verbatim; update one to match the other")
	}
}

// TestHostListInSync keeps the host and SPEC list in the usage, 'help repos'
// and the README from drifting apart as hosts are added or removed.
func TestHostListInSync(t *testing.T) {
	help, _, code := exec(t, "", "help", "repos")
	if code != 0 {
		t.Fatalf("help repos: %d", code)
	}
	usage, _, _ := exec(t, "", "--help")
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := strings.ToLower(string(b))
	help = strings.ToLower(help)
	for _, host := range []string{"gitlab.com", "gist", "bitbucket", "codeberg", "googlesource.com", "git.sr.ht", "git.kernel.org"} {
		if !strings.Contains(help, host) {
			t.Errorf("help repos does not mention %s", host)
		}
		if !strings.Contains(readme, host) {
			t.Errorf("README does not mention %s", host)
		}
	}
	for _, want := range []string{"gitlab.com", "gist:", "ssh://"} {
		if !strings.Contains(usage, want) {
			t.Errorf("--help usage does not mention %s", want)
		}
	}
}

func TestHelpListsOnlyWorkingCommands(t *testing.T) {
	f := testutil.NewFixture(t)
	help, _, _ := exec(t, "", "help")
	for _, name := range []string{"cat", "head", "tail", "sed", "wc", "nl", "stat", "ls", "tree", "find", "grep", "rg",
		"sort", "uniq", "cut", "tr", "xargs", "basename", "dirname", "tee", "refs", "log", "git", "pull"} {
		if !strings.Contains(help, name) {
			t.Errorf("help does not mention %s", name)
		}
		_, errOut, code := exec(t, "", "--repo", f.Bare, "-c", name+" --help-flag-that-does-not-exist </dev/null >/dev/null")
		if code == 127 || strings.Contains(errOut, "command not available") {
			t.Errorf("%s listed in help but not available", name)
		}
	}
}

func TestByteSizeFlag(t *testing.T) {
	cases := map[string]int64{"100": 100, "1K": 1024, "2k": 2048, "3M": 3 << 20, "1G": 1 << 30, "5MB": 5 << 20}
	for in, want := range cases {
		var b byteSize
		if err := b.Set(in); err != nil || int64(b) != want {
			t.Errorf("%s: %d %v", in, b, err)
		}
	}
	for _, bad := range []string{"", "abc", "-1", "1X"} {
		var b byteSize
		if err := b.Set(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestMaxOutputFlag(t *testing.T) {
	f := testutil.NewFixture(t)
	out, errOut, code := exec(t, "", "--repo", f.Bare, "--max-output", "2K", "cat", "data/big.txt")
	if len(out) != 2048 || code != 0 || !strings.Contains(errOut, "output truncated at 2 KiB") {
		t.Errorf("len %d code %d stderr %q", len(out), code, errOut)
	}
}

func TestDebugCommands(t *testing.T) {
	f := testutil.NewFixture(t)
	out, _, code := exec(t, "", "--repo", f.Bare, "debug", "lsrefs", "HEAD", "refs/tags/")
	if code != 0 || !strings.Contains(out, f.Commit2.String()+" HEAD symref-target:refs/heads/main") || !strings.Contains(out, "peeled:"+f.Commit1.String()) {
		t.Errorf("lsrefs: %d\n%s", code, out)
	}
	out, _, code = exec(t, "", "--repo", f.Bare, "debug", "fetch", f.Commit2.String(), "--filter", "tree:0", "--deepen", "1")
	if code != 0 || !strings.Contains(out, f.Commit2.String()+" commit") || !strings.Contains(out, "# 1 objects") {
		t.Errorf("fetch: %d\n%s", code, out)
	}
}

func TestTransportFlags(t *testing.T) {
	f := testutil.NewFixture(t)
	for _, args := range [][]string{
		{"--https", "--no-https"}, {"--https", "--transport", "ssh"}, {"--transport", "ftp"}, {"--auth", "maybe"},
	} {
		if _, _, code := exec(t, "", append([]string{"--repo", f.Bare}, append(args, "ls")...)...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	_, errOut, code := exec(t, "", "--repo", "github.com/o/r", "--transport", "ssh", "--auth", "none", "ls")
	if code != exitSetup || !strings.Contains(errOut, "conflicts") {
		t.Errorf("ssh with auth none: %d %q", code, errOut)
	}
	t.Setenv("EXPLOREREPO_AUTH", "bogus")
	var e bytes.Buffer
	if code = run([]string{"--repo", f.Bare, "ls"}, strings.NewReader(""), &bytes.Buffer{}, &e); code != exitSetup || !strings.Contains(e.String(), "EXPLOREREPO_AUTH") {
		t.Errorf("bad env: %d %q", code, e.String())
	}
}

func TestCheck(t *testing.T) {
	f := testutil.NewFixture(t)
	out, _, code := exec(t, "", "--repo", f.Bare, "--check")
	for _, want := range []string{"ok   connect", "ok   tree", "ok   subtree", "ok   blob", "verdict: works over local"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("--check: %d, missing %q in\n%s", code, want, out)
		}
	}
	out, _, code = exec(t, "", "--repo", "/does/not/exist", "--check")
	if code != 128 || !strings.Contains(out, "FAIL connect") || !strings.Contains(out, "cannot read") {
		t.Errorf("--check on a missing repo: %d\n%s", code, out)
	}
}

// TestColor: plain unless asked for; styled help strips back to the plain text;
// inside a script only output going straight to the terminal is styled.
func TestColor(t *testing.T) {
	plain, _, _ := exec(t, "", "--help")
	if strings.Contains(plain, "\x1b[") {
		t.Fatalf("--help colored without a terminal: %q", plain)
	}
	out, _, code := exec(t, "", "--color=always", "--help")
	if code != 0 || !strings.Contains(out, "\x1b[") || color.Strip(out) != plain {
		t.Errorf("--color=always --help: %d %q", code, out)
	}
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("NO_COLOR", "1")
	if out, _, _ := run2(t, "--help"); out != plain {
		t.Errorf("NO_COLOR ignored: %q", out)
	}
	if out, _, _ := exec(t, "", "--color=always", "help", "agents"); strings.Contains(out, "\x1b[") {
		t.Errorf("help agents must stay plain: %q", out)
	}
	if _, errOut, code := exec(t, "", "--color=yes", "help"); code != 2 || !strings.Contains(errOut, "--color") {
		t.Errorf("--color=yes: %d %q", code, errOut)
	}

	f := testutil.NewFixture(t)
	out, _, _ = exec(t, "", "--repo", f.Bare, "--color=always", "-c", "help | head -1; help flags")
	first, rest, _ := strings.Cut(out, "\n")
	if strings.Contains(first, "\x1b[") || !strings.Contains(rest, "\x1b[") {
		t.Errorf("piped help styled or direct help plain: %q", out)
	}
	if out, _, _ := exec(t, "", "--repo", f.Bare, "--color=always", "help"); !strings.Contains(out, "\x1b[") {
		t.Errorf("help builtin not styled: %q", out[:min(80, len(out))])
	}
}

// TestShellColors: ls/tree, rg/grep and log style their output, and the escapes
// strip back to exactly the plain text. --no-decorate keeps log's content
// independent of color so the two runs are comparable.
func TestShellColors(t *testing.T) {
	f := testutil.NewFixture(t)
	for _, script := range []string{
		"ls a", "ls -l a", "tree a",
		"rg needle a", "rg --files a",
		"grep -rn needle a", "grep -rl needle a",
		"git log --oneline --no-decorate", "git log --no-decorate",
	} {
		colored, _, _ := exec(t, "", "--repo", f.Bare, "--color=always", "-c", script)
		plain, _, _ := exec(t, "", "--repo", f.Bare, "--color=never", "-c", script)
		if !strings.Contains(colored, "\x1b[") {
			t.Errorf("%q not colored: %q", script, colored)
		}
		if got := color.Strip(colored); got != plain {
			t.Errorf("%q: stripped %q, want %q", script, got, plain)
		}
	}
	// Output into a pipe stays plain even with --color=always.
	out, _, _ := exec(t, "", "--repo", f.Bare, "--color=always", "-c", "ls a | wc -l; rg needle a | wc -l")
	if strings.Contains(out, "\x1b[") {
		t.Errorf("piped output colored: %q", out)
	}
}

// TestLogDecorations: our ref decorations match git's --decorate=short exactly.
func TestLogDecorations(t *testing.T) {
	f := testutil.NewFixture(t)
	want := map[string]string{}
	for _, ln := range strings.Split(testutil.Git(t, f.Bare, nil, "log", "--decorate=short", "--no-color", "--format=%H%d"), "\n") {
		oid, dec, _ := strings.Cut(ln, " ")
		want[oid] = strings.TrimSpace(dec)
	}
	out, _, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", "git log --decorate")
	if code != 0 {
		t.Fatalf("git log: %d %q", code, out)
	}
	got := map[string]string{}
	for _, ln := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(ln, "commit ")
		if !ok {
			continue
		}
		oid, dec, _ := strings.Cut(rest, " ")
		got[oid] = strings.TrimSpace(dec)
	}
	if len(got) == 0 {
		t.Fatalf("no commits parsed: %q", out)
	}
	for oid, w := range want {
		if g, ok := got[oid]; ok && g != w {
			t.Errorf("%s: decorations %q, want %q", oid, g, w)
		}
	}
	// The hash and the decorations are colored for a terminal.
	out, _, _ = exec(t, "", "--repo", f.Bare, "--color=always", "-c", "git log --oneline --decorate -1")
	if !strings.Contains(out, "\x1b[33m") || !strings.Contains(out, "\x1b[1;36mHEAD") {
		t.Errorf("log not colored/decorated: %q", out)
	}
}

// TestLogFormat checks log/git log --format, --pretty and --date against the
// real git CLI on the fixture repository.
func TestLogFormat(t *testing.T) {
	f := testutil.NewFixture(t)
	dates := []string{"default", "short", "iso", "iso-strict", "rfc", "relative", "raw", "unix"}
	formats := []string{
		"%H", "%h %s", "%H %T %P %p", "%an <%ae> %al", "%cn %ce %cl",
		"%ad|%aD|%ar|%at|%ai|%aI", "%cd|%cD|%cr|%ct|%ci|%cI",
		"%d", "%D", "%f", "%b", "%B", "%n%%%x41%q", "%C(yellow)%h%Creset %s", "%m %G? %GT",
	}
	for _, format := range formats {
		for _, date := range dates {
			want := testutil.Git(t, f.Bare, nil, "--no-pager", "log", "--date="+date, "--format="+format)
			script := "git log --date=" + date + " --format='" + format + "'"
			out, errOut, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", script)
			if code != 0 || strings.TrimSpace(out) != want {
				t.Errorf("%s: code %d, out %q, err %q; want %q", script, code, out, errOut, want)
			}
		}
	}
	// --format terminates every commit with a newline; --pretty=format: does not.
	withNL, _, _ := exec(t, "", "--repo", f.Bare, "--color=never", "-c", "git log --format=%H")
	noNL, _, _ := exec(t, "", "--repo", f.Bare, "--color=never", "-c", "git log --pretty=format:%H")
	if !strings.HasSuffix(withNL, "\n") || strings.HasSuffix(noNL, "\n") {
		t.Errorf("--format/--pretty=format: trailing newline: %q / %q", withNL, noNL)
	}
	// Presets and the default block match git too.
	for _, args := range [][]string{
		{"log"},
		{"log", "-1"},
		{"log", "--oneline"},
		{"log", "--pretty=oneline"},
		{"log", "--pretty=medium"},
		{"log", "--date=short"},
		{"log", "--date=relative"},
	} {
		want := testutil.Git(t, f.Bare, nil, append([]string{"--no-pager"}, args...)...)
		script := "git " + strings.Join(args, " ")
		out, errOut, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", script)
		if code != 0 || strings.TrimSpace(out) != want {
			t.Errorf("%s: code %d, out %q, err %q; want %q", script, code, out, errOut, want)
		}
	}
	// Rejected options exit 2 with a message.
	for _, script := range []string{"git log --date=bogus", "git log --date=", "git log --pretty=bogus", "git log --pretty=default"} {
		if _, errOut, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", script); code != 2 || errOut == "" {
			t.Errorf("%s: code %d, err %q", script, code, errOut)
		}
	}
	// An empty template is suppressed: --format= and tformat: print nothing,
	// while format: leaves one separator newline per commit after the first.
	commits := len(strings.Split(testutil.Git(t, f.Bare, nil, "--no-pager", "log", "--format=%H"), "\n"))
	for _, c := range []struct{ script, want string }{
		{"git log --format=", ""},
		{"git log --pretty=", ""},
		{"git log --pretty=tformat:", ""},
		{"git log --pretty=format:", strings.Repeat("\n", commits-1)},
	} {
		out, errOut, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", c.script)
		if code != 0 || out != c.want {
			t.Errorf("%s: code %d, out %q, err %q; want %q", c.script, code, out, errOut, c.want)
		}
	}
	// --format, --pretty and --oneline apply left to right (the last wins).
	for _, args := range [][]string{
		{"log", "-1", "--format=%H", "--oneline"},
		{"log", "-1", "--oneline", "--pretty=oneline"},
		{"log", "-1", "--pretty=oneline", "--decorate"},
	} {
		want := testutil.Git(t, f.Bare, nil, append([]string{"--no-pager"}, args...)...)
		script := "git " + strings.Join(args, " ")
		out, errOut, code := exec(t, "", "--repo", f.Bare, "--color=never", "-c", script)
		if code != 0 || strings.TrimSpace(out) != want {
			t.Errorf("%s: code %d, out %q, err %q; want %q", script, code, out, errOut, want)
		}
	}
}

// TestLogDefaultBlockEdges covers the default (medium) block for a merge commit
// (the Merge: line) and an empty commit message, compared byte-for-byte with git.
func TestLogDefaultBlockEdges(t *testing.T) {
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, work, nil, "init", "-q", "-b", "main")
	testutil.Git(t, work, nil, "commit", "-q", "--allow-empty", "-m", "base")
	testutil.Git(t, work, nil, "checkout", "-q", "-b", "side")
	if err := os.WriteFile(filepath.Join(work, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, work, nil, "add", "-A")
	testutil.Git(t, work, nil, "commit", "-q", "-m", "side")
	testutil.Git(t, work, nil, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(work, "m.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, work, nil, "add", "-A")
	testutil.Git(t, work, nil, "commit", "-q", "-m", "main")
	testutil.Git(t, work, nil, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	testutil.Git(t, work, nil, "commit", "-q", "--allow-empty", "--allow-empty-message", "-m", "")
	bare := filepath.Join(tmp, "bare.git")
	testutil.Git(t, tmp, nil, "clone", "-q", "--bare", work, bare)
	testutil.Git(t, bare, nil, "config", "uploadpack.allowFilter", "true")
	testutil.Git(t, bare, nil, "config", "uploadpack.allowAnySHA1InWant", "true")
	testutil.Git(t, bare, nil, "repack", "-adf", "-q")

	// git's helper trims, and our last line ends with a newline, so the bytes
	// should equal git's trimmed output plus that newline.
	for _, script := range []string{"git log", "git log -1", "git log -2"} {
		want := testutil.Git(t, bare, nil, append([]string{"--no-pager"}, strings.Fields(script)[1:]...)...)
		out, errOut, code := exec(t, "", "--repo", bare, "--color=never", "-c", script)
		if code != 0 || out != want+"\n" {
			t.Errorf("%s: code %d, out %q, err %q; want %q + newline", script, code, out, errOut, want)
		}
	}
	out, _, _ := exec(t, "", "--repo", bare, "--color=never", "-c", "git log")
	if !strings.Contains(out, "\nMerge: ") {
		t.Errorf("merge commit has no Merge: line:\n%s", out)
	}
	if strings.Contains(out, "\n    \n") {
		t.Errorf("empty message left an indented blank line:\n%q", out)
	}
}

// run2 is exec without resetting the color environment.
func run2(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var o, e bytes.Buffer
	code := run(args, strings.NewReader(""), &o, &e)
	return o.String(), e.String(), code
}
