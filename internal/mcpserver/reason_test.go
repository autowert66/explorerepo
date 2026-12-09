package mcpserver

import "testing"

func TestReason(t *testing.T) {
	for in, want := range map[string]string{
		"explorerepo: repository x is not allowed":                                       "repository x is not allowed",
		"--- stderr ---\nexplorerepo: Post \"u\": context deadline exceeded\n[exit 2]\n": "Post \"u\": context deadline exceeded",
	} {
		if got := reason(in); got != want {
			t.Errorf("reason(%q) = %q, want %q", in, got, want)
		}
	}
}
