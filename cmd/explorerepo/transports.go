package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/credential"
	"github.com/autowert66/explorerepo/internal/repospec"
	"github.com/autowert66/explorerepo/internal/transport"
)

// namedTransport is one way to reach the repository, as tried by a run and
// listed by --check.
type namedTransport struct {
	kind  string // local, ssh or https
	label string // kind plus how it authenticates, for --check
	url   string
	tr    transport.Transport
}

// cacheKey is the refs cache key. Runs that may send credentials get their own
// key, so a public-only run (--auth none) never reads refs listed with them.
func cacheKey(spec *repospec.Spec, set config.Settings) string {
	if spec.Local || set.Auth == config.None {
		return spec.CacheKey()
	}
	return spec.CacheKey() + "-auth"
}

// buildTransports lists the transports a run tries, in order. With auto, HTTPS
// comes first and ssh is the fallback, except for a spec written as an ssh URL,
// which tries ssh first. --auth none never uses ssh, which is always
// credentialed.
func buildTransports(spec *repospec.Spec, set config.Settings, noMux bool, getenv func(string) string, logf func(string, ...any)) []namedTransport {
	if spec.Local {
		return []namedTransport{{"local", "local", spec.Path, transport.Local{Path: spec.Path}}}
	}
	https := httpsTransport(spec, set, getenv, logf)
	u := fmt.Sprintf("%s@%s:%s", spec.User, spec.Host, strings.TrimPrefix(spec.Path, "/"))
	if spec.Port != 0 {
		u = fmt.Sprintf("ssh://%s@%s:%d/%s", spec.User, spec.Host, spec.Port, strings.TrimPrefix(spec.Path, "/"))
	}
	ssh := namedTransport{"ssh", "ssh", u, transport.SSH{User: spec.User, Host: spec.Host, Port: spec.Port, Path: spec.Path, NoMux: noMux}}
	switch {
	case set.Transport == config.HTTPS || set.Transport == config.Auto && set.Auth == config.None:
		return []namedTransport{https}
	case set.Transport == config.SSH:
		return []namedTransport{ssh}
	case spec.ExplicitSSH:
		return []namedTransport{ssh, https}
	}
	return []namedTransport{https, ssh}
}

// combine makes one Transport of the list: the first, with the second as its
// fallback when there are two.
func combine(ts []namedTransport, logf func(string, ...any)) transport.Transport {
	if len(ts) == 1 {
		return ts[0].tr
	}
	return transport.Fallback{Primary: ts[0].tr, Secondary: ts[1].tr, Logf: logf}
}

// httpsTransport builds the HTTPS transport for a spec: anonymous with --auth
// none, otherwise with the credential found in the environment or netrc, or,
// with --auth git, one asked of the git credential helpers if the anonymous
// request is refused. An ssh port in the spec (ssh://host:2222/...) is not an
// HTTPS port, so the default is used.
func httpsTransport(spec *repospec.Spec, set config.Settings, getenv func(string) string, logf func(string, ...any)) namedTransport {
	h := transport.HTTP{Host: spec.Host, Path: spec.Path}
	label := "https (anonymous)"
	switch {
	case set.Auth == config.None:
		h.NoCredHint = "auth none: public repositories only"
	default:
		if c := credential.Find(spec.Host, getenv); c != nil {
			h.Cred = c
			label = "https (credential: " + c.Source + ")"
			if logf != nil {
				logf("https credential for %s from %s", spec.Host, c.Source)
			}
			break
		}
		h.NoCredHint = fmt.Sprintf("no credential for %s: set %s, use --auth git, or ssh", spec.Host, strings.Join(credential.EnvNames(spec.Host), "/"))
		if set.Auth == config.Git {
			var once sync.Once
			var got *credential.Cred
			h.Ask = func(ctx context.Context) *credential.Cred {
				once.Do(func() {
					c, err := credential.Git(ctx, spec.Host, spec.Path)
					if err != nil {
						if logf != nil {
							logf("%v", err)
						}
						return
					}
					got = c
				})
				return got
			}
			h.NoCredHint = fmt.Sprintf("no credential for %s in the environment, netrc or git credential helper; or use ssh", spec.Host)
			label = "https (anonymous, then git credential helper)"
		}
	}
	return namedTransport{"https", label, "https://" + spec.Host + "/" + strings.TrimPrefix(spec.Path, "/"), h}
}
