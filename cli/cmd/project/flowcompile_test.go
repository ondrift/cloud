package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// ─── the fixtures ────────────────────────────────────────────────────────────

// withFlowSchema gives the test's HOME the flow format the platform serves, from the
// committed copy: the pipeline never has a cache of its own, and a test that checks
// a flow against nothing would pass without checking anything. Call it after
// withRealSchema, which makes the HOME.
func withFlowSchema(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "flow.schema.json"))
	if err != nil {
		t.Fatalf("the committed flow schema: %v", err)
	}
	dir := filepath.Join(os.Getenv("HOME"), ".drift")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flow.schema.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	compiledFlowSchema = nil
	t.Cleanup(func() { compiledFlowSchema = nil })
}

// withFlowFormat gives the test a machine that has both formats.
func withFlowFormat(t *testing.T) {
	t.Helper()
	withRealSchema(t)
	withFlowSchema(t)
}

// flowDoc is a flow file: the trigger step and whatever else, no connections.
func flowDoc(trigger string, more ...string) string {
	nodes := append([]string{trigger}, more...)
	return `{"v":1,"nodes":[` + strings.Join(nodes, ",") + `],"edges":[]}`
}

func httpTrigger(method, suffix string) string {
	return `{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"` + method + `","suffix":"` + suffix + `","who":"anyone","fields":[]}}`
}

func formTrigger() string {
	return `{"id":"t","type":"t.form","name":"A form is sent","cfg":{"site":"/","then":"thanks","fields":[]}}`
}

func queueTrigger(queue string) string {
	return `{"id":"t","type":"t.queue","name":"A message arrives","cfg":{"queue":"` + queue + `"}}`
}

func cronTrigger(expr string) string {
	return `{"id":"t","type":"t.cron","name":"On a schedule","cfg":{"cron":"` + expr + `"}}`
}

// readsSecret is a step that reads one secret, and readsEnv one that reads a
// variable.
func readsSecret(name string) string {
	return `{"id":"s1","type":"l.log","name":"Log a secret","cfg":{"msg":[{"r":"$secrets","p":"` + name + `"}]}}`
}

func readsEnv(path string) string {
	return `{"id":"v1","type":"l.log","name":"Log a variable","cfg":{"msg":[{"r":"$env","p":"` + path + `"}]}}`
}

// signsInWith is an outside call that signs in with a secret, which names the secret
// without a reference.
func signsInWith(secret string) string {
	return `{"id":"h1","type":"x.http","name":"Call out","cfg":{"method":"GET","url":["https://example.com/"],"auth":{"kind":"bearer","secret":"` + secret + `"}}}`
}

// flowProject lays a project out: its Driftfile and the files beside it, and returns
// the Driftfile's path. body is the attributes of the one flow block beyond its memory.
func flowProject(t *testing.T, label, body string, files map[string]string) string {
	t.Helper()
	driftfile := `slice "shop" {}

atomic {
  backend "default" {
    flow "` + label + `" {
      memory = "16MiB"
` + body + `
    }
  }
}
`
	return flowProjectFile(t, driftfile, files)
}

// functionProject is flowProject for a function block: the way a flow was first declared
// is a function block that names a flow, and what a function block may not hold is tried
// with it.
func functionProject(t *testing.T, label, body string, files map[string]string) string {
	t.Helper()
	driftfile := `slice "shop" {}

atomic {
  backend "default" {
    function "` + label + `" {
      memory = "16MiB"
` + body + `
    }
  }
}
`
	return flowProjectFile(t, driftfile, files)
}

func flowProjectFile(t *testing.T, driftfile string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "Driftfile"), driftfile)
	for name, content := range files {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	return filepath.Join(root, "Driftfile")
}

// compileFlow compiles a project of one flow function and returns the refusal, "" if
// there is none.
func compileFlow(t *testing.T, label, body, flow string) string {
	t.Helper()
	withFlowFormat(t)
	path := flowProject(t, label, body, map[string]string{"flows/orders.flow.json": flow})
	if _, err := CompileDriftfile(path); err != nil {
		return err.Error()
	}
	return ""
}

const ordersFlowAttr = `      file = "flows/orders.flow.json"`

func mustContain(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, got)
		}
	}
}

// ─── a flow function compiles ────────────────────────────────────────────────

// A function names a flow file where it would name a handler, and compiles to an
// entry that names the file, with the booking it makes like any function's.
func TestCompile_AFlowFunctionNamesItsFileInPlaceOfAHandler(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "POST /orders", ordersFlowAttr, map[string]string{
		"flows/orders.flow.json": flowDoc(httpTrigger("POST", "")),
	})

	c, err := CompileDriftfile(path)
	if err != nil {
		t.Fatalf("a valid flow function was refused:\n%v", err)
	}
	specs := FunctionSpecs(c.Manifest)
	if len(specs) != 1 {
		t.Fatalf("the project declares %d functions, want 1", len(specs))
	}
	got := specs[0]
	if got.Name != "post:orders" || got.Flow != "flows/orders.flow.json" || got.Handler != "" {
		t.Errorf("the spec is %+v, want post:orders served by flows/orders.flow.json and no handler", got)
	}
	if !got.IsFlow() {
		t.Error("the spec of a flow function is not a flow")
	}
	if want := filepath.Dir(path); got.Dir != want {
		t.Errorf("the spec's Dir is %q, want the Driftfile's own folder %q, which the flow's path is relative to", got.Dir, want)
	}
	if n := len(c.Shape.Atomic.Functions); n != 1 || c.Shape.Atomic.Functions[0].MemoryBytes != 16<<20 {
		t.Errorf("the shape books %+v, want one 16MiB slot", c.Shape.Atomic.Functions)
	}
	if got := c.Addresses["post:orders"]; got != "flow POST /orders" {
		t.Errorf("the plan will name it %q, want %q", got, "flow POST /orders")
	}
	entry := FunctionEntries(c.Manifest.Slice())[0]
	if entry.Has("handler") || entry.Str("flow") != "flows/orders.flow.json" {
		t.Errorf("the document's entry is %v, want a flow and no handler", entry)
	}
}

// ─── the label rules, one trigger at a time ──────────────────────────────────

// A function is labelled with its method and route, or QUEUE and its queue, and the
// flow's trigger step says how the flow is started. They must agree, and a refusal
// names both sides.
func TestCompile_TheLabelMustAgreeWithTheStepThatStartsTheFlow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		label string
		body  string
		flow  string
		want  []string // what the refusal says; none means the function is accepted
	}{
		// a web request
		{"a web request answering POST, labelled GET", "GET /orders", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "")), []string{`flows/orders.flow.json`, "POST", "GET"}},
		{"a web request, the right method and route", "POST /orders", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "")), nil},
		{"a web request ending in an address, the route lacks it", "POST /orders", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "/:id")), []string{`"/:id"`, `"orders"`}},
		{"a web request ending in an address, the route has it", "POST /orders/:id", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "/:id")), nil},
		{"a web request with no name ahead of its address", "POST //:id", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "/:id")), []string{`"/:id"`, "nothing more"}},
		{"a parameter in the route that the flow does not declare", "POST /groups/:id", ordersFlowAttr,
			flowDoc(httpTrigger("POST", "")), []string{`"groups/:id"`, "lowercase letters"}},
		{"a web request whose verb is in lower case", "POST /orders", ordersFlowAttr,
			flowDoc(httpTrigger("post", "")), []string{"nodes[0].cfg.method", `"post"`}}, // the format's own refusal of the verb's case
		// a form
		{"a form, labelled GET", "GET /contact", ordersFlowAttr,
			flowDoc(formTrigger()), []string{"a form", "POST", "GET"}},
		{"a form, labelled POST", "POST /contact", ordersFlowAttr,
			flowDoc(formTrigger()), nil},
		// a queue
		{"a queue, labelled for another queue", "QUEUE other", ordersFlowAttr,
			flowDoc(queueTrigger("jobs")), []string{`"jobs"`, `"other"`}},
		{"a queue, labelled as a web route", "POST /jobs", ordersFlowAttr,
			flowDoc(queueTrigger("jobs")), []string{`"jobs"`, "POST /jobs", `"QUEUE jobs"`}},
		{"a queue, labelled for it", "QUEUE jobs", ordersFlowAttr,
			flowDoc(queueTrigger("jobs")), nil},
		// a schedule
		{"a schedule, labelled GET", "GET /nightly", `      cron = "30 3 * * *"` + "\n" + ordersFlowAttr,
			flowDoc(cronTrigger("30 3 * * *")), []string{"a schedule", "POST", "GET"}},
		{"a schedule whose function declares another", "POST /nightly", `      cron = "0 4 * * *"` + "\n" + ordersFlowAttr,
			flowDoc(cronTrigger("30 3 * * *")), []string{`"0 4 * * *"`, `"30 3 * * *"`}},
		{"a schedule whose function declares none", "POST /nightly", ordersFlowAttr,
			flowDoc(cronTrigger("30 3 * * *")), []string{`"30 3 * * *"`, "cron ="}},
		{"a schedule, the same line spaced another way", "POST /nightly", `      cron = "30  3 * * *"` + "\n" + ordersFlowAttr,
			flowDoc(cronTrigger("30 3 * * *")), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compileFlow(t, tc.label, tc.body, tc.flow)
			if len(tc.want) == 0 {
				if got != "" {
					t.Fatalf("a function that agrees with its flow was refused:\n%s", got)
				}
				return
			}
			if got == "" {
				t.Fatal("a function that disagrees with its flow was accepted")
			}
			mustContain(t, got, tc.want...)
			if !strings.Contains(got, `flow "`+tc.label+`"`) {
				t.Errorf("the refusal does not name the flow %q:\n%s", tc.label, got)
			}
		})
	}
}

// A schedule calls a function with nothing for it to read, so a cron beside a web
// request, a form or a queue message is refused, and the refusal says where a
// schedule belongs.
func TestCompile_ACronBesideAFlowAScheduleDoesNotStartIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, label, trigger string
	}{
		{"a web request", "POST /orders", httpTrigger("POST", "")},
		{"a form", "POST /orders", formTrigger()},
		{"a queue", "QUEUE jobs", queueTrigger("jobs")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compileFlow(t, tc.label, `      cron = "0 3 * * *"`+"\n"+ordersFlowAttr, flowDoc(tc.trigger))
			if got == "" {
				t.Fatal("a cron beside a flow that a schedule does not start was accepted")
			}
			mustContain(t, got, `"0 3 * * *"`, "separate schedule flow", "flows/orders.flow.json")
		})
	}
}

// ─── what the flow reads must be declared ────────────────────────────────────

// A Driftfile diff has to show which functions gained a credential, so a flow that
// reads a secret or a variable the function does not declare is refused, naming it.
func TestCompile_AFlowMayReadOnlyWhatItsFunctionDeclares(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		flow string
		want []string // empty means accepted
	}{
		{"a secret the function does not declare", ordersFlowAttr,
			flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY")),
			[]string{`"STRIPE_KEY"`, "secrets"}},
		{"a secret declared", ordersFlowAttr + "\n" + `      secrets = ["STRIPE_KEY"]`,
			flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY")), nil},
		{"a secret declared beside another", ordersFlowAttr + "\n" + `      secrets = ["OTHER"]`,
			flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY")),
			[]string{`"STRIPE_KEY"`}},
		{"a secret an outside call signs in with", ordersFlowAttr,
			flowDoc(httpTrigger("POST", ""), signsInWith("API_TOKEN")),
			[]string{`"API_TOKEN"`, "secrets"}},
		{"that secret declared", ordersFlowAttr + "\n" + `      secrets = ["API_TOKEN"]`,
			flowDoc(httpTrigger("POST", ""), signsInWith("API_TOKEN")), nil},
		{"a variable the function does not declare", ordersFlowAttr,
			flowDoc(httpTrigger("POST", ""), readsEnv("REGION")),
			[]string{`"REGION"`, "env"}},
		{"a variable declared", ordersFlowAttr + "\n" + `      env = { REGION = "eu" }`,
			flowDoc(httpTrigger("POST", ""), readsEnv("REGION")), nil},
		{"a variable read by a path into it", ordersFlowAttr,
			flowDoc(httpTrigger("POST", ""), readsEnv("REGION.name")),
			[]string{`"REGION"`}},
		{"several names at once", ordersFlowAttr,
			flowDoc(httpTrigger("POST", ""), readsSecret("A_KEY"), readsSecret("B_KEY"), readsEnv("X")),
			[]string{`"A_KEY", "B_KEY"`, `"X"`}},
		{"a reference inside an example is not a read", ordersFlowAttr,
			flowDoc(`{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","suffix":"","who":"anyone","fields":[{"k":"a","t":"text","req":false,"sample":{"r":"$secrets","p":"NOT_A_READ"}}]}}`),
			nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compileFlow(t, "POST /orders", tc.body, tc.flow)
			if len(tc.want) == 0 {
				if got != "" {
					t.Fatalf("a flow that reads only what its function declares was refused:\n%s", got)
				}
				return
			}
			if got == "" {
				t.Fatal("a flow that reads what its function does not declare was accepted")
			}
			mustContain(t, got, append(tc.want, `flow "POST /orders"`, "flows/orders.flow.json")...)
		})
	}
}

// ─── what a flow may not say ─────────────────────────────────────────────────

// Only a Go function can be concurrent, and a flow is a Node function, so a flow has no use for
// the word, whichever way it says it.
func TestCompile_AFlowTakesNoConcurrent(t *testing.T) {
	for _, v := range []string{"true", "false"} {
		got := compileFlow(t, "POST /orders", ordersFlowAttr+"\n      concurrent = "+v, flowDoc(httpTrigger("POST", "")))
		if got == "" {
			t.Fatalf("a flow that says concurrent = %s was accepted", v)
		}
		mustContain(t, got, `flow "POST /orders"`, "a flow takes no concurrent", "Node function", "Go")
	}
}

// What a function that is code is told about how to be built and answered is the
// platform's to derive for a flow, so a flow takes none of it.
func TestCompile_AFlowTakesNothingThatBuildsOrGuardsCode(t *testing.T) {
	for name, line := range map[string]string{
		"a dir":      `      dir = "somewhere"`,
		"a stream":   `      stream = "sse"`,
		"a response": `      response = "json"`,
		"an auth":    "      auth {\n        api_key = env(\"KEY\")\n      }",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KEY", "k")
			got := compileFlow(t, "POST /orders", ordersFlowAttr+"\n"+line, flowDoc(httpTrigger("POST", "")))
			if got == "" {
				t.Fatalf("a flow was accepted with %s", name)
			}
			mustContain(t, got, `flow "POST /orders"`, "a flow takes no")
		})
	}
}

// A flow is served by its file and by nothing else: a handler beside it is refused, and a
// flow with no file is refused with the line to write.
func TestCompile_AFlowIsServedByItsFileAndNotAHandler(t *testing.T) {
	both := compileFlow(t, "POST /orders", ordersFlowAttr+"\n      handler = \"PostOrders\"", flowDoc(httpTrigger("POST", "")))
	if both == "" {
		t.Fatal("a flow with a handler was accepted")
	}
	mustContain(t, both, `flow "POST /orders"`, "a flow takes no handler")

	none := compileFlow(t, "POST /orders", "", flowDoc(httpTrigger("POST", "")))
	if none == "" {
		t.Fatal("a flow with no file was accepted")
	}
	mustContain(t, none, `flow "POST /orders"`, "names the file its steps are in", `file = "flows/orders.flow.json"`)
}

// ─── the path of the file ────────────────────────────────────────────────────

// The path is read from the laptop, so it is the CLI that keeps it inside the flows
// folder: a Driftfile cannot make it read, and send, any other file.
func TestCompile_AFlowFileIsAFileOfTheFlowsFolderAndNothingElse(t *testing.T) {
	for _, path := range []string{
		"../orders.flow.json",
		"flows/../orders.flow.json",
		"/etc/passwd",
		"orders.flow.json",
		"flows/sub/orders.flow.json",
		"flows/orders.json",
		"flows/.orders.flow.json",
		"./flows/orders.flow.json",
		`flows\orders.flow.json`,
	} {
		t.Run(path, func(t *testing.T) {
			withFlowFormat(t)
			dir := t.TempDir()
			// A file that would parse as a flow sits where the path points, so that a
			// CLI that read it would have accepted the project.
			mustWrite(t, filepath.Join(dir, "orders.flow.json"), flowDoc(httpTrigger("POST", "")))
			mustWrite(t, filepath.Join(dir, "sibling", "Driftfile"), `slice "shop" {}
atomic {
  backend "default" {
    flow "POST /orders" {
      memory = "16MiB"
      file = "`+strings.ReplaceAll(path, `\`, `\\`)+`"
    }
  }
}
`)
			mustWrite(t, filepath.Join(dir, "sibling", "orders.flow.json"), flowDoc(httpTrigger("POST", "")))
			_, err := CompileDriftfile(filepath.Join(dir, "sibling", "Driftfile"))
			if err == nil {
				t.Fatalf("the flow path %q was accepted", path)
			}
			mustContain(t, err.Error(), `flow "POST /orders"`, "flow", "flows/")
		})
	}
}

// The file has to be a regular file of the project: a link is how a repository
// would make the CLI read and send a file from elsewhere on this machine.
func TestCompile_AFlowFileThatIsNotARegularFileIsRefused(t *testing.T) {
	withFlowFormat(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	mustWrite(t, outside, flowDoc(httpTrigger("POST", "")))
	path := flowProject(t, "POST /orders", ordersFlowAttr, nil)
	flows := filepath.Join(filepath.Dir(path), "flows")
	if err := os.MkdirAll(flows, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(flows, "orders.flow.json")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a link was read as a flow file")
	}
	mustContain(t, err.Error(), "flows/orders.flow.json", "not a regular file")

	if err := os.Remove(filepath.Join(flows, "orders.flow.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(flows, "orders.flow.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = CompileDriftfile(path)
	if err == nil {
		t.Fatal("a folder was read as a flow file")
	}
	mustContain(t, err.Error(), "not a regular file")
}

func TestCompile_AFlowFileThatIsNotThereIsRefusedAtTheAttribute(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "POST /orders", ordersFlowAttr, nil)
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a flow file that does not exist was accepted")
	}
	mustContain(t, err.Error(), "flows/orders.flow.json does not exist", "Driftfile:7:")
}

// A flow is at most 256 KiB, and a file past it is refused without being read in.
func TestCompile_AFlowFilePastTheSizeAFlowMayBeIsRefused(t *testing.T) {
	big := `{"v":1,"nodes":[],"edges":[],"test":{"x":"` + strings.Repeat("a", 300<<10) + `"}}`
	got := compileFlow(t, "POST /orders", ordersFlowAttr, big)
	if got == "" {
		t.Fatal("a flow of 300 KiB was accepted")
	}
	mustContain(t, got, "flows/orders.flow.json", "256 KiB")
}

// ─── the shape of the file ───────────────────────────────────────────────────

// The file is held to the format the platform serves, and a refusal names the
// place in the file and the step it is in.
func TestCompile_AFlowFileThatIsNotShapedAsAFlowIsRefusedWithItsPlace(t *testing.T) {
	for _, tc := range []struct {
		name string
		flow string
		want []string
	}{
		{"a setting a step does not have",
			flowDoc(`{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","sufix":"","who":"anyone","fields":[]}}`),
			[]string{"nodes[0].cfg", `(step t, "A web request arrives")`, "sufix"}},
		{"a step of a kind that does not exist",
			flowDoc(httpTrigger("POST", ""), `{"id":"x","type":"t.nope","name":"Odd","cfg":{}}`),
			[]string{"nodes[1].type", `(step x, "Odd")`, "t.nope"}},
		{"a value of the wrong kind",
			flowDoc(httpTrigger("POST", ""), `{"id":"f","type":"b.find","name":"Find","cfg":{"coll":"x y","filters":[]}}`),
			[]string{"nodes[1].cfg.coll", `(step f, "Find")`}},
		{"no format number", `{"nodes":[],"edges":[]}`, []string{"the file", `'v'`}},
		{"not JSON", `{"v":1,`, []string{"not valid JSON"}},
		{"nothing at all", ``, []string{"the file is empty"}},
		{"a list", `[]`, []string{"one JSON object"}},
		{"a format newer than the platform runs", `{"v":99,"nodes":[],"edges":[]}`, []string{"format 99", "up to 1"}},
		{"a whole file of problems, all of them said",
			flowDoc(`{"id":"t","type":"t.http","name":"A","cfg":{"method":"POST","sufix":"","who":"anyone","fields":[]}}`,
				`{"id":"w","type":"x.wait","name":"Wait","cfg":{"nn":1}}`),
			[]string{"nodes[0].cfg", "nodes[1].cfg"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compileFlow(t, "POST /orders", ordersFlowAttr, tc.flow)
			if got == "" {
				t.Fatal("a flow that is not shaped as one was accepted")
			}
			mustContain(t, got, append(tc.want, "flows/orders.flow.json", `flow "POST /orders"`)...)
		})
	}
}

// ─── one file, two functions ─────────────────────────────────────────────────

const twoOnOneFlow = `slice "shop" {}

atomic {
  backend "default" {
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
    flow "POST /orders-v2" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
  }
}
`

// A flow file may serve two routes: each block is held to the flow on its own.
func TestCompile_OneFlowFileMayServeTwoFunctionsThatBothAgreeWithIt(t *testing.T) {
	withFlowFormat(t)
	path := flowProjectFile(t, twoOnOneFlow, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	c, err := CompileDriftfile(path)
	if err != nil {
		t.Fatalf("one flow serving two routes was refused:\n%v", err)
	}
	specs := FunctionSpecs(c.Manifest)
	if len(specs) != 2 || specs[0].Flow != specs[1].Flow {
		t.Errorf("the specs are %+v, want two functions of one file", specs)
	}
}

func TestCompile_OneFlowFileServingTwoFunctionsRefusesTheOneThatDisagrees(t *testing.T) {
	withFlowFormat(t)
	disagree := strings.Replace(twoOnOneFlow, `"POST /orders-v2"`, `"GET /orders-v2"`, 1)
	path := flowProjectFile(t, disagree, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a function that disagrees with the flow it shares was accepted")
	}
	mustContain(t, err.Error(), `flow "GET /orders-v2"`, "POST", "GET")
	if strings.Contains(err.Error(), `flow "POST /orders":`) {
		t.Errorf("the flow that agrees is named in the refusal:\n%s", err)
	}
}

// ─── the backend it sits in ──────────────────────────────────────────────────

// A backend of flows alone holds no source, so it asks for no folder.
func TestCompile_ABackendOfFlowsAloneNeedsNoFolder(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "POST /orders", ordersFlowAttr, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "atomic")); err == nil {
		t.Fatal("the fixture has an atomic folder")
	}
	if _, err := CompileDriftfile(path); err != nil {
		t.Errorf("a backend of flows was refused for want of a folder:\n%v", err)
	}
}

// A flow in a backend that names a folder of its own takes no part in it: the
// folder is the code's, and the schema refuses `dir` beside a flow.
func TestCompile_AFlowInABackendWithAFolderDoesNotInheritTheFolder(t *testing.T) {
	withFlowFormat(t)
	path := flowProjectFile(t, `slice "shop" {}

atomic {
  backend "svc" {
    dir = "svc"
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
  }
}
`, map[string]string{
		"flows/orders.flow.json": flowDoc(httpTrigger("POST", "")),
		"svc/placeholder.txt":    "x",
	})
	if _, err := CompileDriftfile(path); err != nil {
		t.Errorf("a flow in a backend that has a folder was refused:\n%v", err)
	}
}

// `drift atomic run <dir>` runs the code of a folder. A flow has no folder: its spec
// carries the Driftfile's own, so a run of the project's root must leave the flow out
// and not try to run a JSON file as a program.
func TestFunctionSpecsInDir_ALoneFlowIsNotSomethingToRun(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "POST /orders", ordersFlowAttr, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	root := filepath.Dir(path)

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	got, err := FunctionSpecsInDir(root)
	if err == nil {
		t.Fatalf("a run of the project's folder picked up %+v, which is a flow and has no code to run", got)
	}
	mustContain(t, err.Error(), "declares no functions or workers in")
}

// A queue function's tuning is the entry's, flow or not.
func TestCompile_AQueueFlowMayTuneItsQueue(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "QUEUE jobs", ordersFlowAttr+"\n      poll = \"250ms\"\n      max_retries = 5",
		map[string]string{"flows/orders.flow.json": flowDoc(queueTrigger("jobs"))})
	c, err := CompileDriftfile(path)
	if err != nil {
		t.Fatalf("a queue flow with its tuning was refused:\n%v", err)
	}
	spec := FunctionSpecs(c.Manifest)[0]
	if spec.PollMS != 250 || spec.MaxRetry != 5 {
		t.Errorf("the spec holds poll %d and tries %d, want 250 and 5", spec.PollMS, spec.MaxRetry)
	}
}

// A schedule a flow declares counts as a scheduled job, like any function's.
func TestCompile_AScheduleFlowCountsAsAScheduledJob(t *testing.T) {
	withFlowFormat(t)
	path := flowProject(t, "POST /nightly", ordersFlowAttr+"\n      cron = \"30 3 * * *\"",
		map[string]string{"flows/orders.flow.json": flowDoc(cronTrigger("30 3 * * *"))})
	c, err := CompileDriftfile(path)
	if err != nil {
		t.Fatalf("a schedule flow was refused:\n%v", err)
	}
	if got := c.PricedShape.Atomic.MaxNumberOfScheduledJobs; got != 1 {
		t.Errorf("the shape allows %d scheduled jobs, want 1", got)
	}
	if got := declaredSchedules(c.Manifest)["post:nightly"]; got != "30 3 * * *" {
		t.Errorf("the declared schedule is %q, want the flow's own", got)
	}
}

// ─── the machine has no copy of the format ───────────────────────────────────

// A machine that has never reached a platform that serves flows cannot check one,
// and says so with its own code, as it does for the Driftfile's format.
func TestCompile_AMachineWithNoFlowFormatCannotCheckAFlow(t *testing.T) {
	withRealSchema(t) // the Driftfile's format, and not the flow's
	compiledFlowSchema = nil
	path := flowProject(t, "POST /orders", ordersFlowAttr, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})

	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a flow was checked against no format")
	}
	if common.CodeOf(err) != "DRIFT-1024" {
		t.Errorf("CodeOf reads %q, want DRIFT-1024:\n%v", common.CodeOf(err), err)
	}
	requireOneCodeLine(t, "the refusal", err.Error(), "DRIFT-1024")
	mustContain(t, err.Error(), "no copy of the flow format")
}

// The control: a project that declares no flow needs no flow format, so a machine
// that predates flows keeps compiling what it always did.
func TestCompile_AProjectWithNoFlowNeedsNoFlowFormat(t *testing.T) {
	withRealSchema(t)
	compiledFlowSchema = nil
	root := demoProject(t, demoDriftfile)
	if _, err := CompileDriftfile(filepath.Join(root, "Driftfile")); err != nil {
		t.Errorf("a project of code was refused for want of the flow format:\n%v", err)
	}
}
