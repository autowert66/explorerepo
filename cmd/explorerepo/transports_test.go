package main

import (
	"strings"
	"testing"

	"github.com/autowert66/explorerepo/internal/config"
	"github.com/autowert66/explorerepo/internal/repospec"
)

func noEnv(string) string { return "" }

func kinds(ts []namedTransport) string {
	var k []string
	for _, t := range ts {
		k = append(k, t.kind)
	}
	return strings.Join(k, ",")
}

func TestTransportOrder(t *testing.T) {
	web, _ := repospec.Parse("github.com/o/r")
	scp, _ := repospec.Parse("git@github.com:o/r.git")
	for _, c := range []struct {
		spec *repospec.Spec
		set  config.Settings
		want string
	}{
		{web, config.Settings{Transport: "auto", Auth: "auto"}, "https,ssh"},
		{scp, config.Settings{Transport: "auto", Auth: "auto"}, "ssh,https"},
		{scp, config.Settings{Transport: "auto", Auth: "none"}, "https"},
		{web, config.Settings{Transport: "https", Auth: "git"}, "https"},
		{web, config.Settings{Transport: "ssh", Auth: "auto"}, "ssh"},
	} {
		if got := kinds(buildTransports(c.spec, c.set, true, noEnv, nil)); got != c.want {
			t.Errorf("%+v: %s, want %s", c.set, got, c.want)
		}
	}
}

func TestHTTPSLabelAndCacheKey(t *testing.T) {
	spec, _ := repospec.Parse("github.com/o/r")
	env := func(k string) string {
		if k == "GITHUB_TOKEN" {
			return "secret"
		}
		return ""
	}
	auto := config.Settings{Transport: "auto", Auth: "auto"}
	none := config.Settings{Transport: "auto", Auth: "none"}
	if l := httpsTransport(spec, auto, env, nil).label; l != "https (credential: GITHUB_TOKEN)" {
		t.Errorf("label = %q", l)
	}
	if l := httpsTransport(spec, none, env, nil).label; l != "https (anonymous)" {
		t.Errorf("auth none label = %q", l)
	}
	if cacheKey(spec, auto) == cacheKey(spec, none) || cacheKey(spec, none) != spec.CacheKey() {
		t.Error("credentialed and public-only runs must not share a refs cache key")
	}
}
