package flow

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const showFunctions = `[
 {"function_name":"orders","method":"post","digest":"d","kind":"flow","flow":{"steps":2,"format":1,"version":3}},
 {"function_name":"jobs","method":"queue","digest":"e","kind":"flow","flow":{"steps":1,"format":1,"version":1}},
 {"function_name":"rpc","method":"post","digest":"f"}]`

func flowRead(version, position int, rev, note string) string {
	return `{"flow":{"v":1,"nodes":[{"id":"t","type":"t.http","name":"A web request arrives","cfg":{"method":"POST","suffix":"","who":"anyone","fields":[]}}],"edges":[]},` +
		`"rev":"` + rev + `","version":` + itoa(version) + `,"position":` + itoa(position) + `,"deployed_at":"2026-12-01T10:00:00Z","note":"` + note + `","runtime":{"format":1}}`
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// The flow is printed on standard output and nothing else is, so it can be
// redirected into a file; where it stands is said on standard error.
func TestShow_PrintsTheFlowOnStandardOutputAndWhereItStandsOnStandardError(t *testing.T) {
	machine(t, true)
	p := serve(t, &platform{functions: showFunctions, live: flowRead(3, 0, "sha256:ab12", "first cut")})

	out, info, err := run(t, "", "show", "orders")
	if err != nil {
		t.Fatalf("drift flow show: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("standard output is not the flow alone: %v\n%s", err, out)
	}
	if doc["v"] != float64(1) || !strings.HasSuffix(out, "}\n") || !strings.Contains(out, "\n  \"nodes\"") {
		t.Errorf("the flow is not indented JSON:\n%s", out)
	}
	mustContain(t, info, "POST /orders: version 3 (live), revision sha256:ab12", "deployed 2026-12-01T10:00:00Z", `"first cut"`)

	if got := p.lastBody(t, "GET /ops/atomic/flow"); got != nil {
		t.Errorf("a read carries a body: %v", got)
	}
	mustContain(t, strings.Join(p.calls, "\n"), "GET /ops/atomic/flow?method=post&name=orders")
}

// A queue's flow is read by the queue's name, as the function is deployed.
func TestShow_AQueueFlowIsReadByItsQueue(t *testing.T) {
	machine(t, true)
	p := serve(t, &platform{functions: showFunctions, live: flowRead(1, 0, "sha256:cd", "")})
	if _, _, err := run(t, "", "show", "QUEUE jobs"); err != nil {
		t.Fatal(err)
	}
	mustContain(t, strings.Join(p.calls, "\n"), "GET /ops/atomic/flow?method=queue&name=jobs")
}

// --version names a version by the number the live one is printed with, and the
// platform is asked how many deploys back that is.
func TestShow_AnEarlierVersionIsAskedForByItsNumber(t *testing.T) {
	machine(t, true)
	p := serve(t, &platform{
		functions: showFunctions,
		live:      flowRead(3, 0, "sha256:live", ""),
		reads:     map[string]string{"1": flowRead(2, 1, "sha256:two", "an earlier one"), "2": flowRead(1, 2, "sha256:one", "")},
	})

	_, info, err := run(t, "", "show", "orders", "--version", "1")
	if err != nil {
		t.Fatalf("drift flow show --version 1: %v", err)
	}
	mustContain(t, info, "version 1 (2 back from the live one), revision sha256:one")
	mustContain(t, strings.Join(p.calls, "\n"), "position=2")

	// The live version by its number is the live read.
	calls := len(p.calls)
	if _, _, err := run(t, "", "show", "orders", "--version", "3"); err != nil {
		t.Fatal(err)
	}
	for _, c := range p.calls[calls:] {
		if strings.Contains(c, "position") {
			t.Errorf("the live version was asked for by position: %q", c)
		}
	}
}

func TestShow_AVersionThatIsNotThereIsSaid(t *testing.T) {
	machine(t, true)
	serve(t, &platform{functions: showFunctions, live: flowRead(3, 0, "sha256:live", ""), reads: map[string]string{"1": flowRead(7, 1, "sha256:x", "")}})

	_, _, err := run(t, "", "show", "orders", "--version", "9")
	if err == nil || !strings.Contains(err.Error(), "versions 1 to 3: there is no version 9") {
		t.Errorf("a version past the live one was read: %v", err)
	}
	_, _, err = run(t, "", "show", "orders", "--version", "0")
	if err == nil || !strings.Contains(err.Error(), "--version is a number from 1") {
		t.Errorf("--version 0 was read: %v", err)
	}
	// The platform answers a different version than the one asked: it is not shown
	// as that one.
	_, _, err = run(t, "", "show", "orders", "--version", "2")
	if err == nil || !strings.Contains(err.Error(), "holds no version 2") {
		t.Errorf("a version that is not the one asked for was shown as it: %v", err)
	}
}

// A function that is code, or is not deployed, is said so, and a version the
// platform does not hold is said in its words.
func TestShow_WhatCannotBeShownIsSaid(t *testing.T) {
	machine(t, true)
	p := serve(t, &platform{functions: showFunctions})

	_, _, err := run(t, "", "show", "rpc")
	if err == nil || !strings.Contains(err.Error(), "rpc is a function of code") {
		t.Errorf("a function of code was shown as a flow: %v", err)
	}
	_, _, err = run(t, "", "show", "nothing")
	if err == nil || !strings.Contains(err.Error(), `no flow named "nothing" on this slice. The flows are: post:orders, queue:jobs`) {
		t.Errorf("a function that is not there was shown: %v", err)
	}
	if p.called("GET /ops/atomic/flow") != 0 {
		t.Error("the platform was asked to read a flow of a function that is not one")
	}
}

// A flow the platform cannot give back says why in the platform's words, with the
// code its status has.
func TestShow_AnAnswerThePlatformRefusesIsSaidInItsWords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
		code   string
	}{
		{"a version it no longer holds", http.StatusGone,
			`{"error":"flow_gone","message":"the platform no longer holds this version of the flow"}`,
			"the platform no longer holds this version of the flow", "DRIFT-1016"},
		{"a function that has no flow", http.StatusNotFound,
			`{"error":"flow_not_found","message":"this version of the function is code, not a flow"}`,
			"this version of the function is code, not a flow", "DRIFT-1003"},
		{"a store that cannot be read", http.StatusServiceUnavailable,
			`{"error":"artifact_store_unavailable","message":"the platform could not read the flow just now; try again"}`,
			"the platform could not read the flow just now; try again", "DRIFT-1012"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machine(t, true)
			serve(t, &platform{functions: showFunctions, liveStatus: tc.status, live: tc.body})
			_, _, err := run(t, "", "show", "orders")
			if err == nil {
				t.Fatal("a refusal was shown as a flow")
			}
			mustContain(t, err.Error(), tc.want)
			mustNotContain(t, err.Error(), "flow_gone", "flow_not_found", "artifact_store_unavailable")
			oneCodeLine(t, err, tc.code)
		})
	}
}
