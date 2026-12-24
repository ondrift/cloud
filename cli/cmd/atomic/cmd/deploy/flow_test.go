package atomic_cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// aFlowFile is a flow file as a person's editor leaves it: indented, with a
// trailing newline. The bytes are the point: a flow is stored and compared by
// the digest of exactly these, so nothing may reformat them on the way out.
const aFlowFile = "{\n  \"v\": 1,\n  \"nodes\": [\n    {\"id\": \"t\", \"type\": \"t.http\", \"name\": \"A web request arrives\", \"cfg\": {\"method\": \"POST\", \"suffix\": \"\", \"who\": \"anyone\", \"fields\": []}}\n  ],\n  \"edges\": []\n}\n"

// received is what one deploy put on the wire.
type received struct {
	meta       map[string]any
	source     []byte
	userSource []byte
	hasUser    bool
}

// flowPlatform answers POST /ops/atomic with status and body, and keeps what it
// was sent. Every request after the first is kept too, in order.
type flowPlatform struct {
	mu       sync.Mutex
	requests []received
	status   int
	body     string
}

func (p *flowPlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/ops/atomic" {
		http.NotFound(w, r)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var got received
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(part)
		switch part.FormName() {
		case "metadata":
			if err := json.Unmarshal(data, &got.meta); err != nil {
				http.Error(w, "metadata is not JSON", http.StatusBadRequest)
				return
			}
		case "source":
			got.source = data
		case "user-source":
			got.userSource, got.hasUser = data, true
		}
	}
	p.mu.Lock()
	p.requests = append(p.requests, got)
	status, body := p.status, p.body
	p.mu.Unlock()
	if status == 0 {
		status, body = http.StatusOK, `{}`
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// withFlowPlatform points the CLI at a stub that records deploys, with a session
// seeded in a scratch HOME so nothing reaches the operator's own.
func withFlowPlatform(t *testing.T, status int, body string) *flowPlatform {
	t.Helper()
	p := &flowPlatform{status: status, body: body}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)

	prev := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = prev })
	t.Setenv("HOME", t.TempDir())
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatalf("seeding the session: %v", err)
	}
	return p
}

func (p *flowPlatform) only(t *testing.T) received {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) != 1 {
		t.Fatalf("the platform was sent %d deploys, want 1", len(p.requests))
	}
	return p.requests[0]
}

// ordersFlow is the function a project declares for aFlowFile.
func ordersFlow() FunctionSpec {
	return FunctionSpec{Name: "post:orders", Flow: "flows/orders.flow.json"}
}

// The control: a function that is code is sent exactly as it was before flows,
// with no key a platform that predates them would log as unknown.
func TestOperatorSink_CodeCarriesNoFlowKeys(t *testing.T) {
	p := withFlowPlatform(t, 0, "")
	bin := t.TempDir() + "/app"
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := operatorSink(FuncArtifact{Name: "hello", Method: "get", Language: "go", Backend: "default", SourcePath: bin}); err != nil {
		t.Fatal(err)
	}
	got := p.only(t)

	for _, key := range []string{"kind", "flow_format"} {
		if _, there := got.meta[key]; there {
			t.Errorf("code is sent with %q: %v", key, got.meta)
		}
	}
}

// ─── the digest ──────────────────────────────────────────────────────────────

// An unchanged flow reads as unchanged: the same file and the same declaration
// make the same digest, which is what `drift apply` compares with the one the
// platform recorded.
func TestFlowDeployDigest_IsStableForTheSameFileAndDeclaration(t *testing.T) {
	a := FlowDeployDigest([]byte(aFlowFile), ordersFlow())
	b := FlowDeployDigest([]byte(aFlowFile), ordersFlow())
	if a == "" || a != b {
		t.Errorf("two digests of one flow are %q and %q", a, b)
	}
}

// Anything that changes what is deployed changes the digest, so it is never
// skipped as unchanged: a byte of the file, and each part of the declaration.
func TestFlowDeployDigest_ChangesWithTheFileAndWithTheDeclaration(t *testing.T) {
	t.Cleanup(func() { SetDeclaredSchedules(nil) })
	base := FlowDeployDigest([]byte(aFlowFile), ordersFlow())

	for name, change := range map[string]func() string{
		"a byte of the file": func() string {
			return FlowDeployDigest([]byte(strings.Replace(aFlowFile, "anyone", "key   ", 1)), ordersFlow())
		},
		"a space at the end of the file": func() string {
			return FlowDeployDigest([]byte(aFlowFile+" "), ordersFlow())
		},
		"a secret declared": func() string {
			s := ordersFlow()
			s.Secrets = []string{"STRIPE_KEY"}
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"a variable declared": func() string {
			s := ordersFlow()
			s.Env = map[string]string{"REGION": "eu"}
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"a variable's value": func() string {
			s := ordersFlow()
			s.Env = map[string]string{"REGION": "us"}
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"the queue's poll": func() string {
			s := ordersFlow()
			s.PollMS = 250
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"the queue's tries": func() string {
			s := ordersFlow()
			s.MaxRetry = 5
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"the function's route": func() string {
			s := ordersFlow()
			s.Name = "post:orders-v2"
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"the file's name": func() string {
			s := ordersFlow()
			s.Flow = "flows/renamed.flow.json"
			return FlowDeployDigest([]byte(aFlowFile), s)
		},
		"a schedule declared": func() string {
			SetDeclaredSchedules(map[string]string{"post:orders": "0 3 * * *"})
			defer SetDeclaredSchedules(nil)
			return FlowDeployDigest([]byte(aFlowFile), ordersFlow())
		},
	} {
		if got := change(); got == base {
			t.Errorf("%s does not change the digest, so a change to it would be skipped as unchanged", name)
		}
	}
}

// The digest of a flow is nothing to do with the SDK's release: a flow runs the
// platform's own runtime, and a new SDK is no reason to deploy it again.
func TestFlowDeployDigest_DoesNotMoveWithTheSDKRelease(t *testing.T) {
	pinDigestSDKTag(t, "sdk/v0.9.0", nil)
	flowBefore := FlowDeployDigest([]byte(aFlowFile), ordersFlow())
	codeBefore := DeployDigest("build-digest", someSpec)

	pinDigestSDKTag(t, "sdk/v0.9.1", nil)
	if got := FlowDeployDigest([]byte(aFlowFile), ordersFlow()); got != flowBefore {
		t.Errorf("a new SDK release moved a flow's digest, so every flow would deploy again: %s -> %s", flowBefore, got)
	}
	// The control: the same release does move a function that is code, so the
	// assertion above is about the flow and not about a lookup that never ran.
	if got := DeployDigest("build-digest", someSpec); got == codeBefore {
		t.Error("a new SDK release did not move a code function's digest, so this test proves nothing about flows")
	}
}

// The digest a flow function records is not the one a code function with the same
// declaration would, so a function that changes from code to a flow, or back, is
// deployed and never skipped.
func TestFlowDeployDigest_IsNotACodeFunctionsDigest(t *testing.T) {
	code := FunctionSpec{Name: "post:orders", Handler: "PostOrders"}
	if FlowDeployDigest([]byte(aFlowFile), ordersFlow()) == DeployDigest("abc", code) {
		t.Error("a flow and a code function have one digest")
	}
}

// ─── what is a flow, and what BuildBackends builds ───────────────────────────

func TestFunctionSpec_AFlowIsASpecThatNamesAFlowFile(t *testing.T) {
	if !ordersFlow().IsFlow() {
		t.Error("a spec naming a flow file is not a flow")
	}
	if (FunctionSpec{Name: "post:orders", Handler: "PostOrders"}).IsFlow() {
		t.Error("a spec naming a handler is a flow")
	}
}

// A flow has no source folder and no language, so the build has nothing to say
// about it: BuildBackends builds the code beside it and leaves it out.
func TestBuildBackends_LeavesAFlowOut(t *testing.T) {
	dir := concurrencyBackend(t, "go", "PostRPC")
	code := FunctionSpec{Name: "post:rpc", Handler: "PostRPC", Dir: dir}
	flow := FunctionSpec{Name: "post:orders", Flow: "flows/orders.flow.json", Dir: t.TempDir()}

	backends, err := BuildBackends([]FunctionSpec{code, flow})
	if err != nil {
		t.Fatalf("BuildBackends: %v", err)
	}
	var names []string
	for _, b := range backends {
		for _, f := range b.Funcs {
			names = append(names, f.Spec.Name)
		}
	}
	if len(names) != 1 || names[0] != "post:rpc" {
		t.Errorf("the build holds %v, want only the code function", names)
	}

	only, err := BuildBackends([]FunctionSpec{flow})
	if err != nil || len(only) != 0 {
		t.Errorf("a project of flows alone builds %v, %v; want nothing and no error", only, err)
	}
}

// A flow takes its place among the slots: two functions that share a route are one
// slot twice, whatever serves them.
func TestCheckCollisions_AFlowAndACodeFunctionCannotShareASlot(t *testing.T) {
	err := CheckCollisions([]FunctionSpec{
		{Name: "post:orders", Handler: "PostOrders"},
		{Name: "post:orders", Flow: "flows/orders.flow.json"},
	})
	if err == nil || !strings.Contains(err.Error(), "post:orders") {
		t.Errorf("a flow and a handler on one route were accepted: %v", err)
	}
	if err := CheckCollisions([]FunctionSpec{
		{Name: "post:orders", Flow: "flows/orders.flow.json"},
		{Name: "post:orders-v2", Flow: "flows/orders.flow.json"},
	}); err != nil {
		t.Errorf("one flow file serving two routes was refused: %v", err)
	}
}

// ─── what the platform says a function is ────────────────────────────────────

// A deployed record says it is a flow, with its steps, so the plan and the listing
// can name it as one.
func TestDeployedFunctions_ReportsAFlowAsAFlow(t *testing.T) {
	listReturning(t, `[
		{"function_name":"orders","method":"post","digest":"abc","kind":"flow","flow":{"steps":5,"format":1,"version":3,"rev":"sha256:ff"}},
		{"function_name":"rpc","method":"post","digest":"def"}
	]`)

	fns, err := DeployedFunctions()
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]DeployedFunction{}
	for _, f := range fns {
		byKey[f.Key] = f
	}
	if f := byKey["post:orders"]; f.Kind != "flow" || f.FlowSteps != 5 {
		t.Errorf("the flow is read as %+v, want kind flow with 5 steps", f)
	}
	if f := byKey["post:rpc"]; f.Kind != "" || f.FlowSteps != 0 {
		t.Errorf("the function that is code is read as %+v, want no kind", f)
	}
}
