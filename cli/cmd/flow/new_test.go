package flow

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/cmd/project"
)

// What a printed block is wrapped in to be a Driftfile: the slice, the atomic block
// and a backend, as the printed text says to put it.
func driftfileAround(block string) string {
	return "slice \"shop\" {}\n\natomic {\n  backend \"default\" {\n" + block + "\n  }\n}\n\nbackbone {\n  queue \"jobs\" {}\n}\n"
}

// functionBlock lifts the block `drift flow new` printed out of its output.
var blockRe = regexp.MustCompile(`(?s)    function .*?\n    }\n`)

func printedBlock(t *testing.T, out string) string {
	t.Helper()
	block := blockRe.FindString(out)
	if block == "" {
		t.Fatalf("no function block was printed:\n%s", out)
	}
	return block
}

// Each way a flow is started has a flow to start from, and the block printed with it
// is one `drift apply` accepts: the file is a valid flow, and the Driftfile built
// around the block compiles with it, so the label and the step that starts the flow
// are made to agree.
func TestNew_WritesAValidFlowAndABlockThatCompilesWithIt(t *testing.T) {
	for _, tc := range []struct {
		trigger string
		args    []string
		label   string
		extra   []string // what the block says besides the label and the file
	}{
		{"http", []string{"orders", "--trigger", "http"}, `function "POST /orders"`, nil},
		{"http with an address", []string{"orders", "--trigger", "http", "--route", "orders/:id"}, `function "POST /orders/:id"`, nil},
		{"http by another route", []string{"orders", "--trigger", "http", "--route", "v2/orders"}, `function "POST /v2/orders"`, nil},
		{"form", []string{"contact", "--trigger", "form"}, `function "POST /contact"`, nil},
		{"queue", []string{"welcome", "--trigger", "queue", "--route", "jobs"}, `function "QUEUE jobs"`, nil},
		{"queue by the flow's name", []string{"jobs", "--trigger", "queue"}, `function "QUEUE jobs"`, nil},
		{"cron", []string{"nightly", "--trigger", "cron"}, `function "POST /nightly"`, []string{`cron   = "0 3 * * *"`, "must agree"}},
	} {
		t.Run(tc.trigger, func(t *testing.T) {
			dir := machine(t, false)
			out, _, err := run(t, "", append([]string{"new"}, tc.args...)...)
			if err != nil {
				t.Fatalf("drift flow new: %v", err)
			}

			name := tc.args[0]
			file := filepath.Join(dir, "flows", name+".flow.json")
			raw, rerr := os.ReadFile(file)
			if rerr != nil {
				t.Fatalf("no flow was written: %v", rerr)
			}
			if problems, perr := project.FlowShapeProblems(raw); perr != nil || len(problems) > 0 {
				t.Errorf("the flow that was written is not a valid flow: %v / %v\n%s", perr, problems, raw)
			}
			want := append([]string{tc.label, `flow   = "flows/` + name + `.flow.json"`, `memory = "16MiB"`,
				"drift flow check", "drift apply"}, tc.extra...)
			mustContain(t, out, want...)

			// The block and the flow, together, are a Driftfile that compiles.
			block := printedBlock(t, out)
			write(t, filepath.Join(dir, "Driftfile"), driftfileAround(block))
			if _, cerr := project.CompileDriftfile(filepath.Join(dir, "Driftfile")); cerr != nil {
				t.Errorf("the Driftfile built round the printed block was refused:\n%v\n%s", cerr, block)
			}
		})
	}
}

// A route that is a name and then an address with a part such as :id puts the
// address in the flow's web request step, and the name in the function's label, as
// the platform holds the two to.
func TestNew_AWebRouteWithAPartPutsItsAddressInTheFlow(t *testing.T) {
	dir := machine(t, false)
	if _, _, err := run(t, "", "new", "orders", "--trigger", "http", "--route", "orders/:id/items"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "flows", "orders.flow.json"))
	mustContain(t, string(raw), `"suffix": "/:id/items"`)
}

// With no route said, the flow's name is the route, lower-cased into one a function
// can have.
func TestNew_TheRouteDefaultsToTheFlowsName(t *testing.T) {
	machine(t, false)
	out, _, err := run(t, "", "new", "Orders.v2", "--trigger", "form")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, out, `function "POST /orders-v2"`, `flows/Orders.v2.flow.json`)
}

// What cannot make a flow, or a block, is refused before anything is written.
func TestNew_RefusesWhatCannotMakeAFlow(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"no trigger", []string{"orders"}, []string{"--trigger", "http", "form", "queue", "cron"}},
		{"a trigger that is not one", []string{"orders", "--trigger", "email"}, []string{`"email"`, "http, form, queue or cron"}},
		{"a name with a space", []string{"my orders", "--trigger", "http"}, []string{`"my orders"`, "letters, digits"}},
		{"a name that begins with a dot", []string{".orders", "--trigger", "http"}, []string{`".orders"`}},
		{"a name with a slash", []string{"a/b", "--trigger", "http"}, []string{`"a/b"`}},
		{"a name with two dots in a row", []string{"a..b", "--trigger", "http"}, []string{"flows/a..b.flow.json", "`..`"}},
		{"a route in capitals", []string{"orders", "--trigger", "http", "--route", "Orders"}, []string{`"Orders"`}},
		{"a route that begins with a part", []string{"orders", "--trigger", "http", "--route", ":id"}, []string{"begins with the part :id"}},
		{"a colon inside a part", []string{"orders", "--trigger", "http", "--route", "or:ders"}, []string{"colon inside"}},
		{"a queue name a queue cannot have", []string{"orders", "--trigger", "queue", "--route", "Mail_Jobs"}, []string{`"Mail_Jobs"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := machine(t, false)
			_, _, err := run(t, "", append([]string{"new"}, tc.args...)...)
			if err == nil {
				t.Fatal("a flow was made that cannot be one")
			}
			mustContain(t, err.Error(), tc.want...)
			if entries, _ := os.ReadDir(filepath.Join(dir, "flows")); len(entries) > 0 {
				t.Errorf("a file was written for a refusal: %v", entries)
			}
		})
	}
}

// A flow that is there is never replaced.
func TestNew_NeverReplacesAFlowThatIsThere(t *testing.T) {
	dir := machine(t, false)
	write(t, filepath.Join(dir, "flows", "orders.flow.json"), "my own work")

	_, _, err := run(t, "", "new", "orders", "--trigger", "http")
	if err == nil || !strings.Contains(err.Error(), "flows/orders.flow.json exists already") {
		t.Fatalf("a flow that is there was written over, or refused without a word: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "flows", "orders.flow.json")); string(raw) != "my own work" {
		t.Errorf("the flow that was there was changed: %q", raw)
	}
}

// Without the flow format on the machine a flow can be started: the file is written
// from what this CLI writes, and the format checks it when the machine has one.
func TestNew_WorksOnAMachineThatHasNoFlowFormatYet(t *testing.T) {
	dir := machine(t, false)
	withoutFlowFormat(t)
	out, _, err := run(t, "", "new", "orders", "--trigger", "http")
	if err != nil {
		t.Fatalf("drift flow new on a machine with no flow format: %v", err)
	}
	mustContain(t, out, `function "POST /orders"`)
	if _, serr := os.Stat(filepath.Join(dir, "flows", "orders.flow.json")); serr != nil {
		t.Errorf("no flow was written: %v", serr)
	}
}
