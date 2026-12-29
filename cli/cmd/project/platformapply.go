package project

// platformapply.go — building what an apply sends, sending it, and following
// the run.
//
// The platform applies the Driftfile as a run of named steps that goes on after
// it has answered. This machine builds the code of each slot the slice does not
// run as built here, zips each site the slice does not serve as its folder is,
// sends them with the fingerprint of the plan agreed to, and then reads the run
// until it ends.
//
// An apply is sent once. A request whose answer never arrives may or may not
// have started a run, so the slice's newest run is read, and nothing is sent
// again.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"reflect"
	"sort"
	"sync"
	"time"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"
)

// How long an apply's send and its run are waited for. Variables so a test does
// not wait them out.
var (
	// sendWithin is how long the send of an apply's files is given.
	sendWithin = 11 * time.Minute
	// followEvery is how often a run is read while it goes.
	followEvery = time.Second
	// followGiveUp is how long a run may go unread before this stops reading it.
	followGiveUp = 2 * time.Minute
	// lostLookFor is how long the slice's newest run is read for after a send
	// whose answer did not arrive.
	lostLookFor = 30 * time.Second
)

// The states a run, and each of its steps, can be in.
const (
	runRunning     = "running"
	runSucceeded   = "succeeded"
	runFailed      = "failed"
	runInterrupted = "interrupted"
)

// sliceRun is one apply as the platform answers it.
type sliceRun struct {
	ID          string `json:"run"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	Steps       []struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Detail string `json:"detail"`
		Error  string `json:"error"`
	} `json:"steps"`
	Error   string `json:"error"`
	Version int    `json:"version"`
}

// sentPart is one file of an apply, under the name of its part.
type sentPart struct {
	name string
	data []byte
}

// buildBackend builds the functions of one backend and hands each to keep instead
// of deploying it. A variable so a test does not need the toolchains.
var buildBackend = func(el atomic_cmd.Backend, digest string, keep atomic_cmd.SlotSink) error {
	return atomic_cmd.Capture(keep, func() error {
		switch el.Lang {
		case "go":
			_, err := atomic_cmd.DeployGoBackend(el, digest, nil)
			return err
		case "python", "node", "ruby", "php":
			_, _, err := atomic_cmd.DeployInterpretedBackend(el, digest, nil)
			return err
		}
		return atomic_cmd.DeployFunction(el.Funcs[0].Spec, true)
	})
}

// buildParts builds and zips what the apply sends, and names each built slot's
// code in the request. A slot the slice already runs as built here is not built,
// and a site it already serves as its folder is, at the same route, is not sent:
// the platform deploys and publishes only what differs. With --redeploy everything
// is built and sent.
func (in *planInputs) buildParts(a *platformPlan, out io.Writer) ([]sentPart, error) {
	m := in.c.Manifest
	all := in.req.Redeploy || VerdictState(a.Verdict) == VerdictCreate

	// Without the list of what the slice runs, everything is built and sent.
	var deployed map[string]string
	if !all && len(in.backends) > 0 {
		if d, err := atomic_cmd.DeployedDigests(); err == nil {
			deployed = d
		}
	}

	var mu sync.Mutex
	code, source := map[string][]byte{}, map[string][]byte{}
	keep := func(f atomic_cmd.FuncArtifact) error {
		built, err := os.ReadFile(f.SourcePath) // #nosec G304 -- the build's own artifact
		if err != nil {
			return fmt.Errorf("read the built %s:%s: %w", f.Method, f.Name, err)
		}
		var src []byte
		if f.UserSourcePath != "" {
			if src, err = os.ReadFile(f.UserSourcePath); err != nil { // #nosec G304 -- the build's own archive
				return fmt.Errorf("read the source of %s:%s: %w", f.Method, f.Name, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		key := f.Method + ":" + f.Name
		code[key] = built
		if src != nil {
			source[key] = src
		}
		return nil
	}

	atomic_cmd.TakeShippedSDKs() // what an earlier build noted is not this one's
	for _, el := range in.backends {
		changed := el
		changed.Funcs = nil
		for _, f := range el.Funcs {
			was := deployed[deployedKeyOf(f.Spec.Name)]
			if was == "" || was != in.req.Slots[f.Spec.Name] {
				changed.Funcs = append(changed.Funcs, f)
			}
		}
		if len(changed.Funcs) == 0 {
			continue
		}
		digest, _ := atomic_cmd.BackendDigest(el.Dir, el.Name)
		fmt.Fprintf(out, "  %s\n", common.Hint(fmt.Sprintf("building %d %s", len(changed.Funcs), plural(len(changed.Funcs), "function", "functions"))))
		// A backend of a language built one function to a folder is refused by
		// what it declares, not by how much of it changed.
		if len(el.Funcs) > 1 && el.Lang != "go" && el.Lang != "python" && el.Lang != "node" && el.Lang != "ruby" && el.Lang != "php" {
			return nil, fmt.Errorf("nothing was applied: backend %q is %s with %d functions, and multi-function %s "+
				"backends aren't built yet; keep one function per folder for %s until it lands",
				el.Name, el.Lang, len(el.Funcs), el.Lang, el.Lang)
		}
		if err := buildBackend(changed, digest, keep); err != nil {
			return nil, fmt.Errorf("the build failed in backend %q, so nothing was applied: %w", el.Name, err)
		}
		for _, line := range atomic_cmd.TakeShippedSDKs() {
			fmt.Fprintf(out, "  %s\n", common.Hint(line))
		}
	}

	var parts []sentPart
	keys := make([]string, 0, len(code))
	for key := range code {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		in.req.Code = map[string]string{}
	}
	for _, key := range keys {
		sum := sha256.Sum256(code[key])
		in.req.Code[key] = hex.EncodeToString(sum[:])
		parts = append(parts, sentPart{"code:" + key, code[key]})
		if src, ok := source[key]; ok {
			parts = append(parts, sentPart{"source:" + key, src})
		}
	}

	sites, err := canvasSites(m)
	if err != nil {
		return nil, err
	}
	live := map[string]liveCanvasSite{}
	if !all && len(sites) > 0 {
		// A list that cannot be read says nothing about what the slice serves,
		// so every site is sent.
		if held, err := fetchLiveCanvasSites(); err == nil {
			for _, s := range held {
				live[s.Slug] = s
			}
		}
	}
	sent := map[string]bool{}
	for _, s := range sites {
		digest := in.req.Sites[s.Dir]
		if held, ok := live[s.Slug]; sent[s.Dir] || (ok && digest != "" && held.Route == s.Route && held.Digest == digest) {
			continue
		}
		folder := m.ResolvePath(s.Dir)
		zipped, err := common.ZipFolder(folder)
		if err != nil {
			return nil, fmt.Errorf("canvas site %s: %w; nothing was applied", s.Dir, err)
		}
		sent[s.Dir] = true
		parts = append(parts, sentPart{"site:" + s.Dir, zipped.Bytes()})
		if left, err := common.HiddenEntries(folder); err == nil && len(left) > 0 {
			fmt.Fprintf(out, "  %s %s: %s\n", common.Hint("·"), s.Dir, leftOutNote(left))
		}
	}
	return parts, nil
}

// samePlan reports whether two plans say the same, whatever their fingerprints
// and estimates.
func samePlan(a, b platformPlan) bool {
	a.Fingerprint, b.Fingerprint = "", ""
	a.Estimate, b.Estimate = nil, nil
	return reflect.DeepEqual(a, b)
}

// noSuchApply is the code of the platform's answer to a read of a run the slice
// does not hold.
const noSuchApply = "no_such_apply"

// readRun reads one run of the slice, or its newest when id is "". It answers nil
// and no error for a slice that holds no such run.
func readRun(sliceName, id string) (*sliceRun, error) {
	resp, err := common.DoRequest(http.MethodGet, common.APIBaseURL+applyRouteQuery(sliceName, id), nil)
	if err != nil {
		return nil, common.TransportError("read the apply", err)
	}
	defer resp.Body.Close() // #nosec G307
	raw, err := common.CheckResponse(resp, "read the apply")
	if err != nil {
		var api *common.APIError
		var said struct {
			Code string `json:"code"`
		}
		if errors.As(err, &api) && json.Unmarshal([]byte(api.Raw), &said) == nil && said.Code == noSuchApply {
			return nil, nil
		}
		return nil, platformRefusal(err)
	}
	var run sliceRun
	if err := json.Unmarshal(raw, &run); err != nil || run.ID == "" {
		return nil, fmt.Errorf("read the apply: the platform sent a reply this CLI cannot read")
	}
	return &run, nil
}

// errNotSent is a send that never reached the platform.
var errNotSent = errors.New("the platform could not be reached, so nothing was applied")

// lostSend is a send whose outcome its answer did not say.
type lostSend struct{ cause error }

func (e lostSend) Error() string { return e.cause.Error() }
func (e lostSend) Unwrap() error { return e.cause }

// postApply sends the apply once and returns the run it started. An error that
// is a lostSend says nothing about whether a run started.
func (in *planInputs) postApply(parts []sentPart) (*sliceRun, error) {
	plan, err := json.Marshal(in.req)
	if err != nil {
		return nil, err
	}
	body, contentType := plan, "application/json"
	if len(parts) > 0 {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		if err := w.WriteField("plan", string(plan)); err != nil {
			return nil, err
		}
		for _, p := range parts {
			to, err := w.CreateFormFile(p.name, "sent")
			if err != nil {
				return nil, err
			}
			if _, err := to.Write(p.data); err != nil {
				return nil, err
			}
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		body, contentType = b.Bytes(), w.FormDataContentType()
	}

	resp, err := common.DoRequestWithin(sendWithin, http.MethodPost, common.APIBaseURL+applyRoute,
		bytes.NewReader(body), map[string]string{"Content-Type": contentType})
	if err != nil {
		var dial *net.OpError
		switch {
		case common.CodeOf(err) != "":
			return nil, err // a session that has to be renewed: nothing was sent through
		case errors.As(err, &dial) && dial.Op == "dial":
			return nil, fmt.Errorf("%w: %v", errNotSent, err)
		}
		return nil, lostSend{common.TransportError("apply the Driftfile", err)}
	}
	defer resp.Body.Close() // #nosec G307
	raw, err := common.CheckResponse(resp, "apply the Driftfile")
	if err != nil {
		switch {
		case resp.StatusCode >= 500:
			return nil, lostSend{err}
		case behindOf(err) != nil:
			return nil, behindOf(err)
		case resp.StatusCode == http.StatusConflict:
			// The slice or the file is not what the plan was made of, or another
			// apply holds the slice. Nothing was changed.
			return nil, fmt.Errorf("%w\n  Run `drift plan` again", platformRefusal(err))
		}
		return nil, platformRefusal(err)
	}
	var run sliceRun
	if err := json.Unmarshal(raw, &run); err != nil || run.ID == "" {
		return nil, lostSend{fmt.Errorf("apply the Driftfile: the platform sent a reply this CLI cannot read")}
	}
	return &run, nil
}

// send sends the apply and returns the run to follow. When the answer to the send
// is lost, the slice's newest run is the one to follow if it is new and is of
// this plan; nothing is ever sent a second time.
func (in *planInputs) send(parts []sentPart, out io.Writer) (*sliceRun, error) {
	before, err := readRun(in.req.Slice, "")
	if err != nil {
		return nil, fmt.Errorf("nothing was applied: %w", err)
	}
	run, err := in.postApply(parts)
	var lost lostSend
	if err == nil || !errors.As(err, &lost) {
		return run, err
	}

	fmt.Fprintf(out, "  %s the answer to the apply did not arrive (%s). Asking the platform whether it started; nothing is sent again.\n",
		common.Hint("·"), firstLine(lost.Error()))
	read := false
	for deadline := time.Now().Add(lostLookFor); ; time.Sleep(followEvery) {
		now, rerr := readRun(in.req.Slice, "")
		if rerr == nil {
			read = true
			if now != nil && (before == nil || now.ID != before.ID) {
				if now.Fingerprint == in.req.Fingerprint {
					return now, nil
				}
				return nil, fmt.Errorf("another apply of slice %q started meanwhile, so whether this one ran cannot be told. "+
					"Run `drift plan` to see how the slice stands before applying again: %w", in.req.Slice, lost.cause)
			}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if !read {
		return nil, fmt.Errorf("whether the apply started cannot be told, because the platform cannot be read. "+
			"Run `drift plan` to see how the slice stands before applying again: %w", lost.cause)
	}
	return nil, fmt.Errorf("no apply of slice %q has started, and nothing was sent again. "+
		"Run `drift plan` to see how the slice stands before applying again: %w", in.req.Slice, lost.cause)
}

// follow prints each step of a run as it goes, until the run ends. It returns no
// error only for a run that succeeded, and then the Driftfile version the run
// stored, or 0.
func follow(sliceName string, run *sliceRun, out io.Writer) (int, error) {
	said := map[int]string{}
	say := func(r *sliceRun) {
		for i, s := range r.Steps {
			if said[i] == s.State {
				continue
			}
			switch s.State {
			case runRunning:
				fmt.Fprintf(out, "  %s %s\n", common.Hint("·"), s.Detail)
			case runSucceeded:
				fmt.Fprintf(out, "  %s %s\n", common.Check(), s.Detail)
			case runFailed:
				fmt.Fprintf(out, "  %s %s\n", common.Cross(), s.Detail)
			default:
				continue
			}
			said[i] = s.State
		}
	}
	lastRead := time.Now()
	for {
		say(run)
		switch run.State {
		case runSucceeded:
			if run.Version > 0 {
				fmt.Fprintf(out, "\n  The slice's Driftfile is now version %d.\n", run.Version)
			}
			return run.Version, nil
		case runFailed:
			return 0, fmt.Errorf("the apply failed: %s\n  What the steps before it did stays done. Applying the file again finishes it", run.Error)
		case runInterrupted:
			return 0, fmt.Errorf("the apply was interrupted on the platform and will not finish. " +
				"What its finished steps did stays done. Applying the file again finishes it")
		}
		time.Sleep(followEvery)
		now, err := readRun(sliceName, run.ID)
		switch {
		case err != nil:
			if time.Since(lastRead) < followGiveUp {
				continue
			}
			return 0, fmt.Errorf("the apply was started and can no longer be followed, so how it ended is not known. "+
				"It goes on without this command; run `drift plan` to see how the slice stands: %w", err)
		case now == nil:
			return 0, fmt.Errorf("the platform no longer holds this apply, because it keeps only the newest of a slice, " +
				"so how it ended is not known. Run `drift plan` to see how the slice stands")
		}
		run, lastRead = now, time.Now()
	}
}
