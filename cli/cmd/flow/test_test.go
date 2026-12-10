package flow

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// ordersFile reads a secret and a variable, so the function that names it declares
// both, and the test run is given the declaration.
const ordersFile = `{"v":1,"nodes":[
 {"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","suffix":"","who":"anyone","fields":[]}},
 {"id":"s","type":"l.log","name":"Log a secret","cfg":{"msg":[{"r":"$secrets","p":"STRIPE_KEY"},{"r":"$env","p":"REGION"}]}}],"edges":[]}`

const testProject = `slice "shop" {}

atomic {
  backend "default" {
    dir = "atomic"
    function "POST /orders" {
      flow    = "flows/orders.flow.json"
      memory  = "16MiB"
      secrets = ["STRIPE_KEY"]
      env     = { REGION = "eu" }
    }
    function "GET /lookup" {
      flow   = "flows/lookup.flow.json"
      memory = "16MiB"
    }
    function "POST /contact" {
      flow   = "flows/contact.flow.json"
      memory = "16MiB"
    }
    function "QUEUE jobs" {
      flow   = "flows/jobs.flow.json"
      memory = "16MiB"
    }
    function "POST /nightly" {
      flow   = "flows/nightly.flow.json"
      memory = "16MiB"
      cron   = "30 3 * * *"
    }
    function "GET /hello" {
      handler = "GetHello"
      memory  = "32MiB"
    }
  }
}

backbone {
  queue "jobs" {}
}
`

// aProject lays the project of flows out in the working folder, and the platform
// the test runs against. The flows are the project's own, so a run is of the file.
func aProject(t *testing.T) (string, *platform) {
	t.Helper()
	dir := machine(t, true)
	p := serve(t, &platform{})
	write(t, filepath.Join(dir, "Driftfile"), testProject)
	write(t, filepath.Join(dir, "atomic", "hello.js"), "function GetHello(req) { return [200, 'OK', {}]; }\nmodule.exports = { GetHello };\n")
	write(t, filepath.Join(dir, "flows", "orders.flow.json"), ordersFile)
	write(t, filepath.Join(dir, "flows", "lookup.flow.json"), httpFlow("GET", ""))
	write(t, filepath.Join(dir, "flows", "contact.flow.json"), formFlow)
	write(t, filepath.Join(dir, "flows", "jobs.flow.json"), queueFlow)
	write(t, filepath.Join(dir, "flows", "nightly.flow.json"), cronFlow)
	return dir, p
}

// jsonOf decodes what was sent, to compare it as data and not as text.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// ─── the run ─────────────────────────────────────────────────────────────────

// A flow the Driftfile declares runs as the file says, as the function declares it:
// its name and method, its secrets by name and its variables, and the input as the
// step that starts it hands it on.
func TestTest_RunsTheFileOfTheFunctionTheDriftfileDeclares(t *testing.T) {
	dir, p := aProject(t)
	write(t, filepath.Join(dir, "order.json"), `{"email":"a@b.nl","items":["x"]}`)

	out, _, err := run(t, "", "test", "orders", "--input", "order.json")
	if err != nil {
		t.Fatalf("drift flow test: %v\n%s", err, out)
	}

	body := p.lastBody(t, "POST /ops/atomic/flow/test")
	if body["name"] != "orders" || body["method"] != "post" || body["mode"] != "dry" {
		t.Errorf("the run is of %v / %v in mode %v, want orders, post and dry", body["name"], body["method"], body["mode"])
	}
	if got := jsonOf(t, body["secrets"]); got != `["STRIPE_KEY"]` {
		t.Errorf("secrets = %s, want the declared ones, by name", got)
	}
	if got := jsonOf(t, body["env"]); got != `{"REGION":"eu"}` {
		t.Errorf("env = %s, want the declared variables", got)
	}
	flow := jsonOf(t, body["flow"])
	if !strings.Contains(flow, `"STRIPE_KEY"`) || !strings.Contains(flow, `"A web request arrives"`) {
		t.Errorf("the run is not of the file of the project: %s", flow)
	}
	want := `{"body":{"email":"a@b.nl","items":["x"]},"headers":{},"method":"POST","params":{},"path":"/api/orders","query":{}}`
	if got := jsonOf(t, body["input"]); got != want {
		t.Errorf("input = %s\nwant    %s", got, want)
	}

	mustContain(t, out,
		"Dry run of POST /orders, from flows/orders.flow.json: it reads the slice's data and writes nothing.",
		"A web request arrives", "Find earlier orders", "3 documents",
		"Reply: 201 (application/json)", `"accepted": true`,
		"Log:", "order from a@b.nl",
		"2 writes held back: a dry run writes nothing")
}

// What the caller sends is shaped into what each kind of step hands on.
func TestTest_TheInputIsShapedByTheStepThatStartsTheFlow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		input string
		want  string
	}{
		{"a GET reads its query", []string{"GET /lookup"}, `{"id":"7"}`,
			`{"body":null,"headers":{},"method":"GET","params":{},"path":"/api/lookup","query":{"id":"7"}}`},
		{"a web request with nothing sent", []string{"orders"}, ``,
			`{"body":{},"headers":{},"method":"POST","params":{},"path":"/api/orders","query":{}}`},
		{"a form", []string{"contact"}, `{"name":"Noor"}`,
			`{"form":{"name":"Noor"},"method":"POST","page":"/","path":"/api/contact"}`},
		{"a queue message", []string{"QUEUE jobs"}, `{"job":1}`,
			`{"body":{"job":1},"id":"test","tries":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p := aProject(t)
			args := append([]string{"test"}, tc.args...)
			if tc.input != "" {
				write(t, filepath.Join(dir, "in.json"), tc.input)
				args = append(args, "--input", "in.json")
			}
			if _, _, err := run(t, "", args...); err != nil {
				t.Fatal(err)
			}
			if got := jsonOf(t, p.lastBody(t, "POST /ops/atomic/flow/test")["input"]); got != tc.want {
				t.Errorf("input = %s\nwant    %s", got, tc.want)
			}
		})
	}
}

// A schedule is handed when it ran and what it is set to, and nothing else, so an
// input for one is refused rather than ignored.
func TestTest_AScheduleIsHandedItsTickAndNoInput(t *testing.T) {
	dir, p := aProject(t)
	if _, _, err := run(t, "", "test", "nightly"); err != nil {
		t.Fatal(err)
	}
	in, _ := p.lastBody(t, "POST /ops/atomic/flow/test")["input"].(map[string]any)
	if in["cron"] != "30 3 * * *" || in["scheduled"] == nil || len(in) != 2 {
		t.Errorf("a schedule was handed %v, want when it ran and its cron", in)
	}

	write(t, filepath.Join(dir, "in.json"), `{}`)
	calls := p.called("POST /ops/atomic/flow/test")
	_, _, err := run(t, "", "test", "nightly", "--input", "in.json")
	if err == nil || !strings.Contains(err.Error(), "hands its flow nothing") {
		t.Fatalf("an input for a schedule was taken: %v", err)
	}
	if p.called("POST /ops/atomic/flow/test") != calls {
		t.Error("a run was sent with an input a schedule cannot take")
	}
}

// The input is read from standard input for "-", and has to be JSON.
func TestTest_TheInputMayComeFromStandardInput(t *testing.T) {
	_, p := aProject(t)
	if _, _, err := run(t, `{"email":"piped@b.nl"}`, "test", "orders", "--input", "-"); err != nil {
		t.Fatal(err)
	}
	in, _ := p.lastBody(t, "POST /ops/atomic/flow/test")["input"].(map[string]any)
	if got := jsonOf(t, in["body"]); got != `{"email":"piped@b.nl"}` {
		t.Errorf("the body is %s, want what was piped in", got)
	}

	calls := p.called("POST /ops/atomic/flow/test")
	_, _, err := run(t, `not json`, "test", "orders", "--input", "-")
	if err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("an input that is not JSON was sent: %v", err)
	}
	if p.called("POST /ops/atomic/flow/test") != calls {
		t.Error("a run was sent with an input that is not JSON")
	}
}

// ─── a live run ──────────────────────────────────────────────────────────────

// A live run writes, so it asks first, and a silence is a no.
func TestTest_ALiveRunAsksFirstAndASilenceIsNo(t *testing.T) {
	_, p := aProject(t)

	_, errOut, err := run(t, "", "test", "orders", "--live")
	if err == nil || !strings.Contains(err.Error(), "was not agreed to") {
		t.Fatalf("a live run was not refused when nobody agreed: %v", err)
	}
	mustContain(t, errOut, "writes to the slice", "Nothing undoes it", "[y/N]")
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a live run was sent without being agreed to")
	}

	_, _, err = run(t, "no\n", "test", "orders", "--live")
	if err == nil {
		t.Fatal("a live run was started on a no")
	}
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a live run was sent after the answer no")
	}

	out, _, err := run(t, "y\n", "test", "orders", "--live")
	if err != nil {
		t.Fatalf("a live run that was agreed to failed: %v", err)
	}
	mustContain(t, out, "Live run of POST /orders", "it writes to the slice", "2 writes made")
	if got := p.lastBody(t, "POST /ops/atomic/flow/test")["mode"]; got != "live" {
		t.Errorf("mode = %v, want live", got)
	}
}

// --yes agrees without being asked, and asks nothing.
func TestTest_YesAgreesToALiveRunWithoutAsking(t *testing.T) {
	_, p := aProject(t)
	_, errOut, err := run(t, "", "test", "orders", "--live", "--yes")
	if err != nil {
		t.Fatalf("drift flow test --live --yes: %v", err)
	}
	if strings.Contains(errOut, "[y/N]") {
		t.Errorf("--yes was asked about:\n%s", errOut)
	}
	if got := p.lastBody(t, "POST /ops/atomic/flow/test")["mode"]; got != "live" {
		t.Errorf("mode = %v, want live", got)
	}
}

// Standard input cannot carry the input and the answer, so a live run that reads
// its input from it must be agreed to on the command line.
func TestTest_ALiveRunReadingItsInputFromStandardInputNeedsYes(t *testing.T) {
	_, p := aProject(t)
	_, _, err := run(t, `{}`, "test", "orders", "--live", "--input", "-")
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("a live run that could not be asked was started: %v", err)
	}
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a run was sent")
	}
}

// ─── which function ──────────────────────────────────────────────────────────

func TestTest_TheFunctionMayBeNamedAsTheDriftfileLabelsItOrAsAPlanPrintsIt(t *testing.T) {
	for _, arg := range []string{"orders", "POST /orders", "post:orders", "/orders", "POST orders"} {
		t.Run(arg, func(t *testing.T) {
			_, p := aProject(t)
			if _, _, err := run(t, "", "test", arg); err != nil {
				t.Fatalf("drift flow test %q: %v", arg, err)
			}
			if got := p.lastBody(t, "POST /ops/atomic/flow/test")["name"]; got != "orders" {
				t.Errorf("%q ran %v", arg, got)
			}
		})
	}
}

func TestTest_AFunctionThatIsNotAFlowOrIsNotThereIsSaid(t *testing.T) {
	_, p := aProject(t)

	_, _, err := run(t, "", "test", "hello")
	if err == nil || !strings.Contains(err.Error(), "hello is a function of code") {
		t.Errorf("a function of code was run as a flow: %v", err)
	}
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a run was sent")
	}

	// Not in the project and not on the slice either.
	p.functions = `[{"function_name":"orders","method":"post","digest":"d","kind":"flow","flow":{"steps":2}}]`
	_, _, err = run(t, "", "test", "nothing")
	if err == nil || !strings.Contains(err.Error(), `no flow named "nothing"`) {
		t.Errorf("a function that is nowhere was run: %v", err)
	}
}

// A name that fits two functions is not guessed at.
func TestTest_ANameThatFitsTwoFunctionsAsksWhichWithMethod(t *testing.T) {
	dir, p := aProject(t)
	write(t, filepath.Join(dir, "Driftfile"), strings.Replace(testProject, `    function "GET /hello" {`,
		"    function \"GET /orders\" {\n      flow   = \"flows/lookup.flow.json\"\n      memory = \"16MiB\"\n    }\n    function \"GET /hello\" {", 1))

	_, _, err := run(t, "", "test", "orders")
	if err == nil || !strings.Contains(err.Error(), "more than one flow (get:orders, post:orders)") || !strings.Contains(err.Error(), "--method") {
		t.Fatalf("a name that fits two functions was run: %v", err)
	}
	if _, _, err := run(t, "", "test", "orders", "--method", "get"); err != nil {
		t.Fatalf("--method did not settle it: %v", err)
	}
	if got := p.lastBody(t, "POST /ops/atomic/flow/test")["method"]; got != "get" {
		t.Errorf("method = %v, want get", got)
	}
	if _, _, err := run(t, "", "test", "POST /orders", "--method", "get"); err == nil {
		t.Error("a label and a --method that disagree were accepted")
	}
}

// ─── not in a project ────────────────────────────────────────────────────────

// Without a Driftfile that declares the function, the flow the slice runs is the one
// that is tried, and the declaration is the function's own, which the platform holds.
func TestTest_WithNoProjectTheDeployedFlowIsTried(t *testing.T) {
	machine(t, true)
	p := serve(t, &platform{
		functions: `[{"function_name":"orders","method":"post","digest":"d","kind":"flow","flow":{"steps":2}}]`,
		live:      `{"flow":` + ordersFile + `,"rev":"sha256:ab","version":3,"position":0,"deployed_at":"2026-12-01T10:00:00Z","runtime":{"format":1}}`,
	})

	out, _, err := run(t, "", "test", "orders")
	if err != nil {
		t.Fatalf("drift flow test with no project: %v\n%s", err, out)
	}
	mustContain(t, out, "Dry run of POST /orders, from the deployed flow (version 3)")
	body := p.lastBody(t, "POST /ops/atomic/flow/test")
	for _, key := range []string{"secrets", "env"} {
		if _, there := body[key]; there {
			t.Errorf("the run carries %q, which is the live function's to say", key)
		}
	}
	if body["name"] != "orders" || body["method"] != "post" {
		t.Errorf("the run is of %v / %v", body["name"], body["method"])
	}
}

// A project that declares other functions leaves this one to the slice.
func TestTest_AFunctionTheProjectDoesNotDeclareIsTriedAsDeployed(t *testing.T) {
	_, p := aProject(t)
	p.functions = `[{"function_name":"extra","method":"post","digest":"d","kind":"flow","flow":{"steps":2}}]`
	p.live = `{"flow":` + httpFlow("POST", "") + `,"rev":"sha256:cd","version":1,"position":0,"runtime":{"format":1}}`

	out, _, err := run(t, "", "test", "extra")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustContain(t, out, "from the deployed flow (version 1)")
}

// ─── what the platform says ──────────────────────────────────────────────────

func TestTest_WhatThePlatformRefusesIsSaidInItsWords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		retry  string
		want   []string
		code   string
	}{
		{"a slice from before flows", http.StatusNotImplemented,
			`{"error":"flow_runtime_unsupported","message":"x"}`, "",
			[]string{"this slice runs an older platform version", "flows need the next one", "Nothing was changed"}, "DRIFT-1026"},
		{"a slice that is past its test runs", http.StatusTooManyRequests,
			`{"error":"flow_test_rate_limited","message":"a slice may start 20 test runs a minute; try again in a moment"}`, "17",
			[]string{"a slice may start 20 test runs a minute", "try again in 17 seconds"}, "DRIFT-1014"},
		{"a token that may not write", http.StatusForbidden,
			`{"error":"forbidden","message":"this token does not carry the slice:write scope, which a live test run needs"}`, "",
			[]string{"this token does not carry the slice:write scope"}, "DRIFT-1002"},
		{"a flow the platform finds wrong", http.StatusUnprocessableEntity,
			`{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[{"node":"s","level":"error","code":"secret_undeclared","message":"This step reads the secret \"X\", which the function does not declare."}]}`, "",
			[]string{`step s: This step reads the secret "X", which the function does not declare. (secret_undeclared)`}, "DRIFT-1025"},
		{"a slice that cannot be reached", http.StatusBadGateway,
			`{"error":"slice_unreachable","message":"the slice could not be reached; try again in a moment"}`, "",
			[]string{"the slice could not be reached; try again in a moment"}, "DRIFT-1012"},
		{"a runtime that fails", http.StatusBadGateway,
			`{"error":"flow_test_failed","message":"the runtime stopped"}`, "",
			[]string{"the runtime stopped"}, "DRIFT-1005"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, p := aProject(t)
			p.testStatus, p.testBody, p.retryAfter = tc.status, tc.body, tc.retry
			_, _, err := run(t, "", "test", "orders")
			if err == nil {
				t.Fatal("a refused run succeeded")
			}
			mustContain(t, err.Error(), tc.want...)
			oneCodeLine(t, err, tc.code)
		})
	}
}

// A flow that fails when it runs is shown to the last step it reached, and the
// command fails, so a script can tell.
func TestTest_AFlowThatFailsIsShownAndFailsTheCommand(t *testing.T) {
	_, p := aProject(t)
	p.testBody = `{"ok":false,"dry":true,"ms":9,"writes":0,
 "reply":{"status":500,"headers":{"Content-Type":"application/json"},"body":{"error":"Step \"Call the mail service\": the call timed out"},"message":"","implicit":false},
 "error":{"node":"n3","message":"Step \"Call the mail service\": the call timed out"},
 "trace":[{"id":"n1","iter":0,"name":"A web request arrives","status":"ok","ms":1,"port":"out","note":"","warns":[]},
          {"id":"n3","iter":0,"name":"Call the mail service","status":"error","ms":8,"port":"","note":"timed out","warns":[]}],
 "logs":[],"outputs":{}}`

	out, _, err := run(t, "", "test", "orders")
	if err == nil || !strings.Contains(err.Error(), `the run failed: Step "Call the mail service": the call timed out`) {
		t.Fatalf("a failed run did not fail the command: %v", err)
	}
	mustContain(t, out, "Call the mail service", "error", "Reply: 500", "Stopped: Step \"Call the mail service\"")
}

// A step that took its other exit is told, and a loop's rounds are told apart.
func TestTest_TheTraceSaysWhichExitAStepTookAndWhichRound(t *testing.T) {
	_, p := aProject(t)
	p.testBody = `{"ok":true,"dry":true,"ms":3,"writes":0,
 "reply":{"status":200,"headers":{},"body":null,"message":"","implicit":true},"error":null,
 "trace":[{"id":"g","iter":0,"name":"Get an order","status":"ok","ms":1,"port":"missing","note":"","warns":[]},
          {"id":"l","iter":1,"name":"Log it","status":"ok","ms":1,"port":"out","note":"","warns":["a note about it"]}],
 "logs":[],"outputs":{}}`

	out, _, err := run(t, "", "test", "orders")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, out, "took the missing exit", "Log it (round 2)", "(a note about it)", "Reply: 200", "(no body)")
}

// A reply that is a failure says its message, one that is text is shown as text, and
// a single write is counted in the singular.
func TestTest_TheReplyIsShownAsTheFlowGaveIt(t *testing.T) {
	_, p := aProject(t)
	p.testBody = `{"ok":true,"dry":true,"ms":3,"writes":1,
 "reply":{"status":404,"headers":{"Content-Type":"text/plain"},"body":"no such order\nsorry","message":"The order was not found.","implicit":false},
 "error":null,"trace":[],"logs":[],"outputs":{}}`

	out, _, err := run(t, "", "test", "orders")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, out,
		"Reply: 404 (text/plain)",
		"  The order was not found.\n  no such order\n  sorry\n",
		"1 write held back")
	mustNotContain(t, out, "1 writes")
}

// An input file that is not there is said, and nothing is sent.
func TestTest_AnInputFileThatIsNotThereIsSaidAndNothingIsSent(t *testing.T) {
	_, p := aProject(t)

	_, _, err := run(t, "", "test", "orders", "--input", "nothing-here.json")
	if err == nil {
		t.Fatal("an input file that is not there was run")
	}
	mustContain(t, err.Error(), "read the input", "nothing-here.json")
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a run was sent")
	}
}

// A flow file that is not a flow is refused on this machine, naming where, and the
// platform is never asked to run it.
func TestTest_AFileThatIsNotAFlowIsRefusedBeforeAnythingIsSent(t *testing.T) {
	dir, p := aProject(t)
	write(t, filepath.Join(dir, "flows", "orders.flow.json"),
		`{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A","cfg":{"method":"POST","sufix":"","who":"anyone","fields":[]}}],"edges":[]}`)

	_, _, err := run(t, "", "test", "orders")
	// The project does not compile with such a file, and says where.
	if err == nil {
		t.Fatal("a file that is not a flow was run")
	}
	mustContain(t, err.Error(), "nodes[0].cfg", "sufix")
	if p.called("POST /ops/atomic/flow/test") != 0 {
		t.Error("a run was sent")
	}
}
