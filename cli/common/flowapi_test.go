package common

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// flowAPI is a platform that serves the three flow routes, with what it was asked.
type flowAPI struct {
	mu     sync.Mutex
	calls  []string
	bodies []map[string]any
	status int
	answer string
}

func (a *flowAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, r.Method+" "+r.URL.RequestURI())
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	a.bodies = append(a.bodies, body)
	if a.status != 0 {
		w.WriteHeader(a.status)
	}
	_, _ = w.Write([]byte(a.answer))
}

func withFlowAPI(t *testing.T, status int, answer string) *flowAPI {
	t.Helper()
	a := &flowAPI{status: status, answer: answer}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	prev := APIBaseURL
	APIBaseURL = srv.URL
	t.Cleanup(func() { APIBaseURL = prev })
	t.Setenv("HOME", t.TempDir())
	if err := SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatal(err)
	}
	ConsumeDriftfileSchemaRefresh()
	return a
}

const aFlowBody = `{"v":1,"nodes":[],"edges":[]}`

// A check of a flow that no function declares yet sends the flow and nothing about
// a declaration, so the platform skips the checks that need one.
func TestCheckFlowOnPlatform_AFlowAloneCarriesNoDeclaration(t *testing.T) {
	api := withFlowAPI(t, 0, `{"ok":true,"problems":[],"derived":{"trigger":"http","steps":3,"format":1,"secrets":["A"],"env":[],"hosts":[],"links":[]}}`)

	check, err := CheckFlowOnPlatform([]byte(aFlowBody), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !check.OK || check.Derived == nil || check.Derived.Steps != 3 || len(check.Derived.Secrets) != 1 {
		t.Errorf("the answer is read as %+v / %+v", check, check.Derived)
	}
	if got := api.calls[0]; got != "POST /ops/atomic/flow/validate" {
		t.Errorf("the check went to %q", got)
	}
	body := api.bodies[0]
	for _, key := range []string{"name", "method", "secrets", "env", "cron", "known"} {
		if _, there := body[key]; there {
			t.Errorf("a check of a flow alone sent %q: %v", key, body)
		}
	}
	// The stub decodes what it was sent, so the flow comes back with its keys sorted:
	// the same flow, whole.
	if flow, _ := json.Marshal(body["flow"]); string(flow) != `{"edges":[],"nodes":[],"v":1}` {
		t.Errorf("the flow was sent as %s, want it whole", flow)
	}
}

// A function's declaration is the whole of what it declares: a function that
// declares no secret says so with an empty list, and the platform then refuses a
// flow that reads one. Left out, the platform would fall back to the live function.
func TestCheckFlowOnPlatform_ADeclaredNothingIsSentAsNothing(t *testing.T) {
	api := withFlowAPI(t, 0, `{"ok":true,"problems":[]}`)

	_, err := CheckFlowOnPlatform([]byte(aFlowBody), &FlowDeclaration{
		Name: "orders", Method: "POST", Declared: true,
		Cron: "30 3 * * *", PollMS: 250, MaxRetry: 5,
		Known: &FlowKnown{Queues: []string{"jobs"}, Collections: []string{"orders"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := api.bodies[0]
	if body["name"] != "orders" || body["method"] != "post" {
		t.Errorf("the function is %v / %v, want orders and the method in lower case", body["name"], body["method"])
	}
	if s, ok := body["secrets"].([]any); !ok || len(s) != 0 {
		t.Errorf("secrets = %#v, want an empty list: the function declares none", body["secrets"])
	}
	if e, ok := body["env"].(map[string]any); !ok || len(e) != 0 {
		t.Errorf("env = %#v, want an empty object: the function declares none", body["env"])
	}
	if body["cron"] != "30 3 * * *" || body["poll_ms"] != float64(250) || body["max_retry"] != float64(5) {
		t.Errorf("the entry's schedule and tuning are %v / %v / %v", body["cron"], body["poll_ms"], body["max_retry"])
	}
	known, _ := body["known"].(map[string]any)
	if q, _ := known["queues"].([]any); len(q) != 1 || q[0] != "jobs" {
		t.Errorf("known = %v, want the queue", known)
	}
	// A list nobody supplied is a check skipped, and a list supplied empty is one made.
	if b, ok := known["buckets"].([]any); !ok || len(b) != 0 {
		t.Errorf("known.buckets = %#v, want an empty list: the project declares none", known["buckets"])
	}
}

// A refusal comes back as the failure the flow routes' words make.
func TestCheckFlowOnPlatform_ASliceFromBeforeFlowsIsRefusedPlainly(t *testing.T) {
	withFlowAPI(t, http.StatusNotImplemented, `{"error":"flow_runtime_unsupported","message":"x"}`)
	_, err := CheckFlowOnPlatform([]byte(aFlowBody), nil)
	if err == nil || CodeOf(err) != "DRIFT-1026" || !strings.Contains(err.Error(), "flows need the next one") {
		t.Errorf("the failure is %v", err)
	}
}

// A test run is a dry one unless it is told to write, and carries the input as the
// platform shapes it.
func TestRunFlowTest_IsDryUnlessItIsToldToWrite(t *testing.T) {
	answer := `{"ok":true,"dry":true,"ms":4,"writes":2,"reply":{"status":201,"headers":{"Content-Type":"application/json"},"body":{"a":1},"message":"","implicit":false},"error":null,"trace":[{"id":"t","iter":0,"name":"A","status":"ok","ms":1,"port":"out","note":"","warns":[]}],"logs":["hello"],"outputs":{}}`
	api := withFlowAPI(t, 0, answer)

	res, err := RunFlowTest([]byte(aFlowBody), &FlowDeclaration{Name: "orders", Method: "post"}, json.RawMessage(`{"body":{"x":1}}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !res.Dry || res.Writes != 2 || res.Reply.Status != 201 || len(res.Trace) != 1 || res.Logs[0] != "hello" {
		t.Errorf("the answer is read as %+v", res)
	}
	if api.calls[0] != "POST /ops/atomic/flow/test" {
		t.Errorf("the run went to %q", api.calls[0])
	}
	if api.bodies[0]["mode"] != "dry" {
		t.Errorf("mode = %v, want dry", api.bodies[0]["mode"])
	}
	if in, _ := json.Marshal(api.bodies[0]["input"]); string(in) != `{"body":{"x":1}}` {
		t.Errorf("input = %s", in)
	}

	if _, err := RunFlowTest([]byte(aFlowBody), nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if api.bodies[1]["mode"] != "live" {
		t.Errorf("a live run sent mode %v", api.bodies[1]["mode"])
	}
	if _, there := api.bodies[1]["input"]; there {
		t.Errorf("a run with no input sent one: %v", api.bodies[1]["input"])
	}
}

// Reading a flow back asks for the function by name and method, and for a version
// by how many deploys back it is, only when one is asked for.
func TestReadFlowFromPlatform_AsksForTheFunctionAndTheVersion(t *testing.T) {
	api := withFlowAPI(t, 0, `{"flow":{"v":1},"rev":"sha256:ab","version":4,"position":2,"deployed_at":"2026-12-01T10:00:00Z","note":"n","runtime":{"format":1}}`)

	got, err := ReadFlowFromPlatform("orders/:id", "post", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 4 || got.Rev != "sha256:ab" || got.Position != 2 || got.Note != "n" || got.Runtime.Format != 1 || string(got.Flow) != `{"v":1}` {
		t.Errorf("the answer is read as %+v", got)
	}
	if want := "GET /ops/atomic/flow?method=post&name=orders%2F%3Aid&position=2"; api.calls[0] != want {
		t.Errorf("the read went to %q, want %q", api.calls[0], want)
	}

	if _, err := ReadFlowFromPlatform("orders", "post", 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(api.calls[1], "position") {
		t.Errorf("a read of the live version named a position: %q", api.calls[1])
	}
}

func TestReadFlowFromPlatform_AFlowThatIsNotThereIsSaidInThePlatformsWords(t *testing.T) {
	withFlowAPI(t, http.StatusNotFound, `{"error":"flow_not_found","message":"no such function"}`)
	_, err := ReadFlowFromPlatform("orders", "post", 0)
	if err == nil || !strings.Contains(err.Error(), "no such function") || strings.Contains(err.Error(), "flow_not_found") {
		t.Errorf("the failure is %v", err)
	}
	if CodeOf(err) != "DRIFT-1003" {
		t.Errorf("CodeOf reads %q, want DRIFT-1003", CodeOf(err))
	}
}
