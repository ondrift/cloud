package flow

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// TestMain marks the CLI's schema refresh as done before any test runs. It rides on
// the first contact with the platform, and the stub platforms here record every
// request, so without it the test that happens to run first meets one more.
func TestMain(m *testing.M) {
	common.ConsumeDriftfileSchemaRefresh()
	os.Exit(m.Run())
}

// ─── the machine ─────────────────────────────────────────────────────────────

// machine gives the test a HOME of its own that holds both formats the platform
// serves, from the committed copies, and moves into an empty project folder.
// loggedIn seeds a session.
func machine(t *testing.T, loggedIn bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DRIFT_SLICE", "")
	t.Setenv("DRIFT_TOKEN", "")
	dir := filepath.Join(home, ".drift")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"driftfile.schema.json", "flow.schema.json"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if loggedIn {
		if err := common.SaveSession("access-token", "refresh-token"); err != nil {
			t.Fatal(err)
		}
	}
	project := t.TempDir()
	t.Chdir(project)
	return project
}

// withoutFlowFormat takes the flow format off the machine.
func withoutFlowFormat(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".drift", "flow.schema.json")); err != nil {
		t.Fatal(err)
	}
}

// ─── the platform ────────────────────────────────────────────────────────────

// platform is a slice's api as far as the flow commands can tell: the functions it
// lists, the flow it serves for one, and its answers to a check and a test run.
type platform struct {
	mu    sync.Mutex
	calls []string
	// bodies is the JSON body of each request, in the order they came.
	bodies []map[string]any

	// functions are what GET /ops/atomic lists.
	functions string
	// reads answers GET /ops/atomic/flow by position, and live answers it with no
	// position.
	live       string
	liveStatus int
	reads      map[string]string
	// checkStatus/checkBody and testStatus/testBody answer the platform's check and
	// test run, in place of an answer that finds nothing wrong.
	checkStatus int
	checkBody   string
	testStatus  int
	testBody    string
	retryAfter  string
}

func (p *platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI())
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	p.bodies = append(p.bodies, body)

	reply := func(status int, text string) {
		if p.retryAfter != "" && status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", p.retryAfter)
		}
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, text)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/ops/atomic":
		reply(0, p.functions)
	case r.Method == http.MethodGet && r.URL.Path == "/ops/atomic/flow":
		if pos := r.URL.Query().Get("position"); pos != "" {
			if text, ok := p.reads[pos]; ok {
				reply(0, text)
				return
			}
			reply(http.StatusNotFound, `{"error":"flow_not_found","message":"there is no version `+pos+` back"}`)
			return
		}
		reply(p.liveStatus, p.live)
	case r.Method == http.MethodPost && r.URL.Path == "/ops/atomic/flow/validate":
		if p.checkBody == "" {
			reply(0, `{"ok":true,"problems":[],"derived":{"trigger":"http","steps":2,"format":1,"secrets":[],"env":[],"hosts":[],"links":[]}}`)
			return
		}
		reply(p.checkStatus, p.checkBody)
	case r.Method == http.MethodPost && r.URL.Path == "/ops/atomic/flow/test":
		if p.testBody == "" {
			reply(0, okRun)
			return
		}
		reply(p.testStatus, p.testBody)
	default:
		http.NotFound(w, r)
	}
}

// okRun is a dry run that went well: two steps, a reply, a log line and two writes
// held back.
const okRun = `{"ok":true,"dry":true,"ms":12,"writes":2,
 "reply":{"status":201,"headers":{"Content-Type":"application/json"},"body":{"accepted":true},"message":"","implicit":false},
 "error":null,
 "trace":[
  {"id":"n1","iter":0,"name":"A web request arrives","status":"ok","ms":1,"port":"out","note":"","warns":[]},
  {"id":"n2","iter":0,"name":"Find earlier orders","status":"ok","ms":4,"port":"out","note":"3 documents","warns":[]}],
 "logs":["order from a@b.nl"],"outputs":{}}`

// serve points the CLI at a platform for the test, logged in.
func serve(t *testing.T, p *platform) *platform {
	t.Helper()
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	prev := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = prev })
	return p
}

func (p *platform) called(prefix string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (p *platform) lastBody(t *testing.T, prefix string) map[string]any {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.calls) - 1; i >= 0; i-- {
		if strings.HasPrefix(p.calls[i], prefix) {
			return p.bodies[i]
		}
	}
	t.Fatalf("no request began %q: %v", prefix, p.calls)
	return nil
}

// ─── running a command ───────────────────────────────────────────────────────

// run executes `drift flow <args>` with stdin as given, and returns what it wrote to
// standard output and to standard error, and the error it returned.
func run(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := GetCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustContain(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("the text does not say %q:\n%s", want, got)
		}
	}
}

func mustNotContain(t *testing.T, got string, nots ...string) {
	t.Helper()
	for _, not := range nots {
		if strings.Contains(got, not) {
			t.Errorf("the text says %q:\n%s", not, got)
		}
	}
}

func oneCodeLine(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no failure, want one with %s", code)
	}
	if n := strings.Count(err.Error(), "  "+code+" · drift doctor explain "+code); n != 1 {
		t.Errorf("the failure prints %s's line %d times, want once:\n%s", code, n, err)
	}
	if got := common.CodeOf(err); got != code {
		t.Errorf("CodeOf reads %q, want %s:\n%s", got, code, err)
	}
}

// ─── flows for the tests ─────────────────────────────────────────────────────

func httpFlow(method, suffix string) string {
	return `{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"` + method + `","suffix":"` + suffix + `","who":"anyone","fields":[]}}],"edges":[]}`
}

const (
	formFlow  = `{"v":1,"nodes":[{"id":"t","type":"t.form","name":"A form is sent","cfg":{"site":"/","then":"thanks","fields":[]}}],"edges":[]}`
	queueFlow = `{"v":1,"nodes":[{"id":"t","type":"t.queue","name":"A message arrives","cfg":{"queue":"jobs"}}],"edges":[]}`
	cronFlow  = `{"v":1,"nodes":[{"id":"t","type":"t.cron","name":"On a schedule","cfg":{"cron":"30 3 * * *"}}],"edges":[]}`
)
