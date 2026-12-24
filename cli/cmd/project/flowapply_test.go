package project

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"
)

// flowSlice is a slice that holds flows, as far as `drift plan` and `drift apply`
// can tell: it lists what it serves with the digest each deploy recorded, takes a
// deploy by multipart as the operator does, and answers the platform's check of a
// flow. It records every deploy and every check.
type flowSlice struct {
	mu      sync.Mutex
	live    string
	records map[string]flowRecord // "post:orders" -> what the last deploy recorded
	deploys []flowDeploy
	checks  []map[string]any
	// listStatus, when set, answers the list of what is deployed with it.
	listStatus int
	// deployStatus and deployBody answer a deploy of a flow, in place of 200.
	deployStatus int
	deployBody   string
	// refuseDeploy, when it returns a status, answers that deploy with it.
	refuseDeploy func(n int, meta map[string]any) (int, string)
	// checkStatus and checkBody answer the platform's check of a flow, in place of
	// an answer that finds nothing wrong.
	checkStatus int
	checkBody   string
	// secrets are the secrets the slice holds.
	secrets []string
	// rec is every request the slice was asked.
	rec *recorder
}

type flowRecord struct {
	method, name, digest, kind string
	steps                      int
}

type flowDeploy struct {
	meta       map[string]any
	source     []byte
	userSource []byte
}

func (f *flowSlice) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ops/slice":
			if f.live == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, f.live)
		case r.URL.Path == "/ops/slice/status":
			_, _ = io.WriteString(w, `{"ready":true}`)
		case r.Method == http.MethodGet && r.URL.Path == "/ops/atomic":
			if f.listStatus != 0 {
				w.WriteHeader(f.listStatus)
				_, _ = io.WriteString(w, `{"error":"the list of functions is not available"}`)
				return
			}
			list := []map[string]any{}
			for _, rec := range f.records {
				row := map[string]any{"function_name": rec.name, "method": rec.method, "digest": rec.digest}
				if rec.kind != "" {
					row["kind"] = rec.kind
					row["flow"] = map[string]any{"steps": rec.steps, "format": 1}
				}
				list = append(list, row)
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && r.URL.Path == "/ops/atomic":
			dep := readFlowDeploy(t, r)
			f.deploys = append(f.deploys, dep)
			status, body := f.deployStatus, f.deployBody
			if f.refuseDeploy != nil {
				status, body = f.refuseDeploy(len(f.deploys), dep.meta)
			}
			if status != 0 && status != http.StatusOK {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
				return
			}
			method, name := dep.meta["method"].(string), dep.meta["name"].(string)
			rec := flowRecord{method: method, name: name, digest: dep.meta["digest"].(string)}
			if dep.meta["kind"] == "flow" {
				rec.kind, rec.steps = "flow", 5
			}
			if f.records == nil {
				f.records = map[string]flowRecord{}
			}
			f.records[method+":"+name] = rec
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/ops/atomic/flow/validate":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.checks = append(f.checks, body)
			if f.checkStatus != 0 {
				w.WriteHeader(f.checkStatus)
				_, _ = io.WriteString(w, f.checkBody)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"problems":[],"derived":{"trigger":"http","steps":5,"format":1}}`)
		case r.URL.Path == "/ops/backbone/secret/list":
			_ = json.NewEncoder(w).Encode(append([]string{}, f.secrets...))
		case r.Method == http.MethodGet && (r.URL.Path == "/ops/backbone/sql/admin/list" || r.URL.Path == "/ops/backbone/admin/queue/list" || r.URL.Path == "/ops/slice/domain" || r.URL.Path == "/ops/atomic/alert" || r.URL.Path == "/ops/atomic/auth"):
			_, _ = io.WriteString(w, `[]`)
		case r.URL.Path == "/ops/canvas" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"deployed":false,"sites":[]}`)
		case r.URL.Path == "/ops/slice/price":
			_, _ = io.WriteString(w, `{"monthly_cents":0}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}
}

func readFlowDeploy(t *testing.T, r *http.Request) flowDeploy {
	t.Helper()
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("the upload is not multipart: %v", err)
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	var dep flowDeploy
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return dep
		}
		if err != nil {
			t.Fatalf("reading the upload: %v", err)
		}
		data, _ := io.ReadAll(part)
		switch part.FormName() {
		case "metadata":
			if err := json.Unmarshal(data, &dep.meta); err != nil {
				t.Fatalf("metadata is not JSON: %v", err)
			}
		case "source":
			dep.source = data
		case "user-source":
			dep.userSource = data
		}
	}
}

func (f *flowSlice) deployCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.deploys)
}

func (f *flowSlice) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.checks)
}

// flowsDriftfile declares two flows and the queue the second drains.
const flowsDriftfile = `slice "shop" {}

atomic {
  backend "default" {
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
    flow "QUEUE jobs" {
      file   = "flows/jobs.flow.json"
      memory = "16MiB"
    }
  }
}

backbone {
  queue "jobs" {}
}
`

// ordersFile and jobsFile are the two flows of that project, with a step each
// beside their trigger.
var (
	ordersFile = flowDoc(httpTrigger("POST", ""), `{"id":"r","type":"r.end","name":"Reply","cfg":{"outcome":"ok","status":200,"kind":"json","json":{"t":"object","items":[]},"text":[],"location":[],"message":[],"headers":[]}}`)
	jobsFile   = flowDoc(queueTrigger("jobs"), `{"id":"l","type":"l.log","name":"Log","cfg":{"msg":["handled"]}}`)
)

// flowsProject lays a project of flows out in the working directory, beside a slice
// that already holds the shape the file declares, so what a test reads is what the
// deploy does and not what a resize does. files overrides or adds files by path.
func flowsProject(t *testing.T, driftfile string, files map[string]string) *flowSlice {
	t.Helper()
	slice := &flowSlice{}
	slice.rec = stubAPI(t, slice.handler(t))
	// After the stub, which gives the test a HOME of its own.
	withFlowFormat(t)
	applyIn(t, driftfile)
	all := map[string]string{"flows/orders.flow.json": ordersFile, "flows/jobs.flow.json": jobsFile}
	for name, body := range files {
		all[name] = body
	}
	for name, body := range all {
		writeFile(t, filepath.FromSlash(name), body)
	}
	t.Setenv("DRIFT_SLICE", "")
	forceRedeploy = false
	t.Cleanup(func() { forceRedeploy = false; atomic_cmd.SetDeclaredSchedules(nil) })
	slice.live = liveAtFileShape(t)
	return slice
}

// applyFlows runs `drift apply` on the project in the working directory and returns
// what it printed.
func applyFlows(t *testing.T) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = applyAgreeingAtZero(t) })
	return out, err
}

func editFile(t *testing.T, path string, edit func(string) string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(edit(string(raw))), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ─── apply ───────────────────────────────────────────────────────────────────

// A flow is shipped as a flow, once, and an apply with nothing changed leaves it
// alone and says so; a change to the file or to the declaration ships it again.
func TestApply_ShipsAFlowAsAFlowAndLeavesItWhenNothingChanged(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)

	out, err := applyFlows(t)
	if err != nil {
		t.Fatalf("the first apply: %v\n%s", err, out)
	}
	if got := slice.deployCount(); got != 2 {
		t.Fatalf("the first apply sent %d deploys, want the two flows", got)
	}
	byName := map[string]flowDeploy{}
	for _, d := range slice.deploys {
		byName[d.meta["method"].(string)+":"+d.meta["name"].(string)] = d
	}
	orders, ok := byName["post:orders"]
	if !ok {
		t.Fatalf("no deploy of post:orders: %v", byName)
	}
	if orders.meta["kind"] != "flow" || orders.meta["language"] != "node" || orders.meta["flow_format"] != float64(1) {
		t.Errorf("the deploy is %v, want a Node function of kind flow in format 1", orders.meta)
	}
	if _, there := orders.meta["handler"]; there {
		t.Errorf("a flow was sent with a handler: %v", orders.meta)
	}
	for _, want := range []string{"post:orders", "queue:jobs", "flow"} {
		if !strings.Contains(out, want) {
			t.Errorf("the apply does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "flow (unchanged)") {
		t.Errorf("the first apply calls a flow unchanged:\n%s", out)
	}

	// Nothing changed: nothing is sent, and each flow says it was left alone.
	out, err = applyFlows(t)
	if err != nil {
		t.Fatalf("the second apply: %v\n%s", err, out)
	}
	if got := slice.deployCount(); got != 2 {
		t.Errorf("an apply with nothing changed sent deploys again (%d in all)", got)
	}
	if n := strings.Count(out, "flow (unchanged)"); n != 2 {
		t.Errorf("the second apply says a flow is unchanged %d times, want once for each of the two:\n%s", n, out)
	}

	// A byte of the file changes only that flow.
	editFile(t, filepath.Join("flows", "orders.flow.json"), func(s string) string { return s + "\n" })
	if _, err := applyFlows(t); err != nil {
		t.Fatalf("the apply after the file changed: %v", err)
	}
	if got := slice.deployCount(); got != 3 {
		t.Errorf("an apply after one file changed sent %d deploys in all, want 3", got)
	}
	if last := slice.deploys[2].meta; last["name"] != "orders" {
		t.Errorf("the deploy after the change was %v, want orders", last)
	}
	if slice.deploys[2].meta["digest"] == orders.meta["digest"] {
		t.Error("the changed file went up under the old digest")
	}

	// The declaration alone, with the file as it was, ships it again.
	editFile(t, "Driftfile", func(s string) string {
		return strings.Replace(s, `file   = "flows/orders.flow.json"`, `file   = "flows/orders.flow.json"`+"\n      env    = { REGION = \"eu\" }", 1)
	})
	if _, err := applyFlows(t); err != nil {
		t.Fatalf("the apply after the declaration changed: %v", err)
	}
	if got := slice.deployCount(); got != 4 {
		t.Errorf("a change to the declaration alone sent %d deploys in all, want 4: the new variable never shipped", got)
	}
	if env, _ := slice.deploys[3].meta["env"].(map[string]any); env["REGION"] != "eu" {
		t.Errorf("the declared variable was not sent: %v", slice.deploys[3].meta["env"])
	}
}

// The unchanged queue flow is recognised too: the platform lists it by the
// queue's name, and that is the key the apply looks it up by.
func TestApply_AnUnchangedQueueFlowIsLeftAlone(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	before := slice.deployCount()
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	for _, d := range slice.deploys[before:] {
		t.Errorf("an apply with nothing changed deployed %v again", d.meta["name"])
	}
}

// A redeploy sends every flow whether or not it changed.
func TestApply_RedeployShipsAnUnchangedFlowAgain(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	a := noAnswers()
	a.price = 0
	var err error
	captureStdout(t, func() {
		err = runLocalApply(applyOptions{noEnvFile: true, answers: a, redeploy: true, out: os.Stdout, in: strings.NewReader("")})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := slice.deployCount(); got != 4 {
		t.Errorf("a redeploy sent %d deploys in all, want the two flows again (4)", got)
	}
}

// A flow ships beside code, after it, and its line says it is a flow.
func TestApply_ShipsFlowsAfterTheCode(t *testing.T) {
	driftfile := `slice "shop" {}

atomic {
  backend "default" {
    function "GET /hello" {
      handler = "GetHello"
      memory  = "32MiB"
    }
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
  }
}
`
	slice := flowsProject(t, driftfile, map[string]string{"atomic/hello.js": helloHandler})

	out, err := applyFlows(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if slice.deployCount() != 2 {
		t.Fatalf("%d deploys, want the function and the flow", slice.deployCount())
	}
	if first, second := slice.deploys[0].meta, slice.deploys[1].meta; first["name"] != "hello" || second["kind"] != "flow" {
		t.Errorf("the deploys were %v then %v, want the code and then the flow", first["name"], second["name"])
	}
	if _, there := slice.deploys[0].meta["kind"]; there {
		t.Errorf("the code function was sent as a flow: %v", slice.deploys[0].meta)
	}
	if hello, orders := strings.Index(out, "get:hello"), strings.Index(out, "post:orders"); hello < 0 || orders < hello {
		t.Errorf("the apply lists the flow before the code, or not at all:\n%s", out)
	}
}

// The platform refuses a flow, and the run stops there: the failure lists the
// problems, what this run had deployed, and what it never reached.
func TestApply_AFlowTheOperatorRefusesStopsTheRunAndSaysWhatLanded(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.refuseDeploy = func(n int, meta map[string]any) (int, string) {
		if meta["name"] == "jobs" {
			return http.StatusUnprocessableEntity,
				`{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[{"node":"l","level":"error","code":"ref_missing","message":"Data from a step that is not in the flow (\"zz\") is used here."}]}`
		}
		return 0, ""
	}

	_, err := applyFlows(t)
	if err == nil {
		t.Fatal("an apply whose flow was refused succeeded")
	}
	got := err.Error()
	for _, want := range []string{
		`step l: Data from a step that is not in the flow ("zz") is used here. (ref_missing)`,
		"Backbone was already applied.",
		"Deployed this run: post:orders",
		"Not attempted: none",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the failure does not say %q:\n%s", want, got)
		}
	}
	if common.CodeOf(err) != "DRIFT-1025" {
		t.Errorf("CodeOf reads %q, want DRIFT-1025", common.CodeOf(err))
	}
}

// A flow that is refused first leaves the ones after it unattempted, and says so.
func TestApply_TheFlowsAfterARefusedOneAreNamedAsNotAttempted(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.refuseDeploy = func(n int, meta map[string]any) (int, string) {
		if n == 1 {
			return http.StatusUnprocessableEntity, `{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[{"node":"","level":"error","code":"cfg_invalid","message":"x"}]}`
		}
		return 0, ""
	}
	_, err := applyFlows(t)
	if err == nil {
		t.Fatal("a refused flow was reported as applied")
	}
	for _, want := range []string{"Deployed this run: none", "Not attempted: queue:jobs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
}

// A code function that fails leaves the flows unattempted, and they are named.
func TestApply_ARefusedFunctionLeavesTheFlowsUnattempted(t *testing.T) {
	driftfile := strings.Replace(flowsDriftfile, `    flow "POST /orders" {`, `    function "GET /hello" {
      handler = "GetHello"
      memory  = "32MiB"
    }
    flow "POST /orders" {`, 1)
	slice := flowsProject(t, driftfile, map[string]string{"atomic/hello.js": helloHandler})
	slice.refuseDeploy = func(n int, meta map[string]any) (int, string) {
		if meta["name"] == "hello" {
			return http.StatusInternalServerError, `{"error":"the runner could not be reached"}`
		}
		return 0, ""
	}
	_, err := applyFlows(t)
	if err == nil {
		t.Fatal("a refused function was reported as applied")
	}
	for _, want := range []string{"post:orders", "queue:jobs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not name the unattempted flow %q:\n%s", want, err)
		}
	}
	if !strings.Contains(err.Error(), "Not attempted:") {
		t.Errorf("the failure lists nothing as not attempted:\n%s", err)
	}
}

// A slice from before flows is told plainly, nothing else is attempted, and the
// failure carries the code that explains it, once.
func TestApply_ASliceFromBeforeFlowsIsSaidPlainly(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.deployStatus = http.StatusNotImplemented
	slice.deployBody = `{"error":"flow_runtime_unsupported","message":"this slice runs a release that cannot run flows"}`

	_, err := applyFlows(t)
	if err == nil {
		t.Fatal("an apply of flows to a slice that cannot run them succeeded")
	}
	for _, want := range []string{"this slice runs an older platform version", "flows need the next one", "Nothing was changed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
	requireOneCodeLine(t, "the apply", err.Error(), "DRIFT-1026")
	if got := slice.deployCount(); got != 1 {
		t.Errorf("%d deploys were attempted against a slice that cannot run flows, want the first only", got)
	}
}

// ─── plan ────────────────────────────────────────────────────────────────────

// planFlows runs `drift plan` on the project in the working directory.
func planFlows(t *testing.T) (string, error) {
	t.Helper()
	return planOutput(t, "--no-env-file")
}

// A plan names a flow as a flow, with its steps, in the words it uses for every
// other line. The golden is the whole text, so a change to any word of it is seen.
func TestPlan_NamesAFlowAsAFlow(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	// One flow is on the slice as the file has it, and the other is not there yet.
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	slice.mu.Lock()
	delete(slice.records, "queue:jobs")
	slice.mu.Unlock()

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	assertGolden(t, "flowplan.golden", out)
}

// A flow whose file or declaration changed says so, with the two digests.
func TestPlan_AChangedFlowSaysItsFlowOrDeclarationChanged(t *testing.T) {
	flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	editFile(t, filepath.Join("flows", "orders.flow.json"), func(s string) string { return s + "\n" })

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	for _, want := range []string{"~ flow POST /orders", "flow or declaration changed (digest ", "2 steps"} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "~ flow QUEUE jobs") {
		t.Errorf("the plan marks the flow that did not change:\n%s", out)
	}
}

// A flow the file stops declaring is a removal, named as a flow and not as code,
// and the plan says what goes with it. The flow the file still declares is not
// listed as removed.
func TestPlan_AFlowTheFileNoLongerDeclaresIsARemovalNamedAsAFlow(t *testing.T) {
	flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	const queueFlow = `    flow "QUEUE jobs" {
      file   = "flows/jobs.flow.json"
      memory = "16MiB"
    }
`
	editFile(t, "Driftfile", func(s string) string {
		if !strings.Contains(s, queueFlow) {
			t.Fatalf("the fixture no longer holds the queue flow this test removes:\n%s", s)
		}
		return strings.Replace(s, queueFlow, "", 1)
	})

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	for _, want := range []string{
		"- flow QUEUE jobs",
		"deployed flow, triggers and history are deleted",
		"Removes   flow QUEUE jobs",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "deployed code") {
		t.Errorf("the plan calls a flow code:\n%s", out)
	}
	if strings.Contains(out, "- flow POST /orders") || strings.Contains(out, "Removes   flow POST /orders") {
		t.Errorf("the plan removes POST /orders, which the file still declares:\n%s", out)
	}
}

// When what is deployed cannot be read, a flow is not compared, and the plan says so
// instead of calling it new or unchanged.
func TestPlan_AFlowIsNotComparedWhenWhatIsDeployedCannotBeRead(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	slice.mu.Lock()
	slice.listStatus = http.StatusInternalServerError
	slice.mu.Unlock()

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if got := strings.Count(out, "flow not compared"); got != 2 {
		t.Errorf("the plan says a flow was not compared %d times, want once for each of the two:\n%s", got, out)
	}
	for _, wrong := range []string{"not deployed yet", "unchanged (digest", "flow or declaration changed"} {
		if strings.Contains(out, wrong) {
			t.Errorf("the plan says %q of a flow it could not compare:\n%s", wrong, out)
		}
	}
}

// The removal of a flow is agreed to by the address the plan prints for it, and an
// apply that is not given that answer says which one it needs.
func TestApply_ARemovedFlowIsAgreedToByTheAddressThePlanPrints(t *testing.T) {
	flowsProject(t, flowsDriftfile, nil)
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	editFile(t, "Driftfile", func(s string) string {
		return strings.Replace(s, `    flow "QUEUE jobs" {
      file   = "flows/jobs.flow.json"
      memory = "16MiB"
    }
`, "", 1)
	})

	err := applyAgreeingAtZero(t)
	if err == nil || !strings.Contains(err.Error(), `--approve-remove "flow QUEUE jobs"`) {
		t.Fatalf("an apply that removes a flow without an answer for it: %v", err)
	}
	if err := runApplyAgreeingToRemove(t, "flow QUEUE jobs"); err != nil {
		t.Errorf("an apply that agrees to the flow's removal by its address was refused: %v", err)
	}
}

// A plan asks the platform whether a flow that would deploy could be, with the
// declaration of the function it is, and asks nothing about one that is as deployed.
func TestPlan_AsksThePlatformAboutEachFlowThatWouldDeploy(t *testing.T) {
	driftfile := strings.Replace(flowsDriftfile, `      file   = "flows/orders.flow.json"`,
		`      file   = "flows/orders.flow.json"`+"\n      secrets = [\"STRIPE_KEY\"]\n      env     = { REGION = \"eu\" }", 1)
	driftfile = strings.Replace(driftfile, "backbone {",
		"backbone {\n  nosql \"orders\" {\n    size = \"8MiB\"\n  }\n  secret \"STRIPE_KEY\" {\n    value = env(\"STRIPE_KEY\")\n  }\n", 1)
	t.Setenv("STRIPE_KEY", "sk-test")
	slice := flowsProject(t, driftfile, map[string]string{
		"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY"), readsEnv("REGION")),
	})

	// Nothing is deployed, so both flows would be.
	if _, err := planFlows(t); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if got := slice.checkCount(); got != 2 {
		t.Fatalf("the plan asked the platform about %d flows, want both", got)
	}
	var orders map[string]any
	for _, c := range slice.checks {
		if c["name"] == "orders" {
			orders = c
		}
	}
	if orders == nil {
		t.Fatalf("no check of orders: %v", slice.checks)
	}
	if orders["method"] != "post" {
		t.Errorf("the check names the method %v, want post", orders["method"])
	}
	if s, _ := orders["secrets"].([]any); len(s) != 1 || s[0] != "STRIPE_KEY" {
		t.Errorf("the check carries secrets %v, want the declared STRIPE_KEY", orders["secrets"])
	}
	if e, _ := orders["env"].(map[string]any); e["REGION"] != "eu" {
		t.Errorf("the check carries env %v, want the declared REGION", orders["env"])
	}
	known, _ := orders["known"].(map[string]any)
	if c, _ := known["collections"].([]any); len(c) != 1 || c[0] != "orders" {
		t.Errorf("the check carries known.collections %v, want the one the file declares", known["collections"])
	}
	if q, _ := known["queues"].([]any); len(q) != 1 || q[0] != "jobs" {
		t.Errorf("the check carries known.queues %v, want the queue the file declares", known["queues"])
	}
	if _, there := known["buckets"].([]any); !there {
		t.Errorf("the check leaves the buckets out, which skips the check of them instead of saying there are none: %v", known)
	}
	if flowJSON, _ := json.Marshal(orders["flow"]); !strings.Contains(string(flowJSON), "STRIPE_KEY") {
		t.Errorf("the check does not carry the flow: %s", flowJSON)
	}

	// Apply, and the same plan asks nothing: every flow is as deployed.
	if _, err := applyFlows(t); err != nil {
		t.Fatal(err)
	}
	before := slice.checkCount()
	if _, err := planFlows(t); err != nil {
		t.Fatal(err)
	}
	if after := slice.checkCount(); after != before {
		t.Errorf("a plan of flows that are as deployed asked the platform %d more times, want none", after-before)
	}
}

// What the platform refuses, the plan marks and says; and an apply stops before it
// has created, resized or sent anything.
func TestPlan_AFlowThePlatformRefusesIsMarkedAndStopsTheApply(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.checkBody = `{"ok":false,"problems":[` +
		`{"node":"l","level":"error","code":"ref_not_before","message":"Data from Find is used here, but that step does not come before this one."},` +
		`{"node":"","level":"warn","code":"no_reply","message":"A path ends without a reply."}],"derived":null}`
	slice.checkStatus = http.StatusOK

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	for _, want := range []string{
		"! flow POST /orders",
		"the platform refuses this flow",
		"step l: Data from Find is used here, but that step does not come before this one. (ref_not_before)",
		"warning: A path ends without a reply. (no_reply)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}

	var applyErr error
	captureStdout(t, func() { applyErr = applyAgreeingAtZero(t) })
	if applyErr == nil {
		t.Fatal("an apply of a flow the platform refuses succeeded")
	}
	if common.CodeOf(applyErr) != "DRIFT-1025" {
		t.Errorf("CodeOf reads %q, want DRIFT-1025:\n%v", common.CodeOf(applyErr), applyErr)
	}
	if !strings.Contains(applyErr.Error(), "ref_not_before") {
		t.Errorf("the refusal does not carry the problem:\n%v", applyErr)
	}
	if slice.deployCount() != 0 {
		t.Errorf("%d deploys were sent after the platform refused the flow", slice.deployCount())
	}
}

// A warning does not stop anything: it is said in the plan.
func TestPlan_AWarningIsSaidAndStopsNothing(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.checkBody = `{"ok":true,"problems":[{"node":"r","level":"warn","code":"no_reply","message":"A path ends without a reply."}],"derived":null}`
	slice.checkStatus = http.StatusOK

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !strings.Contains(out, "warning, step r: A path ends without a reply. (no_reply)") {
		t.Errorf("the plan does not say the warning:\n%s", out)
	}
	if strings.Contains(out, "the platform refuses") {
		t.Errorf("the plan refuses a flow that has only a warning:\n%s", out)
	}
	if _, err := applyFlows(t); err != nil {
		t.Errorf("an apply of a flow with a warning was refused: %v", err)
	}
}

// A platform that cannot check a flow leaves the checks this machine made, says
// that it did not check, and the apply goes on to the deploy, which checks again.
func TestPlan_APlatformThatCannotCheckAFlowIsSaidAndNothingIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"a platform from before flows": {http.StatusNotFound, `{"error":"not found"}`},
		"a slice from before flows":    {http.StatusNotImplemented, `{"error":"flow_runtime_unsupported","message":"x"}`},
		"a platform that fails":        {http.StatusInternalServerError, ``},
	} {
		t.Run(name, func(t *testing.T) {
			slice := flowsProject(t, flowsDriftfile, nil)
			slice.checkStatus, slice.checkBody = tc.status, tc.body

			out, err := planFlows(t)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if !strings.Contains(out, "the platform's own check of flow POST /orders did not run") {
				t.Errorf("the plan does not say the platform's check did not run:\n%s", out)
			}
			if strings.Contains(out, "the platform refuses") {
				t.Errorf("a check that did not run was taken for a refusal:\n%s", out)
			}
		})
	}
}

// A slice that does not exist yet has nothing to check a flow against, and the
// plan does not pretend to.
func TestPlan_ASliceThatDoesNotExistYetAsksThePlatformNothing(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)
	slice.live = "" // the slice does not exist: GET /ops/slice answers not found

	out, err := planFlows(t)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if n := slice.checkCount(); n != 0 {
		t.Errorf("the plan asked the platform to check %d flows of a slice that does not exist", n)
	}
	if !strings.Contains(out, "+ flow POST /orders") || !strings.Contains(out, "(2 steps)") {
		t.Errorf("the plan of a new slice does not name its flows as flows:\n%s", out)
	}
}

// A plan changes nothing: it reads, asks for a price, and asks whether a flow could
// be deployed, which deploys nothing.
func TestPlan_OfFlowsIssuesNoWriteButTheQuoteAndTheCheck(t *testing.T) {
	slice := flowsProject(t, flowsDriftfile, nil)

	if _, err := planFlows(t); err != nil {
		t.Fatalf("plan: %v", err)
	}
	rec := slice.rec
	if rec.count("POST /ops/atomic/flow/validate") == 0 {
		t.Fatal("the plan never asked the platform about a flow, so this test checked nothing")
	}
	for _, hit := range rec.hits {
		if strings.HasPrefix(hit, "GET ") || hit == "POST /ops/slice/plan" || hit == "POST /ops/slice/price" ||
			hit == "POST /ops/atomic/flow/validate" {
			continue
		}
		t.Errorf("A PLAN ISSUED %q. It reads, asks for a plan, and writes nothing.", hit)
	}
}

// ─── golden ──────────────────────────────────────────────────────────────────

// testdataDir is this package's testdata, found before any test changes the working
// directory.
var testdataDir = func() string {
	abs, err := filepath.Abs("testdata")
	if err != nil {
		panic(err)
	}
	return abs
}()

// assertGolden compares text with testdata/<name>. DRIFT_UPDATE_GOLDEN=1 writes the
// file instead, for a change to the text that was meant.
func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join(testdataDir, name)
	if os.Getenv("DRIFT_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no golden at %s: %v\nit would hold:\n%s", path, err, got)
	}
	if !bytes.Equal(want, []byte(got)) {
		t.Errorf("the text is not the golden %s.\n--- want\n%s\n--- got\n%s\nDRIFT_UPDATE_GOLDEN=1 rewrites it, for a change that was meant.", name, want, got)
	}
}
