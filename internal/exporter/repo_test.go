package exporter

import "testing"

func TestRemoteURLHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:token@example.com/r.git": "https://example.com/r.git",
		"https://example.com/r.git":            "https://example.com/r.git",
		"git@example.com:org/r.git":            "git@example.com:org/r.git",
	} {
		if got := withoutCredentials(in); got != want {
			t.Errorf("withoutCredentials(%q) = %q, want %q", in, got, want)
		}
	}
	for u, want := range map[string]bool{
		"/srv/repo":                 true,
		"file:///srv/repo":          true,
		"https://example.com/r.git": false,
		"git@example.com:org/r.git": false,
	} {
		if got := isLocal(u); got != want {
			t.Errorf("isLocal(%q) = %v, want %v", u, got, want)
		}
	}
}
