package account

import (
	"strings"
	"testing"
)

// A deleted account's username is retired for good (the platform refuses it at signup), so the CLI no longer says it is free
// again; and the delete's answer carries what was refunded and what granted credit was forfeited, which the CLI says.
func TestDeletedMessage_SaysTheUsernameIsRetiredAndTheBalance(t *testing.T) {
	plain := deletedMessage("alice", nil)
	if !strings.Contains(plain, "the username 'alice' is retired: nobody can register it again") {
		t.Errorf("a delete with no balance says %q", plain)
	}
	if strings.Contains(plain, "free") || strings.Contains(plain, "Refunded") || strings.Contains(plain, "Forfeited") {
		t.Errorf("a delete with no balance says %q", plain)
	}
	both := deletedMessage("alice", []byte(`{"refunded_cents":2050,"forfeited_cents":500}`))
	for _, want := range []string{"Refunded €20.50 to the payments it came from.", "Forfeited €5.00 of credit Drift had granted"} {
		if !strings.Contains(both, want) {
			t.Errorf("the message lacks %q:\n%s", want, both)
		}
	}
}
