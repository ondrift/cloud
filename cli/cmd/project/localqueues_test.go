package project

import (
	"path/filepath"
	"testing"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
)

// On a slice, `drift apply` creates every declared queue before any slot runs,
// so a consumer polling one that nothing has pushed to reads it empty.
// `drift atomic run` reads the Driftfile through FunctionSpecsInDir, and that
// read has to publish the declared queues for the SDK's local store, or the
// same consumer fails on a laptop.
func TestFunctionSpecsInDir_PublishesTheDeclaredQueues(t *testing.T) {
	withRealSchema(t)
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "atomic"))
	mustWrite(t, filepath.Join(root, "atomic", "main.go"),
		"package main\n\nimport \"context\"\n\nfunc Sequencer(ctx context.Context) error { return nil }\n")
	mustWrite(t, filepath.Join(root, "Driftfile"), "slice \"demo\" {}\n"+
		"atomic {\n  backend \"default\" {\n    worker \"sequencer\" {\n      handler = \"Sequencer\"\n      memory = \"64MiB\"\n    }\n  }\n}\n"+
		"backbone {\n  queue \"txs\" {}\n  queue \"blocks\" {}\n}\n")
	t.Cleanup(func() { atomic_cmd.SetDeclaredQueues(nil) })

	if _, err := FunctionSpecsInDir(filepath.Join(root, "atomic")); err != nil {
		t.Fatal(err)
	}
	if got := atomic_cmd.DeclaredQueuesEnv(); got != atomic_cmd.DeclaredQueuesEnvVar+"=blocks,txs" {
		t.Errorf("the local run would hand the SDK %q, want both declared queues", got)
	}
}
