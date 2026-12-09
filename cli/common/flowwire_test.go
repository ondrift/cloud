package common

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newFlowTestServer answers every request with one status and one body.
func newFlowTestServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// flowRefusal builds the refusal a flow's route answers with: a code in `error`
// and a sentence in `message`, which is the other way round from the rest of the
// platform's routes, whose `error` is the sentence.
func flowRefusal(code, message string) []byte {
	return []byte(`{"error":"` + code + `","message":"` + message + `"}`)
}

func oneCodeLine(t *testing.T, err error, code string) {
	t.Helper()
	if n := strings.Count(err.Error(), "  "+code+" · drift doctor explain "+code); n != 1 {
		t.Errorf("the failure prints %s's line %d times, want once:\n%s", code, n, err)
	}
	if got := CodeOf(err); got != code {
		t.Errorf("CodeOf reads %q, want %s:\n%s", got, code, err)
	}
}

// A slice from before flows answers a flow with 501 and a code. The CLI says what
// that means in one plain sentence, says nothing was changed, and does not read
// as a fault of the platform's.
func TestFlowAPIError_ASliceFromBeforeFlowsIsSaidPlainly(t *testing.T) {
	err := NewFlowAPIError("deploy the function", http.StatusNotImplemented, nil,
		flowRefusal("flow_runtime_unsupported", "this slice runs a release of the platform that cannot run flows of format 1 yet. Nothing was changed."))

	for _, want := range []string{
		"Couldn't deploy the function",
		"this slice runs an older platform version",
		"flows need the next one",
		"Nothing was changed",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
	if strings.Contains(err.Error(), "having trouble") || strings.Contains(err.Error(), "That's on us") {
		t.Errorf("a slice that cannot run flows is no fault of the platform's, and the failure blames it:\n%s", err)
	}
	oneCodeLine(t, err, "DRIFT-1026")
}

// A flow with problems is refused with the list of them, each with the step it is
// about, so the person knows what to open.
func TestFlowAPIError_AFlowWithProblemsListsEachOne(t *testing.T) {
	body := []byte(`{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[
		{"node":"n3","level":"error","code":"ref_not_before","message":"Data from Find is used here, but that step does not come before this one."},
		{"node":"","level":"error","code":"trigger_missing","message":"A flow needs a step that starts it."},
		{"node":"n5","level":"warn","code":"unreachable","message":"Nothing leads to this step, so it never runs."}]}`)
	err := NewFlowAPIError("deploy the function", http.StatusUnprocessableEntity, nil, body)

	for _, want := range []string{
		"Couldn't deploy the function: the flow has problems that stop it being deployed",
		"step n3: Data from Find is used here, but that step does not come before this one. (ref_not_before)",
		"A flow needs a step that starts it. (trigger_missing)",
		"warning, step n5: Nothing leads to this step, so it never runs. (unreachable)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
	// Errors come before warnings, whatever order they were sent in.
	if strings.Index(err.Error(), "(trigger_missing)") > strings.Index(err.Error(), "(unreachable)") {
		t.Errorf("a warning is listed before an error:\n%s", err)
	}
	oneCodeLine(t, err, "DRIFT-1025")
}

// A problem about the file as a whole names no step, and a refusal that lists no
// problem says the platform's sentence alone.
func TestFlowAPIError_AProblemWithNoStepNamesNone(t *testing.T) {
	body := []byte(`{"error":"flow_invalid","message":"the flow has problems that stop it being deployed","problems":[
		{"node":"","level":"warn","code":"no_reply","message":"A path ends without a reply."}]}`)
	err := NewFlowAPIError("deploy the function", http.StatusUnprocessableEntity, nil, body)
	if want := "  - warning: A path ends without a reply. (no_reply)"; !strings.Contains(err.Error(), want) {
		t.Errorf("the failure does not say %q:\n%s", want, err)
	}

	bare := NewFlowAPIError("deploy the function", http.StatusUnprocessableEntity, nil,
		flowRefusal("flow_invalid", "the flow could not be read"))
	if want := "Couldn't deploy the function: the flow could not be read."; !strings.Contains(bare.Error(), want) {
		t.Errorf("the failure does not say %q:\n%s", want, bare)
	}
	oneCodeLine(t, bare, "DRIFT-1025")
}

// A test run past the slice's budget is a throttle, and says when to try again in
// the platform's own words.
func TestFlowAPIError_ATestRunPastTheBudgetIsAThrottle(t *testing.T) {
	header := http.Header{"Retry-After": []string{"30"}}
	err := NewFlowAPIError("test the flow", http.StatusTooManyRequests, header,
		flowRefusal("flow_test_rate_limited", "a slice may start 20 test runs a minute; try again in a moment"))

	for _, want := range []string{"a slice may start 20 test runs a minute", "try again in 30 seconds"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, err)
		}
	}
	if strings.Contains(err.Error(), "flow_test_rate_limited") {
		t.Errorf("the failure shows the platform's code word where its sentence belongs:\n%s", err)
	}
	oneCodeLine(t, err, "DRIFT-1014")
}

// The slice's own words reach the person when a test run fails on the slice, and
// are not replaced by the platform's generic apology.
func TestFlowAPIError_TheSlicesOwnWordsAreShown(t *testing.T) {
	failed := NewFlowAPIError("test the flow", http.StatusBadGateway, nil,
		flowRefusal("flow_test_failed", "the runtime stopped: out of memory"))
	if !strings.Contains(failed.Error(), "the runtime stopped: out of memory") {
		t.Errorf("a failed test run lost the slice's words:\n%s", failed)
	}
	oneCodeLine(t, failed, "DRIFT-1005")

	away := NewFlowAPIError("test the flow", http.StatusBadGateway, nil,
		flowRefusal("slice_unreachable", "the slice could not be reached; try again in a moment"))
	if !strings.Contains(away.Error(), "the slice could not be reached; try again in a moment") {
		t.Errorf("an unreachable slice lost the platform's words:\n%s", away)
	}
	oneCodeLine(t, away, "DRIFT-1012")
}

// The answers about who is asking and what is there keep the codes every other
// refusal of that status has, with the platform's sentence in place of its word.
func TestFlowAPIError_TheOrdinaryRefusalsKeepTheirCodesAndGetTheirSentences(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    []byte
		code    string
		message string
	}{
		{"a live run without the scope", http.StatusForbidden,
			[]byte(`{"error":"forbidden","message":"this token does not carry the slice:write scope, which a live test run needs"}`),
			"DRIFT-1002", "this token does not carry the slice:write scope"},
		{"a flow that is not there", http.StatusNotFound, flowRefusal("flow_not_found", "no such function"),
			"DRIFT-1003", "no such function"},
		{"a version the platform no longer holds", http.StatusGone,
			flowRefusal("flow_gone", "the platform no longer holds this version of the flow"),
			"DRIFT-1016", "the platform no longer holds this version of the flow"},
		{"a request it cannot read", http.StatusBadRequest, flowRefusal("bad_request", "name is required"),
			"DRIFT-1016", "name is required"},
		{"a flow past the size", http.StatusRequestEntityTooLarge, flowRefusal("flow_too_large", "a flow is at most 256 KiB"),
			"DRIFT-1016", "a flow is at most 256 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := NewFlowAPIError("read the flow", tc.status, nil, tc.body)
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("the failure does not say %q:\n%s", tc.message, err)
			}
			if got := CodeOf(err); got != tc.code {
				t.Errorf("CodeOf reads %q, want %s:\n%s", got, tc.code, err)
			}
		})
	}
}

// A body that is not a flow route's is read exactly as every other refusal is, so
// the one function can stand in for CheckResponse on a deploy that is code.
func TestFlowAPIError_ABodyThatIsNotAFlowRoutesIsReadAsEveryOtherIs(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusConflict, `another deploy is in progress for this slice`},
		{http.StatusBadRequest, `{"error":"name query param required"}`},
		{http.StatusTooManyRequests, `{"error":"the slice is at its function limit","action":"atomic.deploy_function","limit":5,"current":5}`},
		// A sentence in `error` beside a `message` is another route's answer, and a
		// code word is what makes one a flow route's.
		{http.StatusBadRequest, `{"error":"the request was not valid","message":"details the other route gives"}`},
		{http.StatusInternalServerError, ``},
	} {
		want := NewAPIError("deploy the function", tc.status, nil, []byte(tc.body)).Error()
		if got := NewFlowAPIError("deploy the function", tc.status, nil, []byte(tc.body)).Error(); got != want {
			t.Errorf("status %d body %q:\n got  %q\n want %q", tc.status, tc.body, got, want)
		}
	}
}

// An answer that is a success is handed back whole.
func TestFlowAPIError_CheckFlowResponseHandsBackASuccess(t *testing.T) {
	srv := newFlowTestServer(t, http.StatusOK, `{"ok":true}`)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, cerr := CheckFlowResponse(resp, "check the flow")
	if cerr != nil || string(body) != `{"ok":true}` {
		t.Errorf("CheckFlowResponse = %q, %v; want the body and no error", body, cerr)
	}
}

// And one that is a refusal comes back as the failure the helper builds.
func TestFlowAPIError_CheckFlowResponseReadsARefusalAsAFlowRoutesOwn(t *testing.T) {
	srv := newFlowTestServer(t, http.StatusNotImplemented,
		`{"error":"flow_runtime_unsupported","message":"the slice cannot run flows"}`)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, cerr := CheckFlowResponse(resp, "test the flow")
	if cerr == nil {
		t.Fatal("a 501 was taken for a success")
	}
	oneCodeLine(t, cerr, "DRIFT-1026")
}
