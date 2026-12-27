package project

// apply.go — `drift apply`: make the slice what its Driftfile says.
//
// Apply does exactly what `drift plan` shows, and only that. It asks the platform
// for the same plan, prints it, asks its questions, and then:
//
//  1. Builds what the slice does not run as built here, and zips each site it does
//     not serve as its folder is (platformapply.go).
//  2. Sends them to the platform with the fingerprint of the plan agreed to. The
//     platform refuses when the slice or the file is not what the plan was made
//     of, which is what makes the plan the thing that was agreed to.
//  3. Prints each step of the platform's run as it goes: the slice is created or
//     resized, its stores, secrets, edge, functions, sites, keys and alerts are
//     set, and the file is stored as the slice's next Driftfile version, with who
//     applied it and when.
//
// Hooks run here, on this machine: pre_deploy before the file is compiled, and
// post_deploy once the run has succeeded.
//
// # Three questions
//
// Money, removal and data loss are each asked on their own, because agreeing to
// one is not agreeing to another:
//
//   - the price, when the monthly figure moves: --approve-price <cents>, which
//     must be the figure the platform quoted;
//   - each removal: --approve-remove "<address>", once per resource;
//   - each loss of data: --allow-data-loss "<address>", by name, never by a
//     blanket flag.
//
// At a terminal each is asked as a question. Without one, an unanswered
// question stops the apply before anything is sent, and says which flags
// answer it. A plan file (`drift plan --out`) carries the answers of a plan a
// person reviewed, and is refused if the file or the slice moved since.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// GetApplyCmd builds `drift apply`.
func GetApplyCmd() *cobra.Command {
	var (
		vars       []string
		secrets    []string
		noEnvFile  bool
		approve    int
		useFree    bool
		removes    []string
		dataLoss   []string
		force      bool
		redeploy   bool
		approveSet bool
	)
	cmd := &cobra.Command{
		Use:   "apply [environment | plan.json]",
		Short: "Make the slice what its Driftfile says: create or resize it, then deploy",
		Long: `Make the slice exactly what the Driftfile declares, and nothing else.

Apply prints the same plan 'drift plan' prints, asks before the monthly price
moves, before anything is removed, and before any data could be lost, then
builds what changed and hands it to the platform, which creates or resizes the
slice and deploys what the file declares, printing each step as it goes. A
successful apply stores the file as the slice's next Driftfile version, with who
applied it and when. It closes with the domains, SQL databases and sites the
slice holds and the file does not name, and removes none of them.

The platform runs the apply, so it goes on if the connection to it drops. Apply
is sent once: when its answer does not arrive, the platform is asked whether it
started, and nothing is sent again.

Only what changed is built and deployed. --redeploy builds and deploys every
function and worker and publishes every site again, for a deploy that got stuck.

Apply knows which version of the slice's Driftfile your file is based on: the one
the last 'drift file pull' or successful apply here left it at. When the slice
has a newer one, from a teammate or the Portal, apply refuses, and names each
block that changed, who changed it and when. 'drift file pull' brings your file up
to date, and --force applies it over those changes, which is recorded.

A seed is additive. A NoSQL collection the file seeds is never dropped: apply
writes each seed document by its _id, so a document the app added stays and a
seed document the app changed is written back. A cache entry the file declares
is set again on every apply. The plan says which seed documents and cache values
apply would write.

The file does not say how the slice is paid for. A new slice whose shape fits
the free grant is asked about ("You have 1 of 3 free slices — make this the
2nd?"), and one that does not is priced and needs the figure agreed to. When
the account holds all its free slices, apply refuses and names them.

Without a terminal each question is answered by a flag: --use-free-slice for the
free slice, --approve-price with the quoted figure, --approve-remove and
--allow-data-loss with each resource's address. A plan file written by 'drift
plan --out' carries the answers of the plan it records, and is refused if the
Driftfile or the slice changed since.

A gate user (edge.site_auth) whose password variable is not set keeps the
password the gate holds, so you can change one password without the others. A
user the gate does not hold yet needs one.

The variables the file reads are sent to the platform, and no other part of this
terminal's environment. An environment's name applies the file to that
environment's own slice, with its variables.`,
		Example: "  drift apply\n" +
			"  drift apply staging\n" +
			"  drift apply --approve-price 768 --approve-remove \"function GET /bench\"\n" +
			"  drift plan --out plan.json && drift apply plan.json",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			approveSet = cmd.Flags().Changed("approve-price")
			a := applyAnswers{removes: map[string]bool{}, dataLoss: map[string]bool{}, price: -1, useFree: useFree}
			if approveSet {
				a.price = approve
			}
			for _, r := range removes {
				a.removes[r] = true
			}
			for _, l := range dataLoss {
				a.dataLoss[l] = true
			}
			// The argument is a plan file when it names one, and an
			// environment otherwise.
			planFile, env := "", ""
			if len(args) == 1 {
				if isPlanFile(args[0]) {
					planFile = args[0]
				} else {
					env = args[0]
				}
			}
			return runApply(applyOptions{
				overrides: append(append([]string{}, vars...), secrets...),
				noEnvFile: noEnvFile,
				answers:   a,
				planFile:  planFile,
				env:       env,
				force:     force,
				redeploy:  redeploy,
				ask:       term.IsTerminal(int(os.Stdin.Fd())),
				out:       os.Stdout,
			})
		},
	}
	cmd.Flags().StringArrayVar(&vars, "var", nil, "Set a variable env() reads: KEY=value (repeatable). Yields to the terminal's environment; beats the .env file.")
	cmd.Flags().StringArrayVar(&secrets, "secret", nil, "The same as --var.")
	cmd.Flags().BoolVar(&noEnvFile, "no-env-file", false, "Do not read the .env / .env.<env> file beside the Driftfile")
	cmd.Flags().IntVar(&approve, "approve-price", 0, "Agree to the new monthly price, in cents: it must be the figure the plan quoted")
	cmd.Flags().BoolVar(&useFree, "use-free-slice", false, "Agree that a new slice whose shape fits the free grant takes one of your free slices")
	cmd.Flags().StringArrayVar(&removes, "approve-remove", nil, "Agree to remove a resource, by its address as the plan prints it (repeatable)")
	cmd.Flags().StringArrayVar(&dataLoss, "allow-data-loss", nil, "Agree that a resource's data may be lost, by its address (repeatable)")
	cmd.Flags().BoolVar(&redeploy, "redeploy", false, "Deploy every function and worker and publish every site again, the unchanged ones too")
	cmd.Flags().BoolVar(&force, "force", false, "Apply the file although the slice's Driftfile is newer than the version it is based on, undoing what changed since")
	return cmd
}

// applyAnswers are the answers given before the apply asks anything.
type applyAnswers struct {
	price int // -1: none given
	// useFree is the person agreeing that a new slice that fits the free grant
	// takes one of the account's free slices.
	useFree  bool
	removes  map[string]bool
	dataLoss map[string]bool
}

type applyOptions struct {
	overrides []string
	noEnvFile bool
	answers   applyAnswers
	planFile  string
	// env is the environment to apply, or "" for the default slice. A plan
	// file carries its own.
	env string
	// force applies the file although the slice's is newer than its base.
	force bool
	// redeploy deploys and publishes everything the file declares, although the
	// slice holds it already.
	redeploy bool
	// ask is whether there is someone at a terminal to put a question to.
	ask bool
	in  io.Reader
	out io.Writer
}

// runApply is `drift apply`.
func runApply(o applyOptions) error {
	if o.in == nil {
		o.in = os.Stdin
	}
	if o.redeploy && o.planFile != "" {
		return errors.New("nothing was applied: a plan file is applied exactly as it was planned, so --redeploy does not go with one")
	}
	path, err := requireDriftfile()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path) // #nosec G304 — the user's own manifest
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	dir := filepath.Dir(path)

	var rec *planRecord
	recordedPrice := false
	if o.planFile != "" {
		r, err := readPlanRecord(o.planFile)
		if err != nil {
			return err
		}
		rec = &r
		o.env = r.Environment
		// What the plan was made as: a free slice, or a priced one.
		recordedPrice = r.Price >= 0
		if r.UseFree {
			o.answers.useFree = true
		}
	}

	sum, err := applyVariableSources(dir, o.overrides, !o.noEnvFile, o.env)
	if err != nil {
		return err
	}
	sum.report()

	// pre_deploy hooks build what the file then names, so they run before the
	// compile checks those paths exist.
	pre, post, err := ParseHooks(path)
	if err != nil {
		return err
	}
	if err := runHooks("pre_deploy", pre, dir); err != nil {
		return err
	}

	common.RefreshDriftfileSchema()
	if !SchemaAvailable() {
		return ErrNoSchema
	}
	c, err := CompileDriftfileEnv(path, o.env)
	if err != nil {
		return err
	}
	name := c.Manifest.Name()
	if o.env != "" {
		fmt.Fprintf(o.out, "  %s environment %s → slice %s\n", common.Hint("·"), o.env, common.Highlight(name))
	}

	// Everything that can refuse the file without the network, before the
	// platform is asked anything: route collisions, two sites on one slug, and an
	// edge key that cannot be applied.
	if _, _, err := preflightManifest(c.Manifest); err != nil {
		return err
	}

	in, err := preparePlan(path, data, c, o.env)
	if err != nil {
		return err
	}
	// A person who agrees to a price for a shape that would fit the free grant has
	// chosen to pay: a plan file recorded with a price, or --approve-price on the
	// command line, without --use-free-slice. Anyone else is asked, or told which
	// flag answers the question.
	in.req.DeclinedFree = (o.answers.price >= 0 || recordedPrice) && !o.answers.useFree
	in.req.Redeploy, in.req.Force = o.redeploy, o.force

	var a *platformPlan
	for {
		a, err = in.ask()
		if err != nil {
			return err
		}
		printPlan(o.out, in, a)

		if rec != nil {
			if err := checkPlanFile(*rec, data, a, &o.answers); err != nil {
				return err
			}
		}
		if err := in.refusal(a); err != nil {
			return err
		}
		err = o.settle(a)
		if errors.Is(err, errPricedInstead) && !in.req.DeclinedFree {
			in.req.DeclinedFree = true
			fmt.Fprintf(o.out, "\n  Then it is a priced slice. The plan for that:\n")
			continue
		}
		if err != nil {
			return err
		}
		break
	}

	switch {
	case o.force && a.Behind != nil:
		fmt.Fprintf(o.out, "  Applying over what changed on the slice since version %d:\n    %s\n", a.Behind.Base, strings.Join(a.Behind.lines(), "\n    "))
	case o.force:
		fmt.Fprintf(o.out, "  %s --force changes nothing here: it applies a file over newer versions of the slice's, and none is known. "+
			"--redeploy deploys everything again\n", common.Hint("·"))
	}

	parts, err := in.buildParts(a, o.out)
	if err != nil {
		return err
	}
	in.req.Fingerprint = a.Fingerprint
	// The fingerprint covers the code that is sent, so the plan is asked for once
	// more with it, and has to say what was agreed to.
	if len(in.req.Code) > 0 {
		in.req.Fingerprint = ""
		built, err := in.ask()
		if err != nil {
			return err
		}
		if !samePlan(*a, *built) {
			return fmt.Errorf("slice %q or what it was planned from changed while the code was built; "+
				"run `drift plan` again. Nothing was applied", name)
		}
		in.req.Fingerprint = built.Fingerprint
	}

	domains := declaredDomains(c.Manifest)
	var hadDomains map[string]bool
	if len(domains) > 0 {
		if live, err := fetchLiveDomains(); err == nil {
			hadDomains = map[string]bool{}
			for _, d := range live {
				hadDomains[strings.ToLower(d.Host)] = true
			}
		}
	}

	run, err := in.send(parts, o.out)
	if err != nil {
		return err
	}
	fmt.Fprintf(o.out, "\n  Applying %s...\n", common.Highlight(name))
	stored, err := follow(name, run, o.out)
	if err != nil {
		return err
	}
	// The file sent is now the slice's version, so the local file is based on it.
	if stored > 0 {
		if err := writeBaseVersion(name, path, stored, data); err != nil {
			fmt.Fprintf(o.out, "  ! the version the Driftfile is based on could not be recorded: %v\n", err)
		}
	}
	reportAddedDomains(domains, hadDomains, o.out)

	// What the slice holds and the file does not name is the plan's list, read
	// before anything was sent. It is still the slice's: apply adds what the file
	// declares and removes none of this.
	reportUnnamedResources(a.held(), o.out)

	if err := runHooks("post_deploy", post, dir); err != nil {
		fmt.Fprintf(o.out, "\n  %s the slice is applied and live, but a post_deploy hook failed\n", common.Cross())
		return err
	}
	if siteURL := buildSiteURL(); siteURL != "" {
		fmt.Fprintf(o.out, "\n  %s  %s\n", common.Check(), siteURL)
	}
	fmt.Fprintln(o.out)
	return nil
}

// refusal is why applying this plan is refused, or nil. It is reached before any
// question is asked and before anything is built or sent.
func (in *planInputs) refusal(a *platformPlan) error {
	if a.Behind != nil && !in.req.Force {
		return a.Behind.refusal()
	}
	if in.buildErr != nil {
		return fmt.Errorf("the build cannot read this project, so nothing was applied: %w", in.buildErr)
	}
	var flows, others []string
	flowNotes := map[string]bool{}
	for _, l := range a.Lines {
		switch {
		case l.Mark == "!" && strings.HasPrefix(l.Detail, "the platform refuses this flow"):
			section := []string{l.Address + ":"}
			for _, n := range a.Notes {
				if problem, ok := strings.CutPrefix(n, l.Address+": "); ok {
					flowNotes[n] = true
					section = append(section, "  "+problem)
				}
			}
			flows = append(flows, strings.Join(section, "\n"))
		case l.Mark == "!":
			others = append(others, l.Address+": "+l.Detail)
		case l.Address == "tier":
			why := "its shape no longer fits the free slice"
			if in.c.FreeMisfit != nil {
				why += " (" + in.c.FreeMisfit.Error() + ")"
			}
			return fmt.Errorf("slice %q is a free slice and %s, which would make it a priced one. `drift apply` does not "+
				"move a slice off the free tier yet; nothing was applied. `drift slice resize` makes that move",
				in.req.Slice, why)
		}
	}
	if len(flows) > 0 {
		return common.Failf(common.CodeFlowInvalid,
			"nothing was applied: the platform refuses %s.\n%s\n\nChange the flow, then run `drift plan` again.",
			plural(len(flows), "a flow", "flows"), strings.Join(flows, "\n"))
	}
	if a.Refusal != "" {
		others = append(others, a.Refusal)
	}
	for _, n := range a.Notes {
		if !flowNotes[n] {
			others = append(others, n)
		}
	}
	if len(others) > 0 {
		said := "nothing was applied:\n    " + strings.Join(others, "\n    ")
		if strings.Contains(said, "$") {
			said += "\n  A variable is set in the terminal, with --var, or in a .env file beside the Driftfile"
		}
		return errors.New(said)
	}
	if a.asks(askPrice) && strings.HasPrefix(a.Price, "unknown") {
		return fmt.Errorf("the platform could not quote the new shape, so its price cannot be agreed to: %s", a.Price)
	}
	return nil
}

// settle asks, or checks the answers to, every question the plan raises, and
// returns an error naming each one left unanswered. Nothing has been sent when
// it returns.
func (o *applyOptions) settle(a *platformPlan) error {
	var missing []string

	// A new slice the platform neither offers as a free one nor prices is one that
	// fits the free grant with none open. It is refused, naming the ones held:
	// emptying a slice is a decision made on purpose, never a side effect of
	// applying a file. Where the platform takes no payment the plan says nothing of
	// free slices, and there is nothing to hold open.
	if VerdictState(a.Verdict) == VerdictCreate && a.Free != "" && !a.asks(askFreeSlice) && !a.asks(askPrice) && a.NewCents == 0 {
		why := a.Free
		if free, err := fetchFreeSlots(); err == nil && free.Full() {
			why = free.fullRefusal()
		}
		return fmt.Errorf("nothing was applied: %s", why)
	}

	for _, q := range a.Questions {
		switch q.Kind {
		case askFreeSlice:
			switch {
			case o.answers.useFree:
			case o.ask:
				question := "Make this one of your free slices?"
				if free, err := fetchFreeSlots(); err == nil {
					question = free.freeQuestion()
				}
				if !o.confirm(question) {
					return errPricedInstead
				}
			default:
				missing = append(missing, "--use-free-slice")
			}
		case askPrice:
			switch {
			case o.answers.price == q.Cents:
			case o.answers.price >= 0:
				return fmt.Errorf("the platform quotes %s a month for this shape, not the %s agreed to with --approve-price; "+
					"nothing was applied", euro(q.Cents), euro(o.answers.price))
			case o.ask && o.confirm(fmt.Sprintf("Agree to %s a month?", euro(q.Cents))):
			default:
				missing = append(missing, fmt.Sprintf("--approve-price %d", q.Cents))
			}
		case askRemove, askDataLoss:
		default:
			return fmt.Errorf("nothing was applied: the plan asks something this drift does not know (%q). Update drift", q.Kind)
		}
	}
	for _, r := range uniq(a.Removes) {
		addr := guardAddress(r)
		switch {
		case answered(o.answers.removes, addr):
		case o.ask && o.confirm(fmt.Sprintf("Remove %s?", r)):
		default:
			missing = append(missing, fmt.Sprintf("--approve-remove %q", addr))
		}
	}
	for _, l := range uniq(a.DataLoss) {
		addr := guardAddress(l)
		switch {
		case answered(o.answers.dataLoss, addr):
		case o.ask && o.confirmTyped(l, addr):
		default:
			missing = append(missing, fmt.Sprintf("--allow-data-loss %q", addr))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("nothing was applied: this plan needs an answer to each of these, and none was given:\n    %s\n"+
			"  Re-run with them once you have read the plan above", strings.Join(missing, "\n    "))
	}
	return nil
}

func (o *applyOptions) confirm(prompt string) bool {
	fmt.Fprintf(o.out, "  %s [y/N] ", prompt)
	var ans string
	_, _ = fmt.Fscanln(o.in, &ans)
	ans = strings.ToLower(strings.TrimSpace(ans))
	return ans == "y" || ans == "yes"
}

// confirmTyped asks for a data loss to be agreed to by typing the resource's
// address, as a removal of a slice is agreed to by typing its name: a loss
// cannot be undone, and a y is too easy to give.
func (o *applyOptions) confirmTyped(what, addr string) bool {
	fmt.Fprintf(o.out, "  Data could be lost: %s.\n  Type %q to agree: ", what, addr)
	line, _ := readLine(o.in)
	return strings.TrimSpace(line) == addr
}

func readLine(r io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			return b.String(), err
		}
	}
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func euro(cents int) string { return fmt.Sprintf("€%d.%02d", cents/100, cents%100) }

// reportAddedDomains says, for each declared domain the apply added, the DNS
// record that proves it and the command that checks it. had is the hosts the
// slice held before, or nil when they could not be read.
func reportAddedDomains(declared []declaredDomain, had map[string]bool, out io.Writer) {
	if had == nil {
		return
	}
	live, err := fetchLiveDomains()
	if err != nil {
		fmt.Fprintf(out, "  %s couldn't read the domains, so their DNS records are in `drift slice domain list`: %v\n", common.Hint("·"), err)
		return
	}
	held := map[string]liveDomain{}
	for _, d := range live {
		held[strings.ToLower(d.Host)] = d
	}
	for _, d := range declared {
		added, ok := held[d.Host]
		if !ok || had[d.Host] {
			continue
		}
		fmt.Fprintf(out, "  %s domain added: %s (verify with `drift slice domain verify %s` once DNS is live)\n",
			common.Check(), d.Host, d.Host)
		if added.TXTToken != "" {
			fmt.Fprintf(out, "      _drift-challenge.%s.  TXT  \"drift-verify=%s\"\n", d.Host, added.TXTToken)
		}
	}
}

// ─── plan files ─────────────────────────────────────────────────────────────

// planRecord is what `drift plan --out` writes: what the plan was made from,
// the answers it carries, and what it says, for a script to read. No value of any
// variable is in it. Apply reads the first two and takes what the plan says from
// the platform again.
type planRecord struct {
	Version     int    `json:"version"`
	Slice       string `json:"slice"`
	Environment string `json:"environment,omitempty"`
	Driftfile   string `json:"driftfile_sha256"`
	// Fingerprint is the platform's name for the plan: the file, the files it
	// names and what the slice was when the plan was made.
	Fingerprint string `json:"fingerprint"`
	Price       int    `json:"price_monthly_cents"`
	// UseFree is a plan for a new slice that takes one of the account's free
	// slices: the answer to the question it asks.
	UseFree  bool     `json:"use_free_slice,omitempty"`
	Removes  []string `json:"removes"`
	DataLoss []string `json:"data_loss"`

	Verdict VerdictState `json:"verdict"`
	// Changes is each line of the plan that applying acts on or refuses.
	Changes []planChange `json:"changes"`
	// Kept is what the slice holds, the file does not name and apply leaves.
	Kept []planKept `json:"kept"`
	// Unread is each fact the plan could not read, and why.
	Unread    []string `json:"unread"`
	Attention []string `json:"attention"`
	// Notes is what apply refuses the file for, and Refusal the platform's
	// words about names the file's functions use and the slice will not have.
	Notes    []string `json:"notes"`
	Refusal  string   `json:"refusal,omitempty"`
	Warnings []string `json:"warnings"`
	// Restart is whether the slice restarts, on one line.
	Restart string `json:"restart"`
}

// planChange is one marked line of a plan.
type planChange struct {
	Mark    string `json:"mark"`
	Address string `json:"address"`
	Detail  string `json:"detail"`
	// Default is a limit the file does not write.
	Default bool `json:"default,omitempty"`
}

// planKept is one retained resource.
type planKept struct {
	Address string `json:"address"`
	Detail  string `json:"detail"`
}

const planRecordVersion = 2

func fileHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// recordPlan builds the record of a plan.
func recordPlan(in *planInputs, a *platformPlan) planRecord {
	r := planRecord{
		Version: planRecordVersion, Slice: in.req.Slice, Environment: in.req.Environment,
		Driftfile: fileHash(in.data), Fingerprint: a.Fingerprint, Price: -1,
		Removes: []string{}, DataLoss: []string{},
		Verdict: VerdictState(a.Verdict), Changes: []planChange{}, Kept: []planKept{},
		Unread: append([]string{}, a.Unread...), Attention: append([]string{}, a.Attention...),
		Notes: append([]string{}, a.Notes...), Refusal: a.Refusal, Warnings: append([]string{}, a.Warnings...),
		Restart: strings.Join(strings.Fields(a.Restart), " "),
	}
	if in.buildErr != nil {
		r.Notes = append(r.Notes, fmt.Sprintf("the build cannot read this project, and apply would refuse: %v", in.buildErr))
	}
	for _, l := range a.Lines {
		switch l.Mark {
		case " ":
		case markKept:
			r.Kept = append(r.Kept, planKept{l.Address, l.Detail})
		default:
			r.Changes = append(r.Changes, planChange{l.Mark, l.Address, l.Detail, in.isDefaultLimit(l.Address)})
		}
	}
	for _, class := range a.held().classes() {
		if class.inPlanLines {
			continue
		}
		for _, name := range class.names {
			r.Kept = append(r.Kept, planKept{class.label + " " + name, "remove it with: " + class.remove(name)})
		}
	}
	for _, q := range a.Questions {
		switch q.Kind {
		case askPrice:
			r.Price = q.Cents
		case askFreeSlice:
			r.UseFree = true
		}
	}
	for _, x := range uniq(a.Removes) {
		r.Removes = append(r.Removes, guardAddress(x))
	}
	for _, x := range uniq(a.DataLoss) {
		r.DataLoss = append(r.DataLoss, guardAddress(x))
	}
	return r
}

// writePlanFile writes the plan's record for `drift apply <file>`.
func writePlanFile(path string, in *planInputs, a *platformPlan) error {
	raw, err := json.MarshalIndent(recordPlan(in, a), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// checkPlanFile holds an apply to the plan a file recorded: the same Driftfile
// and the same fingerprint, and then gives the answers it recorded. Anything that
// moved is a refusal, before anything is sent.
func checkPlanFile(rec planRecord, data []byte, a *platformPlan, answers *applyAnswers) error {
	switch {
	case rec.Slice != a.Slice:
		return fmt.Errorf("the plan file is for slice %q, and this Driftfile names %q; nothing was applied", rec.Slice, a.Slice)
	case rec.Driftfile != fileHash(data):
		return fmt.Errorf("the Driftfile changed after the plan was made; run `drift plan --out` again. Nothing was applied")
	case rec.Fingerprint != a.Fingerprint:
		return fmt.Errorf("slice %q, or a file the Driftfile names, changed after the plan was made; "+
			"run `drift plan --out` again. Nothing was applied", a.Slice)
	}
	if rec.Price >= 0 {
		answers.price = rec.Price
	}
	if rec.UseFree {
		answers.useFree = true
	}
	for _, r := range rec.Removes {
		answers.removes[r] = true
	}
	for _, l := range rec.DataLoss {
		answers.dataLoss[l] = true
	}
	return nil
}

// readPlanRecord reads a plan file `drift plan --out` wrote.
func readPlanRecord(path string) (planRecord, error) {
	raw, err := os.ReadFile(path) // #nosec G304 — a plan file the caller names
	if err != nil {
		return planRecord{}, fmt.Errorf("read the plan file: %w", err)
	}
	var rec planRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Version < 1 || rec.Version > planRecordVersion {
		return planRecord{}, fmt.Errorf("%s is not a plan file this CLI wrote (drift plan --out)", path)
	}
	if rec.Version != planRecordVersion {
		return planRecord{}, fmt.Errorf("%s was written by an earlier drift; run `drift plan --out` again. Nothing was applied", path)
	}
	return rec, nil
}

// isPlanFile reports whether apply's argument names a plan file rather than
// an environment: a .json name, or a file that exists. An environment's name
// is a slice-name fragment, which is never either.
func isPlanFile(arg string) bool {
	if strings.HasSuffix(arg, ".json") {
		return true
	}
	info, err := os.Stat(arg)
	return err == nil && !info.IsDir()
}
