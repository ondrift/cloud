// edgelinks.go — `edge.links`, the slices of the same owner this slice may
// call or front.
//
// Present, the key is the whole truth: an apply adds every declared link the
// slice does not hold and removes every live link the file does not name, and
// `drift plan` shows both. Absent, the live links are left exactly as they are.
// An empty list is a declaration — no links — and removes them all.
//
// Whether a target is a slice of the same owner is the platform's to decide.
package project

import (
	"fmt"
	"strings"
)

// declaredLinks is `edge.links` in the platform's spelling (lowercased,
// trimmed), each name once, in the order the file gives them.
func declaredLinks(m *Manifest) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range m.Slice().Strings("edge", "links") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// preflightEdgeLinks runs before the first deploy step. The one refusal it can
// make without the platform is a link to the slice itself.
func preflightEdgeLinks(m *Manifest) error {
	if !m.Slice().Has("edge", "links") {
		return nil
	}
	for _, name := range declaredLinks(m) {
		if name == strings.ToLower(m.Name()) {
			return fmt.Errorf("edge.links names %q, the slice this file is applied to; a slice cannot link to itself", name)
		}
	}
	return nil
}
