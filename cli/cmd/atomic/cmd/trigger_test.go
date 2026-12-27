package atomic_cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// A trigger is declared in the Driftfile, so nothing under `drift atomic trigger`
// registers one. `list`, `run` and `unregister` act on what is there: the last
// removes a trigger the file no longer declares, which the Driftfile has no way
// to say.
func TestTriggerHasNoRegisterVerb(t *testing.T) {
	var names []string
	for _, c := range Trigger().Commands() {
		names = append(names, c.Name())
	}
	if got := strings.Join(names, ","); got != "list,run,unregister" {
		t.Errorf("`drift atomic trigger` has subcommands %q, want list,run,unregister", got)
	}
}

// runTrigger runs `drift atomic trigger <args>` and gives what it printed.
func runTrigger(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := Trigger()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	cmd.SilenceErrors = true
	err := cmd.Execute()
	return out.String(), err
}

// lineOf is the printed line that starts with name.
func lineOf(t *testing.T, out, name string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, name+" ") {
			return line
		}
	}
	t.Fatalf("no line for %q in:\n%s", name, out)
	return ""
}

func TestTriggerListSaysWhenEachScheduleRanAndRunsNext(t *testing.T) {
	withAPI(t, 200, `[
		{"name":"nightly","type":"schedule","schedule":"0 3 * * *","next_run":"2026-12-28T03:00:00Z",
		 "last_run":{"at":"2026-12-27T03:00:04Z","outcome":"ok","status":200}},
		{"name":"hourly","type":"schedule","schedule":"0 * * * *","next_run":"2026-12-27T11:00:00Z",
		 "last_run":{"at":"2026-12-27T10:00:00Z","outcome":"failed","status":500,"reason":"function returned 500"}},
		{"name":"fresh","type":"schedule","schedule":"30 4 * * *","next_run":"2026-12-28T04:30:00Z"},
		{"name":"mail","type":"queue","source":"outbox"}
	]`)

	out, err := runTrigger(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"nightly": {"ok, 2026-12-27 03:00:04 UTC", "2026-12-28 03:00 UTC"},
		"hourly":  {"failed, 2026-12-27 10:00:00 UTC", "2026-12-27 11:00 UTC"},
		"fresh":   {"none known since the slice last started", "2026-12-28 04:30 UTC"},
		"mail":    {"outbox"},
	} {
		line := lineOf(t, out, name)
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("the line of %s lacks %q: %s", name, w, line)
			}
		}
	}
	if !strings.Contains(out, "hourly failed its last run: function returned 500\n") {
		t.Errorf("the reason of the failed run is missing:\n%s", out)
	}
	if line := lineOf(t, out, "mail"); strings.Contains(line, "none known") {
		t.Errorf("a queue trigger has no runs to speak of: %s", line)
	}
	if strings.Contains(out, "never") {
		t.Errorf("a schedule with no last run is not said never to have run:\n%s", out)
	}
}

// A platform that keeps no runs gets the table it always had.
func TestTriggerListWithoutRunsIsTheThreeColumns(t *testing.T) {
	withAPI(t, 200, `[{"name":"nightly","type":"schedule","schedule":"0 3 * * *"}]`)

	out, err := runTrigger(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	want := "NAME                              TYPE        SOURCE / SCHEDULE\n" +
		"--------------------------------  ----------  ------------------\n" +
		"nightly                           schedule    0 3 * * *\n"
	if out != want {
		t.Errorf("got:\n%q\nwant:\n%q", out, want)
	}
}

func TestTriggerRunStartsTheSchedule(t *testing.T) {
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, string(b)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"name":"nightly","started_at":"2026-12-27T10:19:05Z"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	if err := common.SaveSession("test-token", "test-refresh"); err != nil {
		t.Fatalf("seeding the session: %v", err)
	}
	prev := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = prev })

	out, err := runTrigger(t, "run", "nightly")
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/ops/trigger/run" || body != `{"name":"nightly"}` {
		t.Errorf("sent %s %s %s", method, path, body)
	}
	for _, w := range []string{`"nightly" started at 2026-12-27 10:19:05 UTC`, "drift atomic trigger list"} {
		if !strings.Contains(out, w) {
			t.Errorf("the answer lacks %q: %s", w, out)
		}
	}
}

func TestTriggerRunSaysWhyItWasRefused(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   []string
	}{
		{404, "trigger not found\n", []string{"trigger not found", `"nightly"`, "drift atomic trigger list"}},
		{400, "only a schedule can be run now\n", []string{"only a schedule can be run now", "is not run by a clock"}},
		{404, "not found\n", []string{"cannot run a schedule on demand yet"}},
	} {
		withAPI(t, c.status, c.body)
		out, err := runTrigger(t, "run", "nightly")
		if err == nil {
			t.Fatalf("%d %q: no error, printed %q", c.status, c.body, out)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%d %q: the error lacks %q: %v", c.status, c.body, w, err)
			}
		}
	}
}
