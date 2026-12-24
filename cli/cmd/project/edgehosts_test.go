package project

import (
	"testing"
)

// An entry that cannot be sent is refused naming the entry.
func TestEdgeHosts_PreflightRefusesAnIncompleteEntry(t *testing.T) {
	for _, c := range []struct {
		hosts any
		want  string
	}{
		{[]any{map[string]any{"host": "admin.example.com"}},
			`edge.hosts[0]: an entry needs both a host and a slice, such as "admin.example.com" = "admin"`},
		{[]any{map[string]any{"host": "a.example.com", "slice": "a"}, map[string]any{"slice": "b"}},
			`edge.hosts[1]: an entry needs both a host and a slice, such as "admin.example.com" = "admin"`},
		{[]any{"admin.example.com"},
			`edge.hosts[0]: an entry needs both a host and a slice, such as "admin.example.com" = "admin"`},
		{"admin.example.com",
			`edge.hosts must be a list of {host, slice} entries`},
	} {
		err := preflightEdgeHosts(edgeManifest(map[string]any{"hosts": c.hosts}))
		if err == nil || err.Error() != c.want {
			t.Errorf("preflight of %v = %v, want %q", c.hosts, err, c.want)
		}
	}
}
