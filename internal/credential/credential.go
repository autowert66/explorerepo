// Package credential finds an HTTPS credential for a host without prompting:
// from environment tokens, then a netrc file, and optionally from the user's
// git credential helpers. A Cred names its source, never its secret, in
// anything meant for display.
package credential

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Cred is a user and password (or token) to send as HTTP Basic auth.
type Cred struct {
	User, Password string
	Source         string // where it came from, e.g. "GITHUB_TOKEN"; safe to print
}

func isHost(host string, names ...string) bool {
	for _, n := range names {
		if strings.EqualFold(host, n) {
			return true
		}
	}
	return false
}

// EnvNames lists the token variables consulted for host, in order.
func EnvNames(host string) []string {
	names := []string{"EXPLOREREPO_TOKEN"}
	switch {
	case isHost(host, "github.com", "gist.github.com"):
		names = append(names, "GH_TOKEN", "GITHUB_TOKEN")
	case isHost(host, "gitlab.com"):
		names = append(names, "GITLAB_TOKEN")
	}
	return names
}

// FromEnv returns the token from the first set variable of EnvNames(host).
func FromEnv(host string, getenv func(string) string) *Cred {
	for _, n := range EnvNames(host) {
		tok := getenv(n)
		if tok == "" {
			continue
		}
		user := "x-access-token"
		if isHost(host, "gitlab.com") {
			user = "oauth2"
		}
		return &Cred{User: user, Password: tok, Source: n}
	}
	return nil
}

// NetrcPaths lists the netrc files to try: $NETRC alone when set, else
// ~/.netrc (and ~/_netrc on Windows).
func NetrcPaths(getenv func(string) string) []string {
	if p := getenv("NETRC"); p != "" {
		return []string{p}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	ps := []string{filepath.Join(home, ".netrc")}
	if runtime.GOOS == "windows" {
		ps = append(ps, filepath.Join(home, "_netrc"))
	}
	return ps
}

// Netrc returns the login and password of the netrc entry for host, or of the
// default entry, from the first readable file in paths.
func Netrc(host string, paths []string) *Cred {
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if c := parseNetrc(string(b), host); c != nil {
			c.Source = "netrc"
			return c
		}
	}
	return nil
}

func parseNetrc(text, host string) *Cred {
	var toks []string
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(nil, 1<<20)
	macro := false
	for sc.Scan() {
		line := sc.Text()
		if macro {
			if strings.TrimSpace(line) == "" {
				macro = false
			}
			continue
		}
		f := strings.Fields(line)
		for i, t := range f {
			if t == "macdef" {
				macro = true
				f = f[:i]
				break
			}
		}
		toks = append(toks, f...)
	}
	var match, def *Cred
	var cur *Cred
	for i := 0; i < len(toks); i++ {
		switch toks[i] {
		case "machine":
			if i+1 >= len(toks) {
				break
			}
			i++
			cur = nil
			if strings.EqualFold(toks[i], host) && match == nil {
				cur = &Cred{}
				match = cur
			}
		case "default":
			cur = nil
			if def == nil {
				def = &Cred{}
				cur = def
			}
		case "login", "password":
			if i+1 >= len(toks) {
				break
			}
			i++
			if cur == nil {
				continue
			}
			if toks[i-1] == "login" {
				cur.User = toks[i]
			} else {
				cur.Password = toks[i]
			}
		case "account":
			i++
		}
	}
	for _, c := range []*Cred{match, def} {
		if c != nil && c.Password != "" {
			return c
		}
	}
	return nil
}

// Find looks for a credential without prompting or running any process:
// environment tokens first, then netrc.
func Find(host string, getenv func(string) string) *Cred {
	if c := FromEnv(host, getenv); c != nil {
		return c
	}
	return Netrc(host, NetrcPaths(getenv))
}

// gitTimeout bounds one git credential helper run.
const gitTimeout = 15 * time.Second

// Git asks "git credential fill" for host and path once, with every
// interactive prompt disabled. Helpers may still consult a keychain.
func Git(ctx context.Context, host, path string) (*Cred, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "credential", "fill")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=" + host + "\npath=" + strings.TrimPrefix(path, "/") + "\n\n")
	cmd.Env = gitEnv(os.Environ())
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, errors.New("git credential fill failed")
	}
	c := &Cred{Source: "git credential helper"}
	for _, l := range strings.Split(out.String(), "\n") {
		k, v, _ := strings.Cut(strings.TrimRight(l, "\r"), "=")
		switch k {
		case "username":
			c.User = v
		case "password":
			c.Password = v
		}
	}
	if c.Password == "" {
		return nil, errors.New("git credential fill returned no password")
	}
	return c, nil
}

// gitEnv drops the askpass variables and forbids terminal and GUI prompts.
func gitEnv(env []string) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_ASKPASS=") || strings.HasPrefix(kv, "SSH_ASKPASS=") ||
			strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") || strings.HasPrefix(kv, "GCM_INTERACTIVE=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
}
