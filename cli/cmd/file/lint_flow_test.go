package file

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// `lint` is the compile `drift plan` runs, so a function that names a flow is held to
// the flow it names here too, with no account and no network. These tests are about
// the wiring: that lint reaches the flow rules, and says what it could not check.

// withFlowFormat adds the flow format the platform serves to the scratch HOME that
// withServedSchema made, from the committed copy.
func withFlowFormat(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "flow.schema.json"))
	if err != nil {
		t.Fatalf("the committed flow schema: %v", err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".drift", "flow.schema.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// lintFlowDoc is a flow started by a web request that answers POST.
const lintFlowDoc = `{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","suffix":"","who":"anyone","fields":[]}}],"edges":[]}`

// lintFlowFixture writes a project of one flow function labelled as asked, with an
// atomic folder beside it so lint takes the path that builds the code of a project.
func lintFlowFixture(t *testing.T, label string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "atomic"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "flows"), 0o750); err != nil {
		t.Fatal(err)
	}
	driftfile := "slice \"lintflow\" {}\natomic {\n  backend \"default\" {\n    function \"" + label + "\" {\n" +
		"      flow   = \"flows/orders.flow.json\"\n      memory = \"16MiB\"\n    }\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "Driftfile"), []byte(driftfile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flows", "orders.flow.json"), []byte(lintFlowDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLint_AFlowThatAgreesWithItsFunctionLintsClean(t *testing.T) {
	withServedSchema(t)
	withFlowFormat(t)
	dir := lintFlowFixture(t, "POST /orders")

	var out bytes.Buffer
	restore := redirectStdout(t, &out)
	err := getLintCmd().RunE(nil, []string{dir})
	restore()
	if err != nil {
		t.Fatalf("a project of one flow that agrees with its function must lint clean, got:\n%v", err)
	}
	if !strings.Contains(out.String(), `is valid (slice "lintflow")`) {
		t.Errorf("lint does not say what it validated:\n%s", out.String())
	}
}

func TestLint_AFlowThatDisagreesWithItsFunctionIsRefusedNamingBothSides(t *testing.T) {
	withServedSchema(t)
	withFlowFormat(t)
	dir := lintFlowFixture(t, "GET /orders")

	err := getLintCmd().RunE(nil, []string{dir})
	if err == nil {
		t.Fatal("a function labelled GET over a flow that answers POST was linted clean")
	}
	for _, want := range []string{`function "GET /orders"`, "flows/orders.flow.json", "POST", "GET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("lint does not say %q:\n%v", want, err)
		}
	}
}

// A machine that has never fetched the flow format cannot check a flow, and lint
// says so with the code that explains it instead of printing a pass.
func TestLint_AMachineWithNoFlowFormatCannotLintAFlow(t *testing.T) {
	withServedSchema(t) // the Driftfile's format, and not the flow's
	dir := lintFlowFixture(t, "POST /orders")

	err := getLintCmd().RunE(nil, []string{dir})
	if err == nil {
		t.Fatal("a flow was linted against no format")
	}
	if got := common.CodeOf(err); got != common.CodeNoFlowSchema {
		t.Errorf("CodeOf reads %q, want %s:\n%v", got, common.CodeNoFlowSchema, err)
	}
}
