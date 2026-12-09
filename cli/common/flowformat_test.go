package common

import (
	"encoding/json"
	"os"
	"testing"
)

// The `flow` key is the Driftfile format's 3.1.0: a minor, additive step. A CLI
// that compiles a function's `flow` implements it, and says so on every request,
// so the platform can tell this client from one that cannot read the key.
func TestTheCLIImplementsTheDriftfileFormatThatHasTheFlowKey(t *testing.T) {
	if DriftfileMajor(ImplementedDriftfileFormat) != 3 || driftfileMinor(ImplementedDriftfileFormat) < 1 {
		t.Errorf("ImplementedDriftfileFormat = %q, and the `flow` key arrived in 3.1.0", ImplementedDriftfileFormat)
	}
}

// The committed copy of the platform's Driftfile schema is the one that carries
// the key, so the tests compile `flow` against the format that defines it.
func TestTheCommittedDriftfileSchemaHasTheFlowKey(t *testing.T) {
	raw, err := os.ReadFile("../testdata/driftfile.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Definitions struct {
			AtomicEntry struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"atomicEntry"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Definitions.AtomicEntry.Properties["flow"]; !ok {
		t.Error("cli/testdata/driftfile.schema.json has no `flow` key on a function: copy the platform's " +
			"src/common/driftfile/driftfile.schema.json over it")
	}
}

// The flow format the tests run against is committed beside it, for the same
// reason: a pipeline never depends on what the platform serves today. It is at
// least the format the CLI writes.
func TestTheCommittedFlowSchemaIsAtLeastTheFormatTheCLIWrites(t *testing.T) {
	raw, err := os.ReadFile("../testdata/flow.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := flowFormatOf(raw); got < ImplementedFlowFormat {
		t.Errorf("cli/testdata/flow.schema.json runs flow formats up to %d and the CLI writes %d: copy the "+
			"platform's src/common/flow/flow.schema.json over it", got, ImplementedFlowFormat)
	}
}
