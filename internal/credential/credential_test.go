package credential

import (
	"os"
	"path/filepath"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestFromEnvOrderAndUsers(t *testing.T) {
	c := FromEnv("github.com", env(map[string]string{"GITHUB_TOKEN": "b", "GH_TOKEN": "a"}))
	if c == nil || c.Password != "a" || c.User != "x-access-token" || c.Source != "GH_TOKEN" {
		t.Fatalf("%+v", c)
	}
	c = FromEnv("github.com", env(map[string]string{"GH_TOKEN": "a", "EXPLOREREPO_TOKEN": "e"}))
	if c.Source != "EXPLOREREPO_TOKEN" {
		t.Fatalf("%+v", c)
	}
	if c = FromEnv("gitlab.com", env(map[string]string{"GITLAB_TOKEN": "g"})); c == nil || c.User != "oauth2" {
		t.Fatalf("%+v", c)
	}
	if FromEnv("example.org", env(map[string]string{"GH_TOKEN": "a", "GITLAB_TOKEN": "g"})) != nil {
		t.Fatal("host-specific tokens must not leak to other hosts")
	}
}

func TestNetrc(t *testing.T) {
	p := filepath.Join(t.TempDir(), "netrc")
	body := "machine other.org login x password y\nmacdef init\n  machine example.org login bad password bad\n\n" +
		"machine example.org\n  login alice\n  password s3cret\ndefault login anon password pw\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := Netrc("EXAMPLE.org", []string{p}); c == nil || c.User != "alice" || c.Password != "s3cret" {
		t.Fatalf("%+v", c)
	}
	if c := Netrc("unlisted.net", []string{p}); c == nil || c.User != "anon" {
		t.Fatalf("default entry: %+v", c)
	}
	if Netrc("example.org", []string{filepath.Join(t.TempDir(), "missing")}) != nil {
		t.Fatal("missing file")
	}
}

func TestGitEnvDisablesPrompts(t *testing.T) {
	got := gitEnv([]string{"GIT_ASKPASS=x", "SSH_ASKPASS=y", "PATH=/bin"})
	want := map[string]bool{"PATH=/bin": true, "GIT_TERMINAL_PROMPT=0": true, "GCM_INTERACTIVE=never": true}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for _, kv := range got {
		if !want[kv] {
			t.Fatalf("%v", got)
		}
	}
}
