package project

// platform.go — asking the platform what applying this Driftfile would do, and
// printing what it answers.
//
// The platform plans a Driftfile and applies it: `drift plan` and `drift apply`
// send it the file, the environment, the variables the file reads, the files the
// file names, and a digest of each slot's code and each site's folder, and print
// the plan it answers. The comparison with the slice, the price and the verdict
// are the platform's. What stays here is what only this machine has: the file and
// what is beside it, the variables, and the build.
//
// Nothing of the request is printed: it carries the values of the variables the
// file reads. Only the names of the variables, and no other, are read from the
// environment into it.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/cmd/slice"
	"github.com/ondrift/cloud/cli/common"
)

const (
	planRoute  = "/ops/slice/plan"
	applyRoute = "/ops/slice/apply"
	// planWithin is how long a plan is waited for: the platform reads the whole
	// slice to make one, and the request holds every file the Driftfile names.
	planWithin = 2 * time.Minute
)

// errNoPlatformApply is a platform without the plan and apply routes.
var errNoPlatformApply = errors.New("the platform does not plan or apply a Driftfile yet, so nothing was changed. " +
	"It has to be upgraded before this drift can be used with it; an earlier drift still applies a Driftfile to it")

// platformRequest is a plan's request, and an apply's: a plan's with the
// fingerprint of the plan agreed to.
type platformRequest struct {
	Slice       string            `json:"slice"`
	Driftfile   string            `json:"driftfile"`
	Environment string            `json:"environment,omitempty"`
	Env         map[string]string `json:"env"`
	// Files are the files the Driftfile names, by their path as it writes it,
	// with forward slashes.
	Files map[string][]byte `json:"files"`
	// Slots is the digest each slot's code would be recorded with, by booking
	// key, and Sites the digest of each site's folder, by the folder as the file
	// writes it.
	Slots map[string]string `json:"slots"`
	Sites map[string]string `json:"sites"`
	// Code is the SHA-256 of the built code an apply sends for a slot.
	Code         map[string]string `json:"code,omitempty"`
	DeclinedFree bool              `json:"declined_free,omitempty"`
	// Redeploy asks for everything that is sent to be deployed and published
	// again, although the slice holds it already.
	Redeploy    bool   `json:"redeploy,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// BaseVersion is the version of the slice's Driftfile the file is based on
	// (baseversion.go), left out when it is not known. Force has an apply go ahead
	// although the slice's is newer (behind.go).
	BaseVersion int  `json:"base_version,omitempty"`
	Force       bool `json:"force,omitempty"`
}

// platformPlan is the plan as the platform answers it.
type platformPlan struct {
	Slice   string `json:"slice"`
	Verdict string `json:"verdict"`
	Lines   []struct {
		Mark    string `json:"mark"`
		Address string `json:"address"`
		Detail  string `json:"detail"`
	} `json:"lines"`
	Price     string   `json:"price"`
	Free      string   `json:"free"`
	Restart   string   `json:"restart"`
	NewCents  int      `json:"new_cents"`
	Removes   []string `json:"removes"`
	DataLoss  []string `json:"data_loss"`
	Questions []struct {
		Kind    string `json:"kind"`
		Address string `json:"address"`
		Cents   int    `json:"cents"`
	} `json:"questions"`
	Unread    []string `json:"unread"`
	Attention []string `json:"attention"`
	Notes     []string `json:"notes"`
	Warnings  []string `json:"warnings"`
	Held      struct {
		Databases []string `json:"databases"`
		Domains   []string `json:"domains"`
		Sites     []string `json:"sites"`
	} `json:"held"`
	// Refusal is why an apply refuses the file for the names its functions use
	// and the slice will not have, or "".
	Refusal string `json:"refusal"`
	// Behind is what changed on the slice since the version the file is based on,
	// nil when nothing did or the base is not known.
	Behind      *sliceBehind `json:"behind"`
	Fingerprint string       `json:"fingerprint"`
	// Estimate is what the slice would cost an account that pays, nil where the
	// account pays or the shape has no price. Nothing is asked about it.
	Estimate *planEstimate `json:"estimate"`
}

// planEstimate is a month's price at the rates published today.
type planEstimate struct {
	MonthlyCents int  `json:"monthly_cents"`
	FitsFree     bool `json:"fits_free"`
}

// String is the estimate as a plan prints it.
func (e planEstimate) String() string {
	what := "about " + euro(e.MonthlyCents) + " a month"
	if e.FitsFree {
		what = "it fits a free slice"
	}
	return "nothing now. After the alpha, at today's prices: " + what + ". An estimate, not a promise."
}

// The kinds of question a plan asks before it is applied.
const (
	askFreeSlice = "use_free_slice"
	askPrice     = "price"
	askRemove    = "remove"
	askDataLoss  = "data_loss"
)

// asks reports whether the plan asks a question of this kind.
func (a *platformPlan) asks(kind string) bool {
	for _, q := range a.Questions {
		if q.Kind == kind {
			return true
		}
	}
	return false
}

// held is what the slice holds and the file does not name.
func (a *platformPlan) held() unnamedResources {
	return unnamedResources{Databases: a.Held.Databases, Domains: a.Held.Domains, CanvasSites: a.Held.Sites}
}

// verdict is what the plan concludes.
func (a *platformPlan) verdict() Verdict {
	v := Verdict{State: VerdictState(a.Verdict), Unread: a.Unread, Attention: a.Attention}
	for _, l := range a.Lines {
		if l.Mark != " " {
			v.Changes = append(v.Changes, l.Mark+" "+l.Address+"  "+l.Detail)
		}
	}
	return v
}

// planInputs is what this machine holds of one Driftfile: the file, what it
// compiles to, how its code builds, and the request made of it.
type planInputs struct {
	path, dir string
	data      []byte
	c         *Compiled
	backends  []atomic_cmd.Backend
	// buildErr is why the build cannot read the project, so no slot has a digest.
	buildErr error
	req      platformRequest
}

// preparePlan reads what a plan of the compiled file is made from. It touches the
// network only to tell a slice that was never set up, which nothing can be
// applied to, and it leaves the process's active slice set to the file's.
func preparePlan(path string, data []byte, c *Compiled, env string) (*planInputs, error) {
	m := c.Manifest
	in := &planInputs{path: path, dir: filepath.Dir(path), data: data, c: c}
	in.req = platformRequest{
		Slice: m.Name(), Driftfile: string(data), Environment: env,
		Env: map[string]string{}, Files: map[string][]byte{},
		Slots: map[string]string{}, Sites: map[string]string{},
	}
	if rec, ok := readBaseVersion(m.Name(), path); ok {
		in.req.BaseVersion = rec.Version
	}
	passwords := gatePasswords(c)
	for _, name := range c.EnvReads {
		// An empty gate password is no password: it is not sent, so the plan says
		// of its user what it says of one whose variable is not set.
		if value, set := os.LookupEnv(name); set && (value != "" || !passwords[name]) {
			in.req.Env[name] = value
		}
	}

	// The build reads the source beside the file: which language each backend
	// is, where each handler lives. A failure here is what an apply would hit,
	// so it is reported, and the code of each slot is then not compared.
	specs := AtomicSpecs(m)
	backends, berr := atomic_cmd.BuildBackends(specs)
	if errors.Is(berr, atomic_cmd.ErrWorkerLanguage) || errors.Is(berr, atomic_cmd.ErrConcurrency) {
		return nil, berr
	}
	in.backends, in.buildErr = backends, berr
	// The schedule a function is declared with is part of its digest, so it is
	// published before any digest is taken.
	atomic_cmd.SetDeclaredSchedules(declaredSchedules(m))
	if berr == nil {
		// The compiled floor needs the LANGUAGE, which only the build knows.
		if err := CheckSlotBookings(m, backends, &LiveSlice{Config: c.Shape}); err != nil {
			return nil, err
		}
		for _, el := range backends {
			digest, derr := atomic_cmd.BackendDigest(el.Dir, el.Name)
			if derr != nil {
				continue
			}
			for _, f := range el.Funcs {
				in.req.Slots[f.Spec.Name] = atomic_cmd.DeployDigest(digest, f.Spec)
			}
		}
	}
	// A flow is not built, so what the build cannot read says nothing of it.
	for _, f := range flowSpecs(specs) {
		if raw, err := readFlowFile(f.Dir, f.Flow); err == nil {
			in.req.Files[fileKey(f.Flow)] = raw
			in.req.Slots[f.Name] = atomic_cmd.FlowDeployDigest(raw, f)
		}
	}
	in.readNamedFiles()

	sites, err := canvasSites(m)
	if err != nil {
		return nil, err
	}
	for _, s := range sites {
		if digest, err := common.FolderDigest(m.ResolvePath(s.Dir)); err == nil {
			in.req.Sites[s.Dir] = digest
		}
	}

	if err := os.Setenv(common.SliceEnv, m.Name()); err != nil {
		return nil, err
	}
	// A slice that was never provisioned holds nothing that can be read or
	// applied to. A read that fails here is left to the plan, which reads it too.
	if live, err := FetchLiveSlice(m.Name()); err == nil && live != nil && live.NeverProvisioned {
		return nil, errors.New(slice.NeverProvisioned(m.Name(), slice.PlanStop))
	}
	return in, nil
}

// gatePasswords is each variable the file reads gate passwords from, and nothing
// else.
func gatePasswords(c *Compiled) map[string]bool {
	out, other := map[string]bool{}, map[string]bool{}
	for _, w := range c.WriteOnly {
		if w.Kind == "site_password" {
			out[w.Env] = true
		} else {
			other[w.Env] = true
		}
	}
	for name := range other {
		delete(out, name)
	}
	return out
}

// fileKey is the name a file is sent under: its path as the Driftfile writes it,
// cleaned, with forward slashes.
func fileKey(p string) string { return path.Clean(filepath.ToSlash(p)) }

// readNamedFiles adds the files the Driftfile names to the request: what file()
// reads, the NoSQL seeds, the cache files, and each SQL database's schema, seed
// and migrations. A file that cannot be read is not sent, and the platform says
// that it was not.
func (in *planInputs) readNamedFiles() {
	m := in.c.Manifest
	add := func(written, onDisk string) {
		if raw, err := os.ReadFile(onDisk); err == nil { // #nosec G304 -- a file the user's own Driftfile names
			in.req.Files[fileKey(written)] = raw
		}
	}
	named := func(p string) {
		if p != "" {
			add(p, m.ResolvePath(p))
		}
	}
	for _, p := range in.c.FileReads {
		onDisk := p
		if !filepath.IsAbs(onDisk) {
			onDisk = filepath.Join(in.dir, onDisk)
		}
		add(p, onDisk)
	}
	b := m.Slice().Sub("backbone")
	for _, e := range b.Entries("slot", "nosql") {
		named(e.Str("seed"))
	}
	for _, e := range b.EntryMap("file", "cache") {
		named(e.Str("file"))
	}
	for _, e := range m.Slice().Entries("name", "backbone", "sql") {
		named(e.Str("schema"))
		named(e.Str("seed"))
		dir := e.Str("migrations")
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(m.ResolvePath(dir))
		if err != nil {
			continue
		}
		for _, f := range entries {
			if !f.IsDir() && strings.HasSuffix(f.Name(), ".sql") {
				p := filepath.Join(dir, f.Name())
				add(p, m.ResolvePath(p))
			}
		}
	}
}

// ask asks the platform for the plan of the request.
func (in *planInputs) ask() (*platformPlan, error) {
	body, err := json.Marshal(in.req)
	if err != nil {
		return nil, err
	}
	resp, err := common.DoRequestWithin(planWithin, http.MethodPost, common.APIBaseURL+planRoute,
		bytes.NewReader(body), map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return nil, common.TransportError("plan the Driftfile", err)
	}
	defer resp.Body.Close() // #nosec G307
	raw, err := common.CheckResponse(resp, "plan the Driftfile")
	if err != nil {
		return nil, platformRefusal(err)
	}
	var a platformPlan
	if err := json.Unmarshal(raw, &a); err != nil || a.Verdict == "" || a.Fingerprint == "" {
		return nil, fmt.Errorf("plan the Driftfile: the platform sent a reply this CLI cannot read")
	}
	readAnswer(&a)
	return &a, nil
}

// platformRefusal is a refusal of a plan or an apply as a person reads it: a
// platform without the route, the file's refusals each on a line, or the error as
// it is.
func platformRefusal(err error) error {
	var api *common.APIError
	if !errors.As(err, &api) {
		return err
	}
	if api.NoSuchRoute() {
		return errNoPlatformApply
	}
	var said struct {
		Refusals []string `json:"refusals"`
	}
	if json.Unmarshal([]byte(api.Raw), &said) != nil || len(said.Refusals) == 0 {
		return err
	}
	return fmt.Errorf("%w:\n    %s", err, strings.Join(said.Refusals, "\n    "))
}

// printPlan prints the plan's lines and its summary.
func printPlan(out io.Writer, in *planInputs, a *platformPlan) {
	who := a.Slice
	if user := common.GetUsername(); user != "" {
		who = user + "/" + who
	}
	fmt.Fprintf(out, "\n  %-50s %s\n\n", "slice "+who, VerdictState(a.Verdict).header())

	width := 24
	for _, l := range a.Lines {
		width = max(width, len(l.Address))
	}
	for _, l := range a.Lines {
		detail := l.Detail
		if in.isDefaultLimit(l.Address) {
			detail += "  (default)"
		}
		fmt.Fprintf(out, "  %s %-*s  %s\n", l.Mark, width, l.Address, detail)
	}
	for _, n := range append(append([]string{}, a.Notes...), a.Warnings...) {
		fmt.Fprintf(out, "  ! %s\n", n)
	}
	if in.buildErr != nil {
		fmt.Fprintf(out, "  ! the build cannot read this project, and apply would refuse: %v\n", in.buildErr)
	}

	fmt.Fprintln(out)
	// Where the platform takes no payment a plan has no price, and may say what
	// the slice would cost.
	if a.Price != "" {
		fmt.Fprintf(out, "  Price     %s\n", a.Price)
	} else if a.Estimate != nil {
		fmt.Fprintf(out, "  Price     %s\n", a.Estimate)
	}
	if a.Free != "" {
		fmt.Fprintf(out, "  Free      %s\n", a.Free)
	}
	fmt.Fprintf(out, "  Restart   %s\n", a.Restart)
	if len(a.Removes) == 0 {
		fmt.Fprintf(out, "  Removes   nothing\n")
	} else {
		fmt.Fprintf(out, "  Removes   %s\n", strings.Join(a.Removes, "\n            "))
	}
	if len(a.DataLoss) > 0 {
		fmt.Fprintf(out, "  Data      could be lost: %s\n", strings.Join(a.DataLoss, "\n                           "))
	}
	if len(a.Attention) > 0 {
		fmt.Fprintf(out, "  Needs you %s\n", strings.Join(a.Attention, "\n            "))
	}
	if b := a.Behind; b != nil {
		fmt.Fprintf(out, "  Behind    your Driftfile is based on version %d, and the slice's is at version %d\n", b.Base, b.Current)
	}
	fmt.Fprintln(out)
}

// printPlanEnd prints what follows a plan's summary: what the slice holds and the
// file does not name, then what the verdict says, or how to apply. writeOnly says
// that the file has values the platform never gives back.
func printPlanEnd(out io.Writer, a *platformPlan, writeOnly bool) {
	a.held().printHeld(out)
	if b := a.Behind; b != nil {
		fmt.Fprintf(out, "  Changed on the slice since version %d, and apply refuses to undo it:\n    %s\n"+
			"  Bring your file up to date with:  drift file pull\n\n", b.Base, strings.Join(b.lines(), "\n    "))
	}
	v := a.verdict()
	switch v.State {
	case VerdictMatch:
		fmt.Fprintf(out, "  Nothing to change.\n")
		if writeOnly {
			fmt.Fprintf(out, "  Secrets, keys and passwords cannot be compared: `drift apply` sends the ones that are set again.\n")
		}
		fmt.Fprintln(out)
		return
	case VerdictUnread:
		fmt.Fprintf(out, "  Nothing differs in what could be read.\n")
		for _, line := range v.Unread {
			fmt.Fprintf(out, "    %s\n", line)
		}
		fmt.Fprintln(out)
		return
	}
	hint := "drift apply"
	if a.Behind != nil {
		hint = "drift apply --force"
	}
	fmt.Fprintf(out, "  Apply with:  %-16s (asks for each of the above)\n", hint)
	if flags := a.approvalFlags(); len(flags) > 0 {
		fmt.Fprintf(out, "         or:   %s %s\n", hint, strings.Join(flags, " "))
	}
	fmt.Fprintln(out)
}

// approvalFlags are the flags that answer every question this plan raises, for a
// run with nobody to ask.
func (a *platformPlan) approvalFlags() []string {
	var flags []string
	for _, q := range a.Questions {
		switch q.Kind {
		case askFreeSlice:
			flags = append(flags, "--use-free-slice")
		case askPrice:
			flags = append(flags, fmt.Sprintf("--approve-price %d", q.Cents))
		case askRemove:
			flags = append(flags, fmt.Sprintf("--approve-remove %q", q.Address))
		case askDataLoss:
			flags = append(flags, fmt.Sprintf("--allow-data-loss %q", q.Address))
		}
	}
	return flags
}

// applyRouteQuery is the apply route asked about one slice and, when run is not
// "", one run of it.
func applyRouteQuery(sliceName, run string) string {
	q := url.Values{"name": {sliceName}}
	if run != "" {
		q.Set("run", run)
	}
	return applyRoute + "?" + q.Encode()
}
