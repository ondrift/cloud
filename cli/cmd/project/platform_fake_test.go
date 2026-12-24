package project

// The platform's plan and apply routes, stood in for.
//
// The fake makes a plan the way the platform does from what a stub serves: it
// compiles the Driftfile in the working directory and compares it with the reads
// the test's handler answers. So a test says what the slice holds, and asserts
// what `drift plan` prints of the answer.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
)

// deployInto is what the fake platform's run does with the applied file. A test
// replaces it to see that a run happened.
var deployInto = func(m *Manifest, out io.Writer) error { return nil }

// The tests build nothing: each function's built code is the few bytes of its
// name.
func init() {
	buildBackend = func(el atomic_cmd.Backend, _ string, keep atomic_cmd.SlotSink) error {
		for _, f := range el.Funcs {
			method, name := f.Spec.Wire()
			file, err := os.CreateTemp("", "built-*")
			if err != nil {
				return err
			}
			_, werr := io.WriteString(file, "built "+f.Spec.Name)
			if err := errors.Join(werr, file.Close()); err != nil {
				return err
			}
			err = keep(atomic_cmd.FuncArtifact{Name: name, Method: method, Language: el.Lang, SourcePath: file.Name()})
			_ = os.Remove(file.Name())
			if err != nil {
				return err
			}
		}
		return nil
	}
}

// fakePlatform answers the plan and apply routes.
type fakePlatform struct {
	mu sync.Mutex
	// applied is every apply request received.
	applied []platformRequest
	run     *sliceRun
	// refuse is the answer an apply gets in place of a run, with a 409.
	refuse string
}

// sent is every apply request received so far.
func (f *fakePlatform) sent() []platformRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]platformRequest(nil), f.applied...)
}

func (f *fakePlatform) plan(w http.ResponseWriter, r *http.Request) {
	var req platformRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a, _, err := fakeAnswer(req)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(a)
}

func (f *fakePlatform) apply(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodGet {
		if f.run == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no such apply of this slice: only its newest is kept","code":"no_such_apply"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(f.run)
		return
	}
	var req platformRequest
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		err = json.Unmarshal([]byte(r.FormValue("plan")), &req)
	} else {
		err = json.NewDecoder(r.Body).Decode(&req)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.applied = append(f.applied, req)
	if f.refuse != "" {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, f.refuse)
		return
	}
	_, c, err := fakeAnswer(req)
	if err == nil {
		err = deployInto(c.Manifest, io.Discard)
	}
	f.run = &sliceRun{ID: fmt.Sprintf("run-%d", len(f.applied)), Fingerprint: req.Fingerprint, State: runSucceeded, Version: len(f.applied)}
	if err != nil {
		f.run.State, f.run.Error, f.run.Version = runFailed, err.Error(), 0
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(f.run)
}

// fakeAnswer is the plan of a request, made from the file in the working
// directory and the reads the stub answers.
func fakeAnswer(req platformRequest) (*platformPlan, *Compiled, error) {
	c, err := CompileDriftfileEnv("Driftfile", req.Environment)
	if err != nil {
		return nil, nil, err
	}
	p, err := gatherPlan(c, req.DeclinedFree)
	if err != nil {
		return nil, nil, err
	}
	return answerOf(p, p.diff(), req), c, nil
}

// answerOf is the plan of what was read, in the shape the platform answers.
func answerOf(p *planState, d *planDiff, req platformRequest) *platformPlan {
	c := p.c
	v := p.verdict(d)

	a := &platformPlan{
		Slice: c.Manifest.Name(), Verdict: string(v.State),
		Price: p.priceLine(), Free: p.freeLine(), Restart: p.restartLine(),
		Removes: d.removes, DataLoss: d.dataLoss, Unread: v.Unread, Attention: d.attention,
	}
	if !c.Free {
		a.NewCents = p.priceNew
	}
	refused := map[string]bool{}
	type line = struct {
		Mark    string `json:"mark"`
		Address string `json:"address"`
		Detail  string `json:"detail"`
	}
	for _, l := range d.lines {
		a.Lines = append(a.Lines, line{l.mark, l.address, l.detail})
		if l.mark == "!" {
			refused[l.address] = true
		}
	}
	for _, al := range c.Alerts {
		if envSet(al.Env) && !webhookIsURL(req.Env[al.Env]) {
			a.Lines = append(a.Lines, line{"!", "alert " + al.Name, "$" + al.Env + " is not an http(s) URL: apply would refuse"})
		}
	}
	for _, n := range d.notes {
		if addr, _, ok := strings.Cut(n, ": "); ok && refused[addr] {
			a.Notes = append(a.Notes, n)
		} else {
			a.Warnings = append(a.Warnings, n)
		}
	}
	ask := func(kind, address string, cents int) {
		a.Questions = append(a.Questions, struct {
			Kind    string `json:"kind"`
			Address string `json:"address"`
			Cents   int    `json:"cents"`
		}{kind, address, cents})
	}
	if p.choosesFree() && !p.freeFull() {
		ask(askFreeSlice, "", 0)
	}
	if p.priceAsked() {
		ask(askPrice, "", p.priceNew)
	}
	for _, x := range d.removes {
		ask(askRemove, guardAddress(x), 0)
	}
	for _, x := range d.dataLoss {
		ask(askDataLoss, guardAddress(x), 0)
	}
	a.Held.Databases, a.Held.Domains, a.Held.Sites = d.unnamed.Databases, d.unnamed.Domains, d.unnamed.CanvasSites

	live := []byte("none")
	if p.live != nil {
		live, _ = json.Marshal(p.live.Config)
	}
	sum := sha256.Sum256([]byte(req.Driftfile + string(live) + fmt.Sprint(a.Removes, a.DataLoss, a.NewCents, req.Code)))
	a.Fingerprint = hex.EncodeToString(sum[:])
	return a
}
