package project

import (
	"testing"
)

// Every entry is a CIDR, or the file is refused naming the entry.
func TestEdgeAllow_PreflightRefusesWhatIsNotACIDR(t *testing.T) {
	for _, c := range []struct {
		allow any
		want  string
	}{
		{[]any{"203.0.113.0/24", "203.0.113.5"},
			`edge.allow[1]: "203.0.113.5" is an address, not a range; write "203.0.113.5/32" to allow that one address`},
		{[]any{"2001:db8::1"},
			`edge.allow[0]: "2001:db8::1" is an address, not a range; write "2001:db8::1/128" to allow that one address`},
		{[]any{"300.0.0.0/8"},
			`edge.allow[0]: "300.0.0.0/8" is not a CIDR, such as 203.0.113.0/24 or 2001:db8::/32`},
		{[]any{"office"},
			`edge.allow[0]: "office" is not a CIDR, such as 203.0.113.0/24 or 2001:db8::/32`},
		{[]any{24},
			`edge.allow[0]: 24 is not a CIDR, such as 203.0.113.0/24 or 2001:db8::/32`},
		{"203.0.113.0/24",
			`edge.allow must be a list of CIDRs, such as ["203.0.113.0/24"]`},
	} {
		m := edgeManifest(map[string]any{"allow": c.allow})
		err := preflightEdgeAllow(m)
		if err == nil || err.Error() != c.want {
			t.Errorf("preflight of %v = %v, want %q", c.allow, err, c.want)
		}
	}

	m := edgeManifest(map[string]any{"allow": []any{"203.0.113.0/24", "2001:db8::/32"}})
	if err := preflightEdgeAllow(m); err != nil {
		t.Errorf("a valid allowlist was refused: %v", err)
	}
}
