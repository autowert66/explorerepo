// Package policy decides which repositories a server that takes repository
// specs from untrusted callers may open, and builds the HTTP client that
// enforces the network side of that decision. Callers cannot widen it: the
// operator fixes it at startup.
//
// Only HTTPS to a public address is ever allowed. Local paths, file:// URLs,
// ssh and plain http are refused, and so is any host that resolves to a
// loopback, private, link-local or otherwise non-public address, checked when
// the connection is made so that DNS rebinding cannot get around it.
package policy

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/autowert66/explorerepo/internal/repospec"
)

// Policy is an allowlist over hosts and repositories. The zero value allows
// every public host.
type Policy struct {
	hosts map[string]bool
	repos []pattern
}

type pattern struct {
	host   string // lower case, with port if the pattern has one
	path   string // no leading slash, no .git; "" with prefix matches the whole host
	prefix bool   // pattern ended in "/*": matches anything below path
	text   string // as given, for messages
}

// Target is a repository that passed the policy, in normalized form.
type Target struct {
	Host string // lower case, with the port if one was given
	Path string // slash-separated, no leading slash, no .git suffix
}

// New builds a policy. hosts are exact host names; repos are patterns of the
// form host/owner/repo, host/owner/* or host/group/sub/*, where a trailing /*
// matches everything below that path and a bare host/* matches the host. When
// both lists are set a repository must satisfy both; when neither is, any
// public host is allowed.
func New(hosts, repos []string) (*Policy, error) {
	p := &Policy{}
	for _, h := range hosts {
		h = strings.TrimSuffix(asciiLower(strings.TrimSpace(h)), ":443")
		if h == "" {
			continue
		}
		if !hostRe.MatchString(h) {
			return nil, fmt.Errorf("invalid allowed host %q", h)
		}
		if p.hosts == nil {
			p.hosts = map[string]bool{}
		}
		p.hosts[h] = true
	}
	for _, r := range repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		pt, err := parsePattern(r)
		if err != nil {
			return nil, err
		}
		p.repos = append(p.repos, pt)
	}
	return p, nil
}

// SplitList flattens repeated flag values that may each hold a comma-separated
// list.
func SplitList(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func parsePattern(s string) (pattern, error) {
	pt := pattern{text: s}
	rest := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://"), "/")
	host, p, _ := strings.Cut(rest, "/")
	pt.host = strings.TrimSuffix(asciiLower(host), ":443")
	if !hostRe.MatchString(pt.host) {
		return pt, fmt.Errorf("invalid repository pattern %q (want host/owner/repo or host/owner/*)", s)
	}
	switch {
	case p == "*":
		pt.prefix, p = true, ""
	case strings.HasSuffix(p, "/*"):
		pt.prefix, p = true, strings.TrimSuffix(p, "/*")
	}
	p = strings.TrimSuffix(p, ".git")
	if strings.Contains(p, "*") || (p == "" && !pt.prefix) {
		return pt, fmt.Errorf("invalid repository pattern %q (want host/owner/repo or host/owner/*)", s)
	}
	if p != "" && badPath(p) {
		return pt, fmt.Errorf("invalid repository pattern %q", s)
	}
	pt.path = p
	return pt, nil
}

// hostRe accepts a DNS name or IPv4 address with an optional port. It rejects
// user info, brackets, whitespace and everything else that could change what
// URL a spec turns into.
var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// badPath reports a repository path that is not plain: dot segments, empty
// segments, or characters that would be read as a query, fragment or escape.
func badPath(p string) bool {
	if strings.ContainsAny(p, "?#%\\") {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// Check validates a parsed repository spec against the transport rules and the
// allowlists. The returned Target holds the normalized host and path.
func (p *Policy) Check(sp *repospec.Spec) (Target, error) {
	switch {
	case sp.Local:
		return Target{}, fmt.Errorf("local repositories are not available here; use owner/repo or an https URL")
	case sp.ExplicitSSH || sp.User != "" && sp.User != "git":
		return Target{}, fmt.Errorf("ssh repository specs are not available here; use owner/repo or an https URL")
	}
	host := asciiLower(sp.Host)
	if !hostRe.MatchString(host) {
		return Target{}, fmt.Errorf("invalid host %q", sp.Host)
	}
	host, err := p.checkPort(host)
	if err != nil {
		return Target{}, err
	}
	rp := strings.TrimSuffix(strings.Trim(sp.Path, "/"), ".git")
	if rp == "" || badPath(rp) {
		return Target{}, fmt.Errorf("invalid repository path %q", sp.Path)
	}
	t := Target{Host: host, Path: rp}
	if len(p.hosts) > 0 && !p.hosts[host] {
		return Target{}, fmt.Errorf("host %s is not allowed on this server", host)
	}
	if len(p.repos) > 0 && !p.allowedRepo(t) {
		return Target{}, fmt.Errorf("repository %s/%s is not allowed on this server", t.Host, t.Path)
	}
	return t, nil
}

// checkPort drops the default port and refuses any other unless the operator
// named that exact host:port, in --allow-host or in a repository pattern: an
// open choice of port would let a caller probe services on an allowed host.
func (p *Policy) checkPort(host string) (string, error) {
	name, port, ok := strings.Cut(host, ":")
	if !ok {
		return host, nil
	}
	if port == "443" {
		return name, nil
	}
	named := p.hosts[host]
	for _, pt := range p.repos {
		named = named || pt.host == host
	}
	if !named {
		return "", fmt.Errorf("explicit port %s is not allowed on this server (only 443, or a host:port the operator allows)", port)
	}
	return host, nil
}

// Key identifies the repository for caching: the normalized host and path.
func (t Target) Key() string {
	p := t.Path
	if isGitHub(t.Host) {
		p = asciiLower(p)
	}
	return t.Host + "/" + p
}

// asciiLower lower-cases ASCII letters only. Unicode folding would equate
// distinct names (the Kelvin sign with k) and let one pass for another.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func (p *Policy) allowedRepo(t Target) bool {
	for _, pt := range p.repos {
		if pt.host != t.Host {
			continue
		}
		if pt.matches(t.Host, t.Path) {
			return true
		}
	}
	return false
}

// matches compares paths exactly, except on GitHub where owner and repository
// names are case-insensitive.
func (pt pattern) matches(host, p string) bool {
	if isGitHub(host) {
		p, pt.path = asciiLower(p), asciiLower(pt.path)
	}
	if !pt.prefix {
		return p == pt.path
	}
	return pt.path == "" || p == pt.path || strings.HasPrefix(p, pt.path+"/")
}

func isGitHub(host string) bool { return host == "github.com" || host == "gist.github.com" }

// nonPublic lists the address ranges a connection is never made to, beyond
// what net/netip classifies as loopback, private, link-local, multicast or
// unspecified.
var nonPublic = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, including broadcast
		"64:ff9b:1::/48",  // local-use NAT64
		"100::/64",        // discard-only
		"2001:db8::/32",   // documentation
		"fec0::/10",       // deprecated site-local
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// IsPublic reports whether ip is a globally routable unicast address.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Is6() {
		// NAT64 (64:ff9b::/96) and 6to4 (2002::/16) wrap an IPv4 address; judge that one.
		b := ip.As16()
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]) {
			return IsPublic(netip.AddrFrom4([4]byte(b[12:16])))
		}
		if b[0] == 0x20 && b[1] == 0x02 {
			return IsPublic(netip.AddrFrom4([4]byte(b[2:6])))
		}
	}
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
