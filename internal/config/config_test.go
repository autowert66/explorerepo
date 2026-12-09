package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestPrecedence(t *testing.T) {
	p := write(t, "# comment\n\ntransport = ssh\nauth = git\n")
	env := map[string]string{EnvConfig: p}
	s, err := Resolve("", "", envOf(env))
	if err != nil || s != (Settings{SSH, Git}) {
		t.Fatalf("file: %+v, %v", s, err)
	}
	env[EnvTransport] = "https"
	if s, _ = Resolve("", "", envOf(env)); s.Transport != HTTPS || s.Auth != Git {
		t.Fatalf("env over file: %+v", s)
	}
	if s, _ = Resolve("auto", "none", envOf(env)); s != (Settings{Auto, None}) {
		t.Fatalf("flag over env: %+v", s)
	}
}

func TestMissingFileIsFine(t *testing.T) {
	s, err := Resolve("", "", envOf(map[string]string{EnvConfig: filepath.Join(t.TempDir(), "none")}))
	if err != nil || s != (Settings{Auto, Auto}) {
		t.Fatalf("%+v, %v", s, err)
	}
}

func TestBadFileNamesLine(t *testing.T) {
	for body, want := range map[string]string{
		"auth = git\nbogus = 1\n": ":2: unknown key",
		"transport = ftp\n":       ":1: invalid transport",
		"transport https\n":       ":1: expected",
	} {
		p := write(t, body)
		_, err := Resolve("", "", envOf(map[string]string{EnvConfig: p}))
		if err == nil || !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", body, err)
		}
	}
	if _, err := Resolve("", "", envOf(map[string]string{EnvConfig: "/nonexistent/x", EnvAuth: "yes"})); err == nil || !strings.Contains(err.Error(), EnvAuth) {
		t.Errorf("env error: %v", err)
	}
}

func TestSSHWithNoneConflicts(t *testing.T) {
	if err := (Settings{SSH, None}).Check(); err == nil {
		t.Fatal("want conflict")
	}
	if err := (Settings{Auto, None}).Check(); err != nil {
		t.Fatal(err)
	}
}
