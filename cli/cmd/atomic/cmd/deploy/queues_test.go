package atomic_cmd

import "testing"

// The SDK's local store learns the declared queues from one variable, and no
// declaration means no variable rather than an empty one.
func TestDeclaredQueuesEnv(t *testing.T) {
	t.Cleanup(func() { SetDeclaredQueues(nil) })
	SetDeclaredQueues([]string{"txs", "jobs", "txs"})
	if got := DeclaredQueuesEnv(); got != DeclaredQueuesEnvVar+"=jobs,txs" {
		t.Errorf("DeclaredQueuesEnv() = %q", got)
	}
	SetDeclaredQueues(nil)
	if got := DeclaredQueuesEnv(); got != "" {
		t.Errorf("with nothing declared, DeclaredQueuesEnv() = %q, want empty", got)
	}
}
