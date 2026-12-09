package common

// flowwire.go — reading the platform's answers to the routes that take and give
// flows.
//
// Every other route of the platform words a refusal as {"error": "<sentence>"}. The
// routes of a flow (`/ops/atomic/flow`, `.../validate`, `.../test`, and the deploy
// of a flow) word it the other way round: {"error": "<code>", "message":
// "<sentence>"}, with a list of `problems` when the flow itself is what is wrong.
// Read through CheckResponse, the code word would stand where the sentence
// belongs, so those answers are read here, and the status-driven failures every
// other refusal has (a 403, a 404, a throttle) are built from the sentence.
//
// What the CLI says about a code a client acts on is written here, once: a slice
// that cannot run flows, a flow with problems, and a test run that failed on the
// slice, whose own words are the person's to read.

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// The codes of the failures of a flow. Each is registered in errorcodes.json.
const (
	// CodeNoFlowSchema is the refusal to check a flow file on a machine that has
	// never fetched the flow format.
	CodeNoFlowSchema = "DRIFT-1024"
	// CodeFlowInvalid is a flow file with problems, from this machine's check or
	// the platform's.
	CodeFlowInvalid = "DRIFT-1025"
	// CodeFlowRuntimeUnsupported is a slice that runs a platform version from
	// before flows.
	CodeFlowRuntimeUnsupported = "DRIFT-1026"
)

// FlowProblem is one thing the platform found wrong with a flow, or doubtful about
// it. Level is "error", which refuses a deploy, or "warn". Code is a stable word a
// program keys on, and Message the sentence a person reads.
type FlowProblem struct {
	// Node is the id of the step the problem is about, or empty for the file.
	Node    string `json:"node"`
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// IsError reports whether the problem refuses a deploy.
func (p FlowProblem) IsError() bool { return p.Level == "error" }

// FormatFlowProblems lists problems one to a line, each led by two spaces and a
// dash, errors before warnings and each group in the order the platform sent it.
func FormatFlowProblems(problems []FlowProblem) string {
	ordered := append([]FlowProblem(nil), problems...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].IsError() && !ordered[j].IsError() })
	lines := make([]string, 0, len(ordered))
	for _, p := range ordered {
		lines = append(lines, "  - "+DescribeFlowProblem(p))
	}
	return strings.Join(lines, "\n")
}

// DescribeFlowProblem is one problem as a sentence: the step it is about, what is
// wrong, and the code a program keys on. A warning says so first.
func DescribeFlowProblem(p FlowProblem) string {
	var lead string
	switch {
	case !p.IsError() && p.Node != "":
		lead = "warning, step " + p.Node + ": "
	case !p.IsError():
		lead = "warning: "
	case p.Node != "":
		lead = "step " + p.Node + ": "
	}
	return lead + strings.TrimSpace(p.Message) + " (" + p.Code + ")"
}

// flowRuntimeUnsupportedSentence is what a slice that cannot run flows is told in:
// plain, and ending on the one fact that matters to someone about to retry.
const flowRuntimeUnsupportedSentence = "this slice runs an older platform version, and flows need the next one. Nothing was changed."

// flowBody is what a flow route's refusal carries.
type flowBody struct {
	Error    string        `json:"error"`
	Message  string        `json:"message"`
	Problems []FlowProblem `json:"problems"`
}

// flowCodeShape is what a code word looks like: lower case words joined by
// underscores. A sentence is not one, which is how an answer of the platform's
// other routes is told from a flow route's.
var flowCodeShape = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// parseFlowBody reads a refusal worded the flow routes' way. It reports false for
// any other body, so the caller reads it as it reads every other refusal.
func parseFlowBody(body []byte) (flowBody, bool) {
	var b flowBody
	if json.Unmarshal(body, &b) != nil || !flowCodeShape.MatchString(b.Error) || strings.TrimSpace(b.Message) == "" {
		return flowBody{}, false
	}
	return b, true
}

// CheckFlowResponse is CheckResponse for the routes that take and give flows: on a
// 2xx it returns the whole body, and on anything else the failure NewFlowAPIError
// builds. The caller closes the body.
func CheckFlowResponse(resp *http.Response, op string) ([]byte, error) {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, Failf("DRIFT-1020", "Couldn't %s: failed to read response body (%w)", op, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, nil
	}
	return nil, NewFlowAPIError(op, resp.StatusCode, resp.Header, body)
}

// NewFlowAPIError builds the failure for a response that is not 2xx from a route
// that takes or gives flows.
//
// A refusal worded the flow routes' way is read for its code. The three a client
// acts on are said in the CLI's words, with the failure code that explains them,
// and the slice's own words are passed on where the slice is what failed. Every
// other code is a refusal like any other of its status, with the platform's
// sentence where its word was, so a 403 is DRIFT-1002 and a throttle says when to
// try again. A body that is not a flow route's is read exactly as NewAPIError
// reads it.
func NewFlowAPIError(op string, status int, header http.Header, body []byte) error {
	b, ok := parseFlowBody(body)
	if !ok {
		return NewAPIError(op, status, header, body)
	}
	message := strings.TrimSpace(b.Message)
	switch b.Error {
	case "flow_runtime_unsupported":
		return Failf(CodeFlowRuntimeUnsupported, "Couldn't %s: %s", op, flowRuntimeUnsupportedSentence)
	case "flow_invalid":
		if len(b.Problems) == 0 {
			return Failf(CodeFlowInvalid, "Couldn't %s: %s.", op, strings.TrimSuffix(message, "."))
		}
		return Failf(CodeFlowInvalid, "Couldn't %s: %s:\n%s", op, strings.TrimSuffix(message, "."), FormatFlowProblems(b.Problems))
	case "slice_unreachable":
		return Failf("DRIFT-1012", "Couldn't %s: %s.", op, strings.TrimSuffix(message, "."))
	case "flow_test_failed":
		return Failf("DRIFT-1005", "Couldn't %s: the slice could not run it: %s.", op, strings.TrimSuffix(message, "."))
	}
	sentence, err := json.Marshal(map[string]string{"error": message})
	if err != nil {
		return NewAPIError(op, status, header, body)
	}
	return NewAPIError(op, status, header, sentence)
}
