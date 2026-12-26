package atomic_cmd

import (
	"slices"
	"strings"
	"testing"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
)

// The function process is told the declared response format, and an inherited
// value never stands in for one the Driftfile does not declare.
func TestProcessEnv_CarriesTheDeclaredResponseFormat(t *testing.T) {
	t.Setenv("DRIFT_RESPONSE", "raw")
	for _, declared := range []string{"json", ""} {
		env := (&devRunner{srcDir: t.TempDir(), port: 3000, response: declared}).processEnv()
		last := ""
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, "DRIFT_RESPONSE="); ok {
				last = "=" + v
			}
		}
		if last != "="+declared {
			t.Errorf("declared %q: the environment ends with DRIFT_RESPONSE%s", declared, last)
		}
	}
}

// Every language's function process carries the declared queues, so the SDK's
// in-process store creates them before the function's first queue call, as
// `drift apply` creates them on a slice.
func TestProcessEnv_CarriesTheDeclaredQueues(t *testing.T) {
	t.Cleanup(func() { atomic_cmd.SetDeclaredQueues(nil) })
	r := &devRunner{srcDir: t.TempDir(), port: 3000}

	atomic_cmd.SetDeclaredQueues([]string{"txs"})
	if env := r.processEnv(); !slices.Contains(env, atomic_cmd.DeclaredQueuesEnvVar+"=txs") {
		t.Errorf("the function's environment does not name the declared queue: %v", env)
	}

	atomic_cmd.SetDeclaredQueues(nil)
	for _, e := range r.processEnv() {
		if strings.HasPrefix(e, atomic_cmd.DeclaredQueuesEnvVar+"=") {
			t.Errorf("nothing is declared, yet the environment carries %q", e)
		}
	}
}
