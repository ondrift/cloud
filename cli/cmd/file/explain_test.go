package file

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// explainOut runs `drift file explain` with args and returns what it printed.
func explainOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := getExplainCmd()
	cmd.SetOut(&out)
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// Bare explain lists the blocks a Driftfile can hold, and needs no schema and
// no network: the format is this binary's own.
func TestExplain_ListsTheBlocksOffline(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no cached schema anywhere
	out, err := explainOut(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"BLOCKS:", `slice "name" {}`, "atomic {}", "backbone {}", "canvas {}", `environment "name" {}`} {
		if !strings.Contains(out, want) {
			t.Errorf("bare explain does not list %q:\n%s", want, out)
		}
	}
}

// A block prints its labels, its attributes with their types and whether each
// is required, and the blocks inside it.
func TestExplain_ABlock(t *testing.T) {
	out, err := explainOut(t, "atomic.backend.function")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`BLOCK:  function "trigger" {}`, "inside atomic.backend",
		// A function names a handler, and a flow is a block of its own.
		"handler = string\n",
		`memory = size ("32MiB": whole KiB, MiB or GiB)   -required-`,
		"cron = string\n",
		"BLOCKS:", "auth {}",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("explain atomic.backend.function does not print %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "flow = ") {
		t.Errorf("explain atomic.backend.function prints a flow attribute, which a function does not take:\n%s", out)
	}
}

// A flow is a block of its own, beside the function block: the backend lists it, and it
// prints the file it needs and none of what builds or guards code.
func TestExplain_AFlowBlock(t *testing.T) {
	backend, err := explainOut(t, "atomic.backend")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`function "trigger" {}`, `flow "trigger" {}`, `worker "name" {}`} {
		if !strings.Contains(backend, want) {
			t.Errorf("explain atomic.backend does not list %q:\n%s", want, backend)
		}
	}

	out, err := explainOut(t, "atomic.backend.flow")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`BLOCK:  flow "trigger" {}`, "inside atomic.backend",
		"file = string   -required-",
		`memory = size ("32MiB": whole KiB, MiB or GiB)   -required-`,
		"cron = string\n", "secrets = list of string\n", "BLOCKS:", `alert "name" {}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("explain atomic.backend.flow does not print %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"handler = ", "dir = ", "response = ", "stream = ", "concurrent = ", "auth {}"} {
		if strings.Contains(out, not) {
			t.Errorf("explain atomic.backend.flow prints %q, which a flow does not take:\n%s", not, out)
		}
	}
}

// An attribute prints its type, where it sits, and its whole description.
func TestExplain_AnAttribute(t *testing.T) {
	out, err := explainOut(t, "atomic.backend.function.memory")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ATTRIBUTE:  memory = size", "-required-", `inside function "trigger"`, "rewrites it from what the slice measured"} {
		if !strings.Contains(out, want) {
			t.Errorf("explain atomic.backend.function.memory does not print %q:\n%s", want, out)
		}
	}
}

// --recursive prints the whole tree under a path.
func TestExplain_Recursive(t *testing.T) {
	out, err := explainOut(t, "slice", "--recursive")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"limits {", "backup_retention = duration"} {
		if !strings.Contains(out, want) {
			t.Errorf("explain slice --recursive does not print %q:\n%s", want, out)
		}
	}
}

// A name one edit away is suggested, and what the block does hold is listed.
func TestExplain_AnUnknownNameSuggestsTheNearest(t *testing.T) {
	_, err := explainOut(t, "atomic.backend.functio")
	if err == nil {
		t.Fatal("an unknown name was explained")
	}
	for _, want := range []string{`a backend block holds no block or attribute "functio"`, "did you mean: function", "available here:"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q:\n%v", want, err)
		}
	}
}

// What belongs to `drift file resolve` is refused by naming it: a path on disk,
// or an environment.
func TestExplain_RefusesWhatBelongsToResolve(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "Driftfile"), []byte("slice \"x\" {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"Driftfile"}, {"./anything"}, {"--env", "staging"}} {
		_, err := explainOut(t, args...)
		if err == nil || !strings.Contains(err.Error(), "drift file resolve") {
			t.Errorf("explain %v: got %v, want a refusal naming drift file resolve", args, err)
		}
	}
}
