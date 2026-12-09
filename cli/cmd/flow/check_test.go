package flow

import (
	"net/http"
	"path/filepath"
	"testing"
)

// A flow with a mistake in its shape is refused on this machine, with the place of
// the mistake, and the platform is not asked: it could only say it in other words.
func TestCheck_AMistakeInTheShapeIsNamedByItsPlaceAndNothingIsAsked(t *testing.T) {
	dir := machine(t, true)
	p := serve(t, &platform{})
	write(t, filepath.Join(dir, "x.flow.json"),
		`{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","sufix":"","who":"anyone","fields":[]}}],"edges":[]}`)

	out, _, err := run(t, "", "check", "x.flow.json")
	oneCodeLine(t, err, "DRIFT-1025")
	mustContain(t, err.Error(), "x.flow.json is not a valid flow", "nodes[0].cfg", `(step t, "A web request arrives")`, "sufix")
	if out != "" {
		t.Errorf("a refused file printed %q on standard output", out)
	}
	if n := p.called("POST /ops/atomic/flow/validate"); n != 0 {
		t.Errorf("the platform was asked about a file whose shape is wrong (%d times)", n)
	}
}

// Every mistake is said at once, so a file is fixed in one pass.
func TestCheck_EveryMistakeIsSaidAtOnce(t *testing.T) {
	dir := machine(t, false)
	write(t, filepath.Join(dir, "x.flow.json"),
		`{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A","cfg":{"method":"POST","sufix":"","who":"anyone","fields":[]}},{"id":"w","type":"x.wait","name":"Wait","cfg":{"nn":1}}],"edges":[]}`)
	_, _, err := run(t, "", "check", "x.flow.json")
	if err == nil {
		t.Fatal("a file with two mistakes was accepted")
	}
	mustContain(t, err.Error(), "nodes[0].cfg", "nodes[1].cfg")
}

// A file that is not JSON, or is not there, is said in plain words.
func TestCheck_ABrokenFileIsSaidPlainly(t *testing.T) {
	dir := machine(t, false)
	write(t, filepath.Join(dir, "x.flow.json"), `{"v":1,`)
	_, _, err := run(t, "", "check", "x.flow.json")
	if err == nil {
		t.Fatal("a file that is not JSON was accepted")
	}
	mustContain(t, err.Error(), "not valid JSON")

	_, _, err = run(t, "", "check", "missing.flow.json")
	if err == nil {
		t.Fatal("a file that is not there was accepted")
	}
	mustContain(t, err.Error(), "read missing.flow.json")
}

// A valid file, checked by someone who is not logged in, is checked on this
// machine, and the line says that the platform's own check was not made.
func TestCheck_NotLoggedInTheShapeIsAllThatIsChecked(t *testing.T) {
	dir := machine(t, false)
	write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

	out, _, err := run(t, "", "check", "x.flow.json")
	if err != nil {
		t.Fatalf("a valid file was refused: %v", err)
	}
	mustContain(t, out, "x.flow.json has the shape of a flow", "The platform's own check was not made", "you are not logged in")
	mustNotContain(t, out, "is a valid flow")
}

// Logged in, the platform is asked, and what it makes of the flow is said: how it
// is started, and what the function that names it has to declare.
func TestCheck_LoggedInThePlatformIsAskedAndSaysWhatTheFlowMakes(t *testing.T) {
	dir := machine(t, true)
	p := serve(t, &platform{checkBody: `{"ok":true,"problems":[],"derived":{"trigger":"http","steps":7,"format":1,"secrets":["STRIPE_KEY"],"env":["REGION"],"hosts":["api.example.com"],"links":["accounts"]}}`})
	write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

	out, _, err := run(t, "", "check", "x.flow.json")
	if err != nil {
		t.Fatalf("a valid flow was refused: %v", err)
	}
	mustContain(t, out,
		"x.flow.json is a valid flow of 7 steps, started by a web request",
		"reads the secret STRIPE_KEY: the function declares them in its secrets",
		"reads the variable REGION",
		"calls api.example.com",
		"calls the slice accounts")
	body := p.lastBody(t, "POST /ops/atomic/flow/validate")
	for _, key := range []string{"name", "method", "secrets", "env", "known"} {
		if _, there := body[key]; there {
			t.Errorf("a check of a file that no function names sent %q", key)
		}
	}
}

// A flow the platform finds errors in fails the check, with each problem, and a
// warning is said and does not.
func TestCheck_AnErrorThePlatformFindsFailsTheCheckAndAWarningDoesNot(t *testing.T) {
	dir := machine(t, true)
	serve(t, &platform{checkStatus: http.StatusOK, checkBody: `{"ok":false,"problems":[
		{"node":"n3","level":"error","code":"ref_not_before","message":"Data from Find is used here, but that step does not come before this one."},
		{"node":"n5","level":"warn","code":"unreachable","message":"Nothing leads to this step, so it never runs."}],"derived":null}`})
	write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

	out, _, err := run(t, "", "check", "x.flow.json")
	oneCodeLine(t, err, "DRIFT-1025")
	mustContain(t, err.Error(), "x.flow.json cannot be deployed", "1 error")
	mustContain(t, out,
		"step n3: Data from Find is used here, but that step does not come before this one. (ref_not_before)",
		"warning, step n5: Nothing leads to this step, so it never runs. (unreachable)")

	// Only the warning: it is said, and the file passes.
	serve(t, &platform{checkBody: `{"ok":true,"problems":[{"node":"n5","level":"warn","code":"unreachable","message":"Nothing leads to this step, so it never runs."}],"derived":null}`})
	out, _, err = run(t, "", "check", "x.flow.json")
	if err != nil {
		t.Fatalf("a flow with a warning was refused: %v", err)
	}
	mustContain(t, out, "warning, step n5: Nothing leads to this step", "x.flow.json is a valid flow")
}

// A platform that does not answer leaves the shape checked, and says so, and is no
// failure of the file.
func TestCheck_APlatformThatCannotAnswerLeavesTheShapeCheckedAndSaysSo(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"a platform from before flows": {http.StatusNotFound, `{"error":"not found"}`, "not found"},
		"a slice from before flows":    {http.StatusNotImplemented, `{"error":"flow_runtime_unsupported","message":"x"}`, "flows need the next one"},
		"a platform that fails":        {http.StatusInternalServerError, ``, "the platform"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := machine(t, true)
			serve(t, &platform{checkStatus: tc.status, checkBody: tc.body + " "})
			write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

			out, _, err := run(t, "", "check", "x.flow.json")
			if err != nil {
				t.Fatalf("a file that is valid was refused because the platform could not say so: %v", err)
			}
			mustContain(t, out, "has the shape of a flow", "The platform's own check was not made", tc.want)
			mustNotContain(t, out, "is a valid flow")
		})
	}
}

// A machine that has not met a platform that serves flows has no format to check
// against. Logged in, the platform's check says whether the file is a flow; not
// logged in, nothing has checked it and the command says that.
func TestCheck_AMachineWithNoFlowFormatIsOnlyAsGoodAsThePlatform(t *testing.T) {
	t.Run("not logged in: nothing has checked the file", func(t *testing.T) {
		dir := machine(t, false)
		withoutFlowFormat(t)
		write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

		out, _, err := run(t, "", "check", "x.flow.json")
		oneCodeLine(t, err, "DRIFT-1024")
		mustNotContain(t, out, "valid", "shape of a flow")
	})

	t.Run("logged in: the platform checks it after all", func(t *testing.T) {
		dir := machine(t, true)
		withoutFlowFormat(t)
		serve(t, &platform{})
		write(t, filepath.Join(dir, "x.flow.json"), httpFlow("POST", ""))

		out, _, err := run(t, "", "check", "x.flow.json")
		if err != nil {
			t.Fatalf("a flow the platform accepts was refused for want of the format on this machine: %v", err)
		}
		mustContain(t, out, "x.flow.json is a valid flow")
	})
}
