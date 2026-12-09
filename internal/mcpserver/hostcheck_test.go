package mcpserver

import "testing"

func TestHostCheck(t *testing.T) {
	enforce := HostCheck{Enforce: true, Trusted: []string{"Tunnel.example.com", "proxy.test:8443"}}
	tests := []struct {
		name        string
		c           HostCheck
		local, host string
		want        bool
	}{
		{"loopback host", enforce, "127.0.0.1:8080", "127.0.0.1:8080", true},
		{"localhost", enforce, "127.0.0.1:8080", "localhost:8080", true},
		{"ipv6 loopback", enforce, "[::1]:8080", "[::1]:8080", true},
		{"foreign host rejected", enforce, "127.0.0.1:8080", "evil.example.org", false},
		{"trusted name any port", enforce, "127.0.0.1:8080", "tunnel.example.com", true},
		{"trusted name with port", enforce, "127.0.0.1:8080", "TUNNEL.example.com:443", true},
		{"trusted host:port exact", enforce, "127.0.0.1:8080", "proxy.test:8443", true},
		{"trusted host:port other port", enforce, "127.0.0.1:8080", "proxy.test:80", false},
		{"public listener not checked", enforce, "0.0.0.0:8080", "evil.example.org", true},
		{"not enforced", HostCheck{}, "127.0.0.1:8080", "evil.example.org", true},
	}
	for _, tc := range tests {
		if got := tc.c.Allowed(tc.local, tc.host); got != tc.want {
			t.Errorf("%s: Allowed(%q, %q) = %v, want %v", tc.name, tc.local, tc.host, got, tc.want)
		}
	}
}
