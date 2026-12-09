package atomic_cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

// tarEntry is one file of an archive.
type tarEntry struct {
	name string
	body []byte
	typ  byte
}

// readArchive lists every entry of a tar.gz, in order.
func readArchive(t *testing.T, raw []byte) []tarEntry {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the archive is not gzip: %v", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var out []tarEntry
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("the archive is not a tar: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tarEntry{name: hdr.Name, body: body, typ: hdr.Typeflag})
	}
}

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

// A flow's artifact is a tar.gz that holds exactly one file, flow.json, and that
// file is the flow as the person wrote it, byte for byte: the platform stores the
// archive, and a flow's revision is the digest of those bytes.
func TestFlowArchive_HoldsExactlyFlowJSONAsWritten(t *testing.T) {
	path, err := writeFlowArchive("flow.json", []byte(aFlowFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(path) })
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	entries := readArchive(t, raw)
	if len(entries) != 1 {
		t.Fatalf("the archive holds %d entries, want exactly one: %+v", len(entries), entries)
	}
	if entries[0].name != "flow.json" {
		t.Errorf("the entry is %q, want flow.json", entries[0].name)
	}
	if entries[0].typ != tar.TypeReg {
		t.Errorf("the entry is type %q, want a regular file", entries[0].typ)
	}
	if string(entries[0].body) != aFlowFile {
		t.Errorf("the flow in the archive is not the file as written:\n got %q\nwant %q", entries[0].body, aFlowFile)
	}
}

// The same bytes make the same archive, so a deploy of an unchanged flow sends
// what it sent before.
func TestFlowArchive_TheSameFileMakesTheSameArchive(t *testing.T) {
	read := func() []byte {
		path, err := writeFlowArchive("flow.json", []byte(aFlowFile))
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(path)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if !bytes.Equal(read(), read()) {
		t.Error("two archives of one file differ")
	}
}

// A deploy of a flow is a deploy of a Node function whose program is the flow:
// its metadata says `kind: flow` and the format of the file, names no handler and
// no wrapper, and does not say how the function is guarded or what it answers,
// which the platform reads out of the flow's own trigger step.
func TestDeployFlow_IsSentAsAFlowAndNothingElse(t *testing.T) {
	p := withFlowPlatform(t, 0, "")
	spec := ordersFlow()
	spec.Secrets = []string{"STRIPE_KEY"}
	spec.Env = map[string]string{"REGION": "eu"}

	if err := DeployFlow(spec, []byte(aFlowFile)); err != nil {
		t.Fatalf("DeployFlow: %v", err)
	}
	got := p.only(t)

	want := map[string]any{
		"name": "orders", "method": "post", "language": "node",
		"kind": "flow", "flow_format": float64(1),
		"auth": "", "backend": "", "stream": "", "response": "",
		"source_module": "", "entry_func": "", "protocol": "",
	}
	for key, value := range want {
		if got.meta[key] != value {
			t.Errorf("metadata %q = %#v, want %#v; all of it: %v", key, got.meta[key], value, got.meta)
		}
	}
	for _, absent := range []string{"handler", "concurrent", "concurrency", "probe", "dir"} {
		if _, there := got.meta[absent]; there {
			t.Errorf("metadata carries %q, which a flow has no use for: %v", absent, got.meta)
		}
	}
	if secrets, _ := got.meta["secrets"].([]any); len(secrets) != 1 || secrets[0] != "STRIPE_KEY" {
		t.Errorf("secrets = %v, want the declared STRIPE_KEY", got.meta["secrets"])
	}
	if env, _ := got.meta["env"].(map[string]any); env["REGION"] != "eu" {
		t.Errorf("env = %v, want the declared REGION", got.meta["env"])
	}
	if got.meta["digest"] != FlowDeployDigest([]byte(aFlowFile), spec) || got.meta["digest"] == "" {
		t.Errorf("digest = %v, want the flow's deploy digest %s", got.meta["digest"], FlowDeployDigest([]byte(aFlowFile), spec))
	}
}

// The two archives of a deploy: the program the slice runs, which is exactly
// flow.json, and the portable copy a snapshot keeps, which is exactly the file
// under the name the project gives it. Both hold the bytes of the one file.
func TestDeployFlow_SendsTheProgramAndThePortableCopy(t *testing.T) {
	p := withFlowPlatform(t, 0, "")

	if err := DeployFlow(ordersFlow(), []byte(aFlowFile)); err != nil {
		t.Fatalf("DeployFlow: %v", err)
	}
	got := p.only(t)

	source := readArchive(t, got.source)
	if len(source) != 1 || source[0].name != "flow.json" || string(source[0].body) != aFlowFile {
		t.Errorf("the source part is %+v, want exactly flow.json holding the file", source)
	}
	if !got.hasUser {
		t.Fatal("no user-source part: a snapshot could not bring the flow back")
	}
	user := readArchive(t, got.userSource)
	if len(user) != 1 || user[0].name != "flows/orders.flow.json" || string(user[0].body) != aFlowFile {
		t.Errorf("the user-source part is %+v, want exactly flows/orders.flow.json holding the file", user)
	}
}

// A flow that a queue starts is deployed with the queue's tuning, which the file
// does not hold: the platform reads it from the function's entry.
func TestDeployFlow_AQueueFlowCarriesItsQueueTuning(t *testing.T) {
	p := withFlowPlatform(t, 0, "")
	spec := FunctionSpec{Name: "queue:jobs", Flow: "flows/jobs.flow.json", PollMS: 250, MaxRetry: 5}

	if err := DeployFlow(spec, []byte(aFlowFile)); err != nil {
		t.Fatal(err)
	}
	got := p.only(t)

	if got.meta["method"] != "queue" || got.meta["name"] != "jobs" {
		t.Errorf("a queue flow is deployed as method queue and the queue's name, got %v / %v", got.meta["method"], got.meta["name"])
	}
	triggers, _ := got.meta["triggers"].([]any)
	if len(triggers) != 1 {
		t.Fatalf("triggers = %v, want the one queue trigger", got.meta["triggers"])
	}
	trigger, _ := triggers[0].(map[string]any)
	if trigger["type"] != "queue" || trigger["source"] != "jobs" || trigger["poll_ms"] != float64(250) || trigger["max_retry"] != float64(5) {
		t.Errorf("the queue trigger is %v, want queue jobs polled every 250 ms and tried 5 times", trigger)
	}
}

// A flow that a schedule starts is deployed with the schedule its entry declares.
func TestDeployFlow_AScheduleFlowCarriesItsCron(t *testing.T) {
	t.Cleanup(func() { SetDeclaredSchedules(nil) })
	SetDeclaredSchedules(map[string]string{"post:nightly": "30 3 * * *"})
	p := withFlowPlatform(t, 0, "")

	if err := DeployFlow(FunctionSpec{Name: "post:nightly", Flow: "flows/nightly.flow.json"}, []byte(aFlowFile)); err != nil {
		t.Fatal(err)
	}
	got := p.only(t)

	triggers, _ := got.meta["triggers"].([]any)
	if len(triggers) != 1 {
		t.Fatalf("triggers = %v, want the one schedule", got.meta["triggers"])
	}
	trigger, _ := triggers[0].(map[string]any)
	if trigger["type"] != "schedule" || trigger["schedule"] != "30 3 * * *" || trigger["method"] != "post" {
		t.Errorf("the schedule trigger is %v, want 30 3 * * * against post", trigger)
	}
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

// A slice from before flows cannot run one and says so. The CLI says what that
// means in one plain sentence, that nothing was changed, and names the failure.
func TestDeployFlow_ASliceFromBeforeFlowsIsSaidPlainly(t *testing.T) {
	withFlowPlatform(t, http.StatusNotImplemented,
		`{"error":"flow_runtime_unsupported","message":"this slice runs a release of the platform that cannot run flows of format 1 yet. Nothing was changed."}`)

	err := DeployFlow(ordersFlow(), []byte(aFlowFile))
	if err == nil {
		t.Fatal("a flow deployed to a slice that cannot run it")
	}
	for _, want := range []string{"this slice runs an older platform version", "flows need the next one", "Nothing was changed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
	if got := common.CodeOf(err); got != "DRIFT-1026" {
		t.Errorf("CodeOf reads %q, want DRIFT-1026:\n%s", got, err)
	}
}

// A flow the platform refuses comes back with its problems, one to a line.
func TestDeployFlow_AFlowTheOperatorRefusesListsItsProblems(t *testing.T) {
	withFlowPlatform(t, http.StatusUnprocessableEntity,
		`{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[{"node":"n3","level":"error","code":"secret_undeclared","message":"This step reads the secret \"STRIPE_KEY\", which the function does not declare."}]}`)

	err := DeployFlow(ordersFlow(), []byte(aFlowFile))
	if err == nil {
		t.Fatal("a refused flow was reported as deployed")
	}
	if !strings.Contains(err.Error(), `step n3: This step reads the secret "STRIPE_KEY", which the function does not declare. (secret_undeclared)`) {
		t.Errorf("the problem is not listed:\n%s", err)
	}
	if got := common.CodeOf(err); got != "DRIFT-1025" {
		t.Errorf("CodeOf reads %q, want DRIFT-1025", got)
	}
}

// A deploy that meets the platform's deploy lock is retried until it takes it,
// and goes through, as a function's does.
func TestDeployFlow_AHeldDeployLockIsWaitedFor(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			http.Error(w, "another deploy is in progress for this slice", http.StatusConflict)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	prev := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = prev })
	t.Setenv("HOME", t.TempDir())
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatal(err)
	}

	if err := DeployFlow(ordersFlow(), []byte(aFlowFile)); err != nil {
		t.Fatalf("a held lock refused the flow: %v", err)
	}
	if calls != 2 {
		t.Errorf("the platform was asked %d times, want a refusal and then the deploy", calls)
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
