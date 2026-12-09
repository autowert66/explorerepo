// Package config resolves the transport and authentication settings from, in
// order of precedence, a command-line flag, an environment variable, the config
// file and the built-in default.
package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Transport values.
const (
	Auto  = "auto"
	HTTPS = "https"
	SSH   = "ssh"
)

// Auth values (Auto is shared with Transport).
const (
	None = "none"
	Git  = "git"
)

// Environment variables that set the two settings and the file location.
const (
	EnvTransport = "EXPLOREREPO_TRANSPORT"
	EnvAuth      = "EXPLOREREPO_AUTH"
	EnvConfig    = "EXPLOREREPO_CONFIG"
)

// Settings are the resolved transport and auth modes.
type Settings struct {
	Transport string // auto, https or ssh
	Auth      string // auto, none or git
}

// ParseTransport validates a transport name.
func ParseTransport(s string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(s)); v {
	case Auto, HTTPS, SSH:
		return v, nil
	}
	return "", fmt.Errorf("invalid transport %q (want auto, https or ssh)", s)
}

// ParseAuth validates an auth mode.
func ParseAuth(s string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(s)); v {
	case Auto, None, Git:
		return v, nil
	}
	return "", fmt.Errorf("invalid auth %q (want auto, none or git)", s)
}

// Check reports a combination that cannot work: ssh is always credentialed, so
// it conflicts with auth none.
func (s Settings) Check() error {
	if s.Transport == SSH && s.Auth == None {
		return fmt.Errorf("transport ssh conflicts with auth none: ssh always uses your credentials; use --transport https (or auto) for public-only access")
	}
	return nil
}

// Path returns the config file location: $EXPLOREREPO_CONFIG, else
// explorerepo/config under the user config directory. It is empty when neither
// is available.
func Path(getenv func(string) string) string {
	if p := getenv(EnvConfig); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "explorerepo", "config")
}

// Load reads a config file of "key = value" lines; '#' starts a comment. A
// setting the file does not mention is left empty. A missing file is not an
// error.
func Load(path string) (Settings, error) {
	var s Settings
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return s, fmt.Errorf("%s:%d: expected \"key = value\"", path, n)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		switch key {
		case "transport":
			s.Transport, err = ParseTransport(val)
		case "auth":
			s.Auth, err = ParseAuth(val)
		default:
			err = fmt.Errorf("unknown key %q (want transport or auth)", key)
		}
		if err != nil {
			return s, fmt.Errorf("%s:%d: %v", path, n, err)
		}
	}
	return s, sc.Err()
}

// Resolve merges the flag values (empty when unset), the environment and the
// config file, falling back to auto for both settings.
func Resolve(flagTransport, flagAuth string, getenv func(string) string) (Settings, error) {
	file, err := Load(Path(getenv))
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	pick := func(dst *string, parse func(string) (string, error), flagV, envName, fileV string) error {
		for _, c := range []struct{ v, from string }{{flagV, ""}, {getenv(envName), envName + ": "}, {fileV, ""}} {
			if c.v == "" {
				continue
			}
			v, err := parse(c.v)
			if err != nil {
				return fmt.Errorf("%s%v", c.from, err)
			}
			*dst = v
			return nil
		}
		*dst = Auto
		return nil
	}
	if err := pick(&s.Transport, ParseTransport, flagTransport, EnvTransport, file.Transport); err != nil {
		return Settings{}, err
	}
	if err := pick(&s.Auth, ParseAuth, flagAuth, EnvAuth, file.Auth); err != nil {
		return Settings{}, err
	}
	return s, nil
}
