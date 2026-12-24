// realtimechannels.go — `realtime { client_channels }`, which Realtime channels
// a visitor's browser may publish to.
//
// A frame a client sends on a channel the list does not name is dropped by the
// slice, so a visitor cannot speak to the other visitors on a channel the owner
// never opened. A Function publishes whatever this says: the list governs clients
// only.
//
// The list is the whole truth, as `edge.allow` is: present, it replaces the
// slice's set, and an empty one closes every channel. Unlike `edge.allow`, a
// file with no block is also a declaration of nothing open, because a channel
// the file does not name must not stay open on the strength of an earlier
// apply.
package project

import (
	"fmt"
)

// declaredClientChannels reads `backbone.realtime.client_channels`: whether the
// file declares the list at all, and the list as written.
func declaredClientChannels(m *Manifest) (bool, []string, error) {
	if !m.Slice().Has("backbone", "realtime") {
		return false, nil, nil
	}
	raw, ok := m.Slice().Get("backbone", "realtime", "client_channels").([]any)
	if !ok {
		return false, nil, fmt.Errorf(`realtime.client_channels must be a list of channel names, such as ["chat", "room:*"]`)
	}
	channels := make([]string, 0, len(raw))
	for i, entry := range raw {
		s, ok := entry.(string)
		if !ok {
			return false, nil, fmt.Errorf("realtime.client_channels[%d]: %v is not a channel name", i, entry)
		}
		channels = append(channels, s)
	}
	return true, channels, nil
}

// preflightClientChannels runs before the first deploy step, so a list that
// cannot be sent refuses the file before any of it is applied. The grammar of
// each name is the schema's, checked when the file compiles.
func preflightClientChannels(m *Manifest) error {
	_, _, err := declaredClientChannels(m)
	return err
}
