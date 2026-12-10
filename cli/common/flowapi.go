package common

// flowapi.go — the client of the platform's flow routes: ask whether a flow could
// be deployed, run one once, and read one back.
//
// The CLI holds no typed mirror of the flow format. What it sends is the file as
// the person wrote it, and what it reads back it shows. The shapes here are the
// routes' own envelopes: the declaration of the function a flow is judged as, and
// the answers of the platform.
//
//	POST /ops/atomic/flow/validate   is this flow deployable, and what does it make
//	POST /ops/atomic/flow/test       run it once, dry or live
//	GET  /ops/atomic/flow            the flow a function runs, or an older version of it
//
// Every refusal is read by CheckFlowResponse (flowwire.go), so the platform's own
// sentence reaches the person and the codes a client acts on have words of their own.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// FlowKnown is what a slice holds, so that a flow can be warned about a name it
// uses that the slice does not hold. A list that is left nil is a check the platform
// skips, and one that is empty is a check it makes.
type FlowKnown struct {
	Queues      []string `json:"queues"`
	Collections []string `json:"collections"`
	Buckets     []string `json:"buckets"`
	Databases   []string `json:"databases"`
}

// FlowDeclaration is the function a flow is checked or tested as: its identity and
// what its entry in the Driftfile declares. Every field is optional, and the
// platform skips the check that needs one that is left out.
type FlowDeclaration struct {
	// Name is the route without its leading slash, or the queue's name, and Method
	// the function's method or "queue".
	Name, Method string
	// Declared says that Secrets and Env are the function's whole declaration, so an
	// empty list is a function that declares none, and a flow that reads a secret is
	// then refused. Left false, they are not sent, and the platform judges the flow
	// against the function it already runs, if there is one.
	Declared bool
	Secrets  []string
	Env      map[string]string
	// Cron, PollMS and MaxRetry are the entry's own schedule and queue tuning.
	Cron     string
	PollMS   int
	MaxRetry int
	Known    *FlowKnown
}

// body writes the declaration into the fields of a request that carries a flow.
func (d *FlowDeclaration) body(fields map[string]any) {
	if d == nil {
		return
	}
	if d.Name != "" {
		fields["name"] = d.Name
	}
	if d.Method != "" {
		fields["method"] = strings.ToLower(d.Method)
	}
	if d.Declared {
		secrets := d.Secrets
		if secrets == nil {
			secrets = []string{}
		}
		env := d.Env
		if env == nil {
			env = map[string]string{}
		}
		fields["secrets"], fields["env"] = secrets, env
	}
	if d.Cron != "" {
		fields["cron"] = d.Cron
	}
	if d.PollMS > 0 {
		fields["poll_ms"] = d.PollMS
	}
	if d.MaxRetry > 0 {
		fields["max_retry"] = d.MaxRetry
	}
	if d.Known != nil {
		known := *d.Known
		for _, list := range []*[]string{&known.Queues, &known.Collections, &known.Buckets, &known.Databases} {
			if *list == nil {
				*list = []string{}
			}
		}
		fields["known"] = known
	}
}

// postFlow sends one request that carries a flow and returns the answer's body.
func postFlow(path, op string, fields map[string]any) ([]byte, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("Couldn't %s: the request cannot be written (%w)", op, err)
	}
	resp, err := DoJSONRequest(http.MethodPost, APIBaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, TransportError(op, err)
	}
	defer resp.Body.Close()
	return CheckFlowResponse(resp, op)
}

// FlowDerived is what the platform says the flow makes of the function it serves:
// how it is started, what it reads, who it calls and how many steps it has.
type FlowDerived struct {
	Trigger string   `json:"trigger"`
	Route   string   `json:"route"`
	Suffix  string   `json:"suffix"`
	Method  string   `json:"method"`
	Auth    string   `json:"auth"`
	Secrets []string `json:"secrets"`
	Env     []string `json:"env"`
	Hosts   []string `json:"hosts"`
	Links   []string `json:"links"`
	Steps   int      `json:"steps"`
	Format  int      `json:"format"`
}

// FlowCheck is the platform's answer to whether a flow could be deployed. A flow
// with errors is an answer like any other, and OK says whether it could be.
type FlowCheck struct {
	OK       bool          `json:"ok"`
	Problems []FlowProblem `json:"problems"`
	Derived  *FlowDerived  `json:"derived"`
}

// Errors and Warnings split the problems by whether they refuse a deploy.
func (c *FlowCheck) Errors() []FlowProblem   { return c.byLevel(true) }
func (c *FlowCheck) Warnings() []FlowProblem { return c.byLevel(false) }

func (c *FlowCheck) byLevel(errors bool) []FlowProblem {
	var out []FlowProblem
	for _, p := range c.Problems {
		if p.IsError() == errors {
			out = append(out, p)
		}
	}
	return out
}

// CheckFlowOnPlatform asks the platform whether a flow could be deployed as the
// function decl describes (nil: as no function in particular), and deploys nothing.
func CheckFlowOnPlatform(flow []byte, decl *FlowDeclaration) (*FlowCheck, error) {
	fields := map[string]any{"flow": json.RawMessage(flow)}
	decl.body(fields)
	body, err := postFlow("/ops/atomic/flow/validate", "check the flow", fields)
	if err != nil {
		return nil, err
	}
	var out FlowCheck
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("Couldn't check the flow: the platform sent a reply this CLI cannot read (%w)", err)
	}
	return &out, nil
}

// FlowTraceEntry is one step of a test run, in the order the steps ran.
type FlowTraceEntry struct {
	ID     string   `json:"id"`
	Iter   int      `json:"iter"`
	Name   string   `json:"name"`
	Status string   `json:"status"`
	MS     int      `json:"ms"`
	Port   string   `json:"port"`
	Note   string   `json:"note"`
	Warns  []string `json:"warns"`
}

// FlowReply is what the flow answered its caller with.
type FlowReply struct {
	Status   int             `json:"status"`
	Headers  map[string]any  `json:"headers"`
	Body     json.RawMessage `json:"body"`
	Message  string          `json:"message"`
	Implicit bool            `json:"implicit"`
}

// FlowTestResult is a test run: how it went, the reply, every step that ran, and
// what the flow wrote to its log.
type FlowTestResult struct {
	OK     bool      `json:"ok"`
	Dry    bool      `json:"dry"`
	MS     int       `json:"ms"`
	Writes int       `json:"writes"`
	Reply  FlowReply `json:"reply"`
	Error  *struct {
		Node    string `json:"node"`
		Message string `json:"message"`
	} `json:"error"`
	Trace []FlowTraceEntry `json:"trace"`
	Logs  []string         `json:"logs"`
}

// RunFlowTest runs a flow once on the slice's runtime. A dry run reads the slice's
// real data and writes nothing; a live run writes. input is what starts the run, as
// the trigger step's own output is shaped, and nil starts it with nothing.
func RunFlowTest(flow []byte, decl *FlowDeclaration, input json.RawMessage, live bool) (*FlowTestResult, error) {
	fields := map[string]any{"flow": json.RawMessage(flow), "mode": "dry"}
	if live {
		fields["mode"] = "live"
	}
	if len(bytes.TrimSpace(input)) > 0 {
		fields["input"] = input
	}
	decl.body(fields)
	body, err := postFlow("/ops/atomic/flow/test", "test the flow", fields)
	if err != nil {
		return nil, err
	}
	var out FlowTestResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("Couldn't test the flow: the platform sent a reply this CLI cannot read (%w)", err)
	}
	return &out, nil
}

// FlowRead is a flow read back from the platform, with where it stands.
type FlowRead struct {
	// Flow is the flow file as deployed.
	Flow json.RawMessage `json:"flow"`
	// Rev is the digest of the file's exact bytes, and Version counts the
	// function's flow deploys from 1.
	Rev     string `json:"rev"`
	Version int    `json:"version"`
	// Position is how many deploys back this is: 0 is the live one.
	Position   int    `json:"position"`
	DeployedAt string `json:"deployed_at"`
	Note       string `json:"note"`
	Runtime    struct {
		Format int `json:"format"`
	} `json:"runtime"`
}

// ReadFlowFromPlatform reads the flow a function runs: the live version when
// position is 0, and the one that many deploys back otherwise.
func ReadFlowFromPlatform(name, method string, position int) (*FlowRead, error) {
	q := url.Values{"name": {name}, "method": {strings.ToLower(method)}}
	if position > 0 {
		q.Set("position", strconv.Itoa(position))
	}
	resp, err := DoRequest(http.MethodGet, APIBaseURL+"/ops/atomic/flow?"+q.Encode(), nil)
	if err != nil {
		return nil, TransportError("read the flow", err)
	}
	defer resp.Body.Close()
	body, err := CheckFlowResponse(resp, "read the flow")
	if err != nil {
		return nil, err
	}
	var out FlowRead
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("Couldn't read the flow: the platform sent a reply this CLI cannot read (%w)", err)
	}
	return &out, nil
}
