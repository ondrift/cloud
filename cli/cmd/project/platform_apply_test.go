package project

// What `drift plan` and `drift apply` send the platform and make of its answers,
// against a platform that says exactly what each test writes.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"
)

type scripted struct {
	mu sync.Mutex
	// answer is the plan every plan request gets.
	answer string
	// deployed is GET /ops/atomic, and sites GET /ops/canvas, which is not
	// answered when it is "".
	deployed, sites string
	// onApply answers POST /ops/slice/apply; nil starts a run.
	onApply func(w http.ResponseWriter, f *scripted)
	// run answers GET /ops/slice/apply, by how many times a run was read; "" is
	// a slice with no run.
	run func(read int) string

	plans   []platformRequest
	applies []platformRequest
	parts   map[string]string
	reads   int
	other   []string // every other request that is not a GET
}

const scriptedPlan = `{"slice":"fxevm-testnode","verdict":"differs","fingerprint":"fp-1",
 "lines":[{"mark":"~","address":"function POST /rpc","detail":"code changed"},
          {"mark":"-","address":"function GET /old","detail":"removed"},
          {"mark":" ","address":"queue txs","detail":"unchanged"}],
 "price":"€5.00 a month → €7.68 a month","restart":"no","new_cents":768,
 "removes":["function GET /old (its code is deleted)"],"data_loss":["queue old (its messages)"],
 "questions":[{"kind":"price","cents":768},{"kind":"remove","address":"function GET /old"},{"kind":"data_loss","address":"queue old"}],
 "warnings":["a warning the platform has"]}`

const succeededRun = `{"run":"run-1","fingerprint":"fp-1","state":"succeeded","version":7,
 "steps":[{"name":"shape","state":"succeeded","detail":"Resized the slice"},
          {"name":"version","state":"succeeded","detail":"Stored version 7"}]}`

func (f *scripted) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == planRoute:
		var req platformRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.plans = append(f.plans, req)
		_, _ = io.WriteString(w, f.answer)
	case r.URL.Path == applyRoute && r.Method == http.MethodPost:
		var req platformRequest
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			if err := r.ParseMultipartForm(32 << 20); err == nil {
				_ = json.Unmarshal([]byte(r.FormValue("plan")), &req)
				for name, headers := range r.MultipartForm.File {
					file, _ := headers[0].Open()
					raw, _ := io.ReadAll(file)
					f.parts[name] = string(raw)
				}
			}
		} else {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		f.applies = append(f.applies, req)
		if f.onApply != nil {
			f.onApply(w, f)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"run":"run-1","fingerprint":"fp-1","state":"running","steps":[{"name":"shape","state":"running","detail":"Bring the slice to the file's shape"}]}`)
	case r.URL.Path == applyRoute:
		body := ""
		if f.run != nil {
			body = f.run(f.reads)
		}
		f.reads++
		if body == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no such apply of this slice: only its newest is kept","code":"no_such_apply"}`)
			return
		}
		_, _ = io.WriteString(w, body)
	default:
		if r.Method != http.MethodGet {
			f.other = append(f.other, r.Method+" "+r.URL.Path)
		}
		switch r.URL.Path {
		case "/ops/atomic":
			_, _ = io.WriteString(w, f.deployed)
		case "/ops/canvas":
			if f.sites == "" {
				w.WriteHeader(http.StatusNotFound)
			}
			_, _ = io.WriteString(w, f.sites)
		case "/ops/slice/domain":
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// ranOnce is a run that is not there before the apply and succeeded after it.
func ranOnce(read int) string {
	if read == 0 {
		return ""
	}
	return succeededRun
}

// scriptedIn makes a copy of the fxevm fixture the working directory and puts f
// behind the CLI's API URL.
func scriptedIn(t *testing.T, f *scripted, edit func(string) string) {
	t.Helper()
	f.parts = map[string]string{}
	if f.answer == "" {
		f.answer = scriptedPlan
	}
	if f.deployed == "" {
		f.deployed = `[]`
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	previous := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = previous })
	t.Setenv("HOME", t.TempDir())
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatal(err)
	}
	inFixture(t, edit)

	every, look := followEvery, lostLookFor
	followEvery, lostLookFor = time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { followEvery, lostLookFor = every, look })
}

func allAgreed() applyAnswers {
	a := noAnswers()
	a.price = 768
	a.removes["function GET /old"] = true
	a.dataLoss["queue old"] = true
	return a
}

func TestPlatformPlan_PrintsTheAnswerAsThePlanDoes(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)

	out, err := planOutput(t, "--no-env-file", "--exit-code")
	if status, ok := err.(*common.ExitStatusError); !ok || status.Status != 2 {
		t.Fatalf("a plan that differs exits 2 with --exit-code: %v", err)
	}
	for _, want := range []string{
		"slice fxevm-testnode", "~ change",
		"~ function POST /rpc        code changed",
		"! a warning the platform has",
		"Price     €5.00 a month → €7.68 a month",
		"Restart   no",
		"Removes   function GET /old (its code is deleted)",
		"Data      could be lost: queue old (its messages)",
		"Apply with:  drift apply",
		`or:   drift apply --approve-price 768 --approve-remove "function GET /old" --allow-data-loss "queue old"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}
	if len(f.applies) != 0 || len(f.other) != 0 {
		t.Errorf("a plan wrote something: %d applies, %v", len(f.applies), f.other)
	}
}

// The request carries the variables the file reads and nothing else of the
// environment, the files the file names, and no value is printed.
func TestPlatformPlan_SendsOnlyWhatTheFileReads(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	t.Setenv("UNRELATED_TOKEN", "unrelated-value")

	out, err := planOutput(t, "--no-env-file")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.plans) != 1 {
		t.Fatalf("asked for the plan %d times", len(f.plans))
	}
	req := f.plans[0]
	names := make([]string, 0, len(req.Env))
	for name := range req.Env {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"EXPLORER_PASS", "RESET_KEY"}) {
		t.Errorf("the variables sent are %v, want the two the file reads", names)
	}
	for _, file := range []string{"backbone/chain.sql", "backbone/genesis.sql"} {
		if len(req.Files[file]) == 0 {
			t.Errorf("%s is named by the file and was not sent (sent %d files)", file, len(req.Files))
		}
	}
	if req.Slice != "fxevm-testnode" || len(req.Slots) != 4 || len(req.Sites) != 1 {
		t.Errorf("slice %q, %d slot digests, %d site digests", req.Slice, len(req.Slots), len(req.Sites))
	}
	for _, value := range []string{"reset-key-4321", "explorer-pass"} {
		if strings.Contains(out, value) {
			t.Errorf("the plan prints a variable's value:\n%s", out)
		}
	}
}

func TestPlatformApply_SendsWhatChangedAndPrintsEachStep(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)

	out, err := runApplyTest(t, allAgreed(), "")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(f.applies) != 1 {
		t.Fatalf("applied %d times", len(f.applies))
	}
	sent := f.applies[0]
	if sent.Fingerprint != "fp-1" {
		t.Errorf("the apply carries fingerprint %q", sent.Fingerprint)
	}
	for key := range sent.Code {
		if f.parts["code:"+key] != "built "+key {
			t.Errorf("the code of %s was not sent as built: %q", key, f.parts["code:"+key])
		}
	}
	if len(sent.Code) != 4 || f.parts["site:canvas"] == "" {
		t.Errorf("a slice with nothing deployed is sent all four slots and the site: %d codes, parts %d", len(sent.Code), len(f.parts))
	}
	for _, want := range []string{"Resized the slice", "Stored version 7", "The slice's Driftfile is now version 7."} {
		if !strings.Contains(out, want) {
			t.Errorf("apply does not say %q:\n%s", want, out)
		}
	}
	if len(f.other) != 0 {
		t.Errorf("apply wrote by itself: %v", f.other)
	}
}

// Every slot's digest is sent, the unchanged ones too, so that the version the
// platform stores knows what each function runs; only changed code is built.
func TestPlatformApply_AnUnchangedSlotSendsItsDigestAndNoCode(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)
	if _, err := planOutput(t, "--no-env-file"); err != nil {
		t.Fatal(err)
	}
	digest := f.plans[0].Slots["post:rpc"]
	if digest == "" {
		t.Fatalf("no digest for /rpc in %v", f.plans[0].Slots)
	}
	f.deployed = fmt.Sprintf(`[{"method":"post","function_name":"rpc","digest":%q}]`, digest)

	if out, err := runApplyTest(t, allAgreed(), ""); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	sent := f.applies[0]
	if len(sent.Slots) != 4 || len(sent.Code) != 3 {
		t.Errorf("%d digests and %d codes sent, want 4 and 3", len(sent.Slots), len(sent.Code))
	}
	for key := range sent.Code {
		if strings.HasSuffix(key, "rpc") {
			t.Errorf("the unchanged %s was sent", key)
		}
	}
}

// --redeploy asks for it in the plan and in the apply, and builds and sends what
// the slice already holds too.
func TestPlatformApply_RedeploySendsWhatTheSliceAlreadyHolds(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)
	if _, err := planOutput(t, "--no-env-file"); err != nil {
		t.Fatal(err)
	}
	planned := f.plans[0]
	var deployed []map[string]string
	for key, digest := range planned.Slots {
		method, name, _ := strings.Cut(deployedKeyOf(key), ":")
		deployed = append(deployed, map[string]string{"method": method, "function_name": name, "digest": digest})
	}
	raw, err := json.Marshal(deployed)
	if err != nil {
		t.Fatal(err)
	}
	f.deployed = string(raw)
	f.sites = fmt.Sprintf(`{"deployed":true,"sites":[{"slug":"default","route":"/","digest":%q}]}`, planned.Sites["canvas"])

	if out, err := runApplyTest(t, allAgreed(), ""); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(f.parts) != 0 || f.applies[0].Redeploy {
		t.Fatalf("a slice that holds everything was sent %d parts without --redeploy", len(f.parts))
	}

	f.reads = 0
	captureStdout(t, func() {
		err = runApply(applyOptions{noEnvFile: true, answers: allAgreed(), redeploy: true, out: os.Stdout, in: strings.NewReader("")})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !f.plans[len(f.plans)-1].Redeploy || !f.applies[1].Redeploy {
		t.Error("the platform was not asked to deploy everything again")
	}
	if len(f.applies[1].Code) != len(planned.Slots) || f.parts["site:canvas"] == "" {
		t.Errorf("%d codes and %d parts sent, want every slot and the site", len(f.applies[1].Code), len(f.parts))
	}
}

func TestPlatformApply_RedeployDoesNotGoWithAPlanFile(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	err := runApply(applyOptions{redeploy: true, planFile: "plan.json", answers: noAnswers(), out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "--redeploy does not go with one") {
		t.Fatalf("--redeploy with a plan file: %v", err)
	}
	if len(f.plans)+len(f.applies) != 0 {
		t.Fatal("the platform was asked")
	}
}

func TestPlatformApply_AFailedRunExitsNonZeroAndRunsNoPostHook(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "post")
	f := &scripted{run: func(read int) string {
		if read == 0 {
			return ""
		}
		return `{"run":"run-1","fingerprint":"fp-1","state":"failed","error":"the slice did not come up",
		 "steps":[{"name":"ready","state":"failed","detail":"Wait for the slice to serve","error":"the slice did not come up"}]}`
	}}
	scriptedIn(t, f, func(s string) string { return s + "\nhook \"post_deploy\" { run = \"touch " + marker + "\" }\n" })

	out, err := runApplyTest(t, allAgreed(), "")
	if err == nil || !strings.Contains(err.Error(), "the apply failed: the slice did not come up") {
		t.Fatalf("a failed run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Wait for the slice to serve") {
		t.Errorf("the failed step is not printed:\n%s", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("post_deploy ran after a failed apply")
	}
}

func TestPlatformApply_HooksRunAroundTheApplyAndAFailingOneStopsThere(t *testing.T) {
	dir := t.TempDir()
	pre, post := filepath.Join(dir, "pre"), filepath.Join(dir, "post")
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, func(s string) string {
		return s + "\nhook \"pre_deploy\" { run = \"touch " + pre + "\" }\nhook \"post_deploy\" { run = \"touch " + post + "; exit 3\" }\n"
	})
	_, err := runApplyTest(t, allAgreed(), "")
	if err == nil || !strings.Contains(err.Error(), "post_deploy hook failed") || len(f.applies) != 1 {
		t.Fatalf("a failing post_deploy after one apply: %v, %d applies", err, len(f.applies))
	}
	for _, marker := range []string{pre, post} {
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("a hook did not run: %v", err)
		}
	}

}

func TestPlatformApply_AFailingPreDeployHookAsksThePlatformNothing(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, func(s string) string { return s + "\nhook \"pre_deploy\" { run = \"exit 3\" }\n" })
	_, err := runApplyTest(t, allAgreed(), "")
	if err == nil || !strings.Contains(err.Error(), "pre_deploy hook failed") || len(f.plans)+len(f.applies) != 0 {
		t.Fatalf("a failing pre_deploy asks the platform nothing: %v, %d plans", err, len(f.plans))
	}
}

// drop cuts the connection without an answer, after the apply arrived.
func drop(w http.ResponseWriter, _ *scripted) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func TestPlatformApply_ALostAnswerIsFollowedAndSentOnce(t *testing.T) {
	f := &scripted{onApply: drop, run: ranOnce}
	scriptedIn(t, f, nil)

	out, err := runApplyTest(t, allAgreed(), "")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(f.applies) != 1 {
		t.Fatalf("sent %d times, want once", len(f.applies))
	}
	if !strings.Contains(out, "nothing is sent again") || !strings.Contains(out, "version 7") {
		t.Errorf("the run was not followed to its end:\n%s", out)
	}
}

func TestPlatformApply_ALostAnswerWithNoRunOrAnothersIsNotResent(t *testing.T) {
	for name, c := range map[string]struct {
		run  func(int) string
		want string
	}{
		"none started": {nil, "no apply of slice \"fxevm-testnode\" has started, and nothing was sent again"},
		"another's": {func(read int) string {
			if read == 0 {
				return ""
			}
			return `{"run":"run-9","fingerprint":"someone-else","state":"running"}`
		}, "cannot be told"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &scripted{onApply: drop, run: c.run}
			scriptedIn(t, f, nil)
			_, err := runApplyTest(t, allAgreed(), "")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q: %v", c.want, err)
			}
			if len(f.applies) != 1 {
				t.Fatalf("sent %d times, want once", len(f.applies))
			}
		})
	}
}

// A run that stops being readable for a moment is still followed to its end.
func TestPlatformApply_ARunThatCannotBeReadForAMomentIsStillFollowed(t *testing.T) {
	f := &scripted{run: func(read int) string {
		switch read {
		case 0:
			return ""
		case 1, 2:
			return "not json"
		}
		return succeededRun
	}}
	scriptedIn(t, f, nil)
	if out, err := runApplyTest(t, allAgreed(), ""); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
}

// A platform without the routes answers 404 for the route. It is told from a 404
// for the slice, and nothing is changed.
func TestPlatformApply_APlatformWithoutTheRoutesIsToldAndNothingChanges(t *testing.T) {
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.URL.Path != planRoute {
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}))
	t.Cleanup(srv.Close)
	f := &scripted{}
	scriptedIn(t, f, nil)
	common.APIBaseURL = srv.URL

	_, applyErr := runApplyTest(t, allAgreed(), "")
	_, planErr := planOutput(t, "--no-env-file")
	for _, err := range []error{applyErr, planErr} {
		if err == nil || !strings.Contains(err.Error(), "does not plan or apply a Driftfile yet, so nothing was changed") {
			t.Errorf("want the platform said to be too old: %v", err)
		}
	}
	if len(writes) != 0 {
		t.Errorf("something was written: %v", writes)
	}
}

func TestPlatformApply_AQuestionLeftUnansweredSendsNothing(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	a := allAgreed()
	delete(a.dataLoss, "queue old")

	_, err := runApplyTest(t, a, "")
	if err == nil || !strings.Contains(err.Error(), `--allow-data-loss "queue old"`) {
		t.Fatalf("the data loss was not asked: %v", err)
	}
	if len(f.applies) != 0 {
		t.Fatal("something was sent")
	}
}

func TestPlatformApply_ARefusedPlanAndForceSendNothing(t *testing.T) {
	f := &scripted{answer: `{"slice":"fxevm-testnode","verdict":"differs","fingerprint":"fp-1",
	 "lines":[{"mark":"!","address":"secret K","detail":"$K is not set here: apply would refuse"}],"price":"free","restart":"no"}`}
	scriptedIn(t, f, nil)

	_, err := runApplyTest(t, noAnswers(), "")
	if err == nil || !strings.Contains(err.Error(), "secret K: $K is not set here") || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("a refusing line: %v", err)
	}
	err = runApply(applyOptions{force: true, answers: noAnswers(), out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "run `drift apply --redeploy`") {
		t.Fatalf("--force: %v", err)
	}
	if len(f.applies) != 0 {
		t.Fatal("something was sent")
	}
}

func TestPlatformApply_APlanFileOfTheOldFormIsRefused(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	old := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(old, []byte(`{"version":1,"slice":"fxevm-testnode","live_sha256":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := runApplyTest(t, noAnswers(), old)
	if err == nil || !strings.Contains(err.Error(), "written by an earlier drift; run `drift plan --out` again") {
		t.Fatalf("an old plan file: %v", err)
	}
	if len(f.plans)+len(f.applies) != 0 {
		t.Fatal("the platform was asked")
	}
}

// The plan is asked for once more with the built code, and an answer that moved
// meanwhile stops the apply before anything is sent.
func TestPlatformApply_ASliceThatMovedDuringTheBuildSendsNothing(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	was := buildBackend
	t.Cleanup(func() { buildBackend = was })
	buildBackend = func(el atomic_cmd.Backend, digest string, keep atomic_cmd.SlotSink) error {
		f.mu.Lock()
		f.answer = strings.Replace(scriptedPlan, "code changed", "code changed, again", 1)
		f.mu.Unlock()
		return was(el, digest, keep)
	}
	_, err := runApplyTest(t, allAgreed(), "")
	if err == nil || !strings.Contains(err.Error(), "changed while the code was built") || len(f.applies) != 0 {
		t.Fatalf("a plan that moved: %v, %d applies", err, len(f.applies))
	}
}
