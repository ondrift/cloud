package project

// plan.go — `drift plan`: what applying this Driftfile would do to the slice.
//
// The platform makes the plan (platform.go): it compares the file with the live
// slice, prices the shape and reaches a verdict. This reads what only this
// machine has, asks, and prints the answer. A slice that does not exist yet is
// "would create", priced.
//
// # Read-only
//
// A plan changes nothing: besides reads, its one request is POST
// /ops/slice/plan.
//
// # A match is a claim about every fact
//
// A fact the plan could not read is unread, and a plan with one is never a match.
// The verdict (verdict.go) is the one value that decides the plan's header, its
// closing line and the status `--exit-code` exits with, and VerdictUnread says
// what unread means.
//
// # What is left to a person, and what is held
//
// Two things are in the plan that apply does not change, and neither is a
// difference. A declared domain that is not live yet, or whose wildcard flag the
// slice holds the other way, is a line with no mark and a "Needs you" line. What
// the slice holds and the file does not name (unnamed.go) is a section the plan
// prints and a list `drift apply` closes with: apply removes none of it, because
// a slice can serve more than one project.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

// GetPlanCmd builds `drift plan`.
func GetPlanCmd() *cobra.Command {
	var (
		vars      []string
		secrets   []string
		noEnvFile bool
		outFile   string
		exitCode  bool
	)
	cmd := &cobra.Command{
		Use:   "plan [environment]",
		Short: "Show what applying the Driftfile would change on its slice, and what it would cost",
		Long: `Compare the Driftfile with the live slice and print every difference: what is
added, changed and removed, the monthly price before and after (quoted by the
platform), whether the slice restarts, and what data a removal could lose. Where
nothing is charged, it says what the slice would cost at today's prices instead:
an estimate, which nothing asks you to agree to.

Nothing is changed.

A plan ends one of four ways. The slice line at its top says which, and a plan
with nothing to apply says it again on its last line:

  create   the slice does not exist, and applying creates it
  differs  a line carries a mark, and applying adds, changes or removes
           something, or refuses
  unread   no line carries a mark, but a fact could not be read, so the plan
           says "Nothing differs in what could be read." and not that the slice
           is the file
  match    no line carries a mark and every fact was read: "Nothing to change."

A fact the plan could not read, such as the slice's sites and their digests,
secrets, keys, alerts, edge settings, deployed functions, seed documents or cache entries, or the build
of the project, is unread. The plan never takes it for a match: when nothing else
differs, its last line says so and lists each unread fact with why. A difference
found is a difference even when another fact is unread.

A value that is write-only by design (a secret, an API key, a gate password)
is not unread: the platform never gives it back, so the plan cannot compare the
value, and its line says what apply does with it.

A domain the file declares says where it stands: live, verified and not live
yet, not verified, or failed with the platform's reason. A domain that is not
live, and a domain whose wildcard flag the slice holds the other way from the
file (apply cannot change that: remove the domain, then apply), carry no mark and
are no difference. They are on the "Needs you" line, with what to run.

A collection the file seeds says which of its seed documents apply would write:
"seed: 12 documents, all present", or
"seed: 2 missing, 1 differs: apply writes 3 of 12" with the first five _ids. A
document differs when a field the seed names holds another value in the slice;
the _key the platform adds and a field the app wrote are no difference. Apply
writes each seed document by its _id and drops nothing, so the documents the app
added stay. The plan reads at most 2000 documents of a collection: a larger one
says "seed not compared" and is unread, because a plan that read part of it
cannot say that the rest agrees.

A cache entry the file declares is "present", "differs: apply sets it again" or
"missing", and its value is never printed. A SQL seed's line says that the seed
runs only while the database holds no data, which the plan cannot read, and is
no difference.

A domain or SQL database the slice holds and the file does not name is listed
under "Held, not in the file", with the command that removes it. Apply removes
none of them, because a slice can serve more than one project, and closes with
the same list. A site the file does not name is a "=" line: no command removes
a site yet.

Each line's mark says what apply does: "+" adds, "~" changes, "-" removes, "!"
refuses, "=" keeps (the slice holds it, the file does not name it, and apply
leaves it where it is), and no mark means nothing differs. A limit that says
"(default)" is one the file does not write.

A site the file declares is compared by the digest of its folder against the one
the slice recorded when the site was deployed: "unchanged (digest ab12…)", or
"files changed (digest ab12… → cd34…)", or "route /old → /new" when the slice
serves it at another route. A site the slice holds no digest for (one deployed
before the slice kept them, or a platform that does not list them) says "files
not compared" and is unread. Apply uploads a site only when its route or its
digest differs.

The platform makes the plan. It is sent the Driftfile, the files it names, the
digest of each function's code and each site's folder, and the variables the
file reads, and no other part of this terminal's environment.

A site whose earlier version was put back (drift canvas rollback) is published
again from its folder by the next apply, and the plan says so: "files changed
(digest ab12… → cd34…): the version put back on 2026-12-27 is replaced", or, for
a site the slice holds no digest for, "the version put back on 2026-12-27 is
replaced by the folder".

A script reads the verdict from the exit status with --exit-code: 0 when it is a
match, 2 when it is create or differs, 3 when it is unread, 1 when the plan
fails. Without the flag a difference exits 0. A domain that needs a person does
not change the status: the slice is still the file. When more than one applies,
the status is the first of 1, 2, 3 and 0, so a plan that has both changes and an
unread fact exits 2. The plan file's "unread" list tells the two apart.

--out writes the plan as JSON. "verdict" is one of the four words above;
"changes" holds the mark, address and detail of each line that apply acts on or
refuses, with "default": true on a limit the file does not write; "kept" holds
what apply leaves; "unread", "attention", "notes" (why apply would refuse),
"refusal" and "warnings" hold the text of each; "restart" says whether the slice
restarts. "removes" and "data_loss" are the addresses apply asks about. The file
is readable by you alone and holds the addresses the plan names, among them any
the slice allows in.`,
		Example: "  drift plan\n  drift plan staging\n  drift plan --var RESET_KEY=...\n  drift plan --exit-code",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o := PlanOptions{
				Variables: append(append([]string{}, vars...), secrets...),
				NoEnvFile: noEnvFile,
			}
			if len(args) == 1 {
				o.Environment = args[0]
			}

			in, a, err := readPlan(o, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			printPlan(os.Stdout, in, a)
			printPlanEnd(os.Stdout, a, len(in.c.WriteOnly) > 0)
			if outFile != "" {
				if err := writePlanFile(outFile, in, a); err != nil {
					return fmt.Errorf("write the plan file: %w", err)
				}
				fmt.Printf("  Plan written to %s: `drift apply %s` applies exactly this, or refuses if anything moved.\n\n", outFile, outFile)
			}
			if exitCode {
				return a.verdict().exitError()
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&outFile, "out", "", "Write the plan to this file, for `drift apply <file>` to apply exactly it")
	cmd.Flags().BoolVar(&exitCode, "exit-code", false, "Exit 0 when the plan is a match, 2 when it is create or differs, 3 when it is unread, 1 when it fails")
	cmd.Flags().StringArrayVar(&vars, "var", nil, "Set a variable env() reads: KEY=value (repeatable). Yields to the terminal's environment; beats the .env file.")
	cmd.Flags().StringArrayVar(&secrets, "secret", nil, "The same as --var.")
	cmd.Flags().BoolVar(&noEnvFile, "no-env-file", false, "Do not read the .env / .env.<env> file beside the Driftfile")
	return cmd
}

// ─── what the plan reads ────────────────────────────────────────────────────

// PlanOptions say which plan to read: the choices `drift plan` is given.
type PlanOptions struct {
	// Environment names the Driftfile environment to plan, or "" for the
	// default slice.
	Environment string
	// Variables are KEY=value settings for the variables the file reads, as
	// --var and --secret give them. They yield to the terminal's environment
	// and beat the .env file.
	Variables []string
	// NoEnvFile leaves the .env file beside the Driftfile unread.
	NoEnvFile bool
}

// readPlan is every plan's way in, for `drift plan` and for PlanVerdict: it reads
// the Driftfile in the working directory, sets the variables it reads, refreshes
// the schema, compiles the file and asks the platform for the plan. It returns
// what the plan was asked with and what was answered.
//
// The variables it set are reported to diag and the environment it plans to out.
// Two notices come from further down and go to stderr whatever out and diag are:
// the compiler's warnings about a queue no block declares, and the wait for a
// slice that is warming up.
//
// It leaves the process's active slice set to the file's, which is how every read
// names it; PlanVerdict puts the caller's slice back.
func readPlan(o PlanOptions, out, diag io.Writer) (*planInputs, *platformPlan, error) {
	path, err := requireDriftfile()
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(path) // #nosec G304 — the user's own manifest
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}

	sum, err := applyVariableSources(filepath.Dir(path), o.Variables, !o.NoEnvFile, o.Environment)
	if err != nil {
		return nil, nil, err
	}
	sum.reportTo(diag)

	common.RefreshDriftfileSchema()
	if !SchemaAvailable() {
		return nil, nil, ErrNoSchema
	}
	c, err := CompileDriftfileEnv(path, o.Environment)
	if err != nil {
		return nil, nil, err
	}
	if o.Environment != "" {
		fmt.Fprintf(out, "  %s environment %s → slice %s\n", common.Hint("·"), o.Environment, common.Highlight(c.Manifest.Name()))
	}

	in, err := preparePlan(path, data, c, o.Environment)
	if err != nil {
		return nil, nil, err
	}
	a, err := in.ask()
	if err != nil {
		return nil, nil, err
	}
	return in, a, nil
}

// deployedKeyOf is the key GET /ops/atomic reports a slot under, which is
// the booking key for everything but a queue Function.
func deployedKeyOf(bookingKey string) string {
	method, name, _ := strings.Cut(bookingKey, ":")
	return atomic_cmd.DeployedKey(method, name)
}

// ─── limits, as the plan prints them ────────────────────────────────────────

type planLimit struct {
	name   string
	at     func(*SliceConfig) *int
	format func(int) string
}

// planLimits is every scalar of the shape: the `limits` table, and the two counts
// the compiler derives.
func planLimits() []planLimit {
	out := []planLimit{
		{"slots", func(c *SliceConfig) *int { return &c.Atomic.MaxNumberOfFunctions }, func(v int) string { return fmt.Sprint(v) }},
		{"databases", func(c *SliceConfig) *int { return &c.Backbone.SQL.MaxDatabases }, func(v int) string { return fmt.Sprint(v) }},
	}
	for _, l := range shapeLimits {
		var f func(int) string
		switch l.unit {
		case unitSize:
			f = func(v int) string { return sizeLabel(v) }
		case unitSeconds:
			f = func(v int) string { return fmt.Sprintf("%ds", v) }
		case unitHours:
			f = func(v int) string { return fmt.Sprintf("%dh", v) }
		case unitDays:
			f = func(v int) string { return fmt.Sprintf("%dd", v) }
		default:
			f = func(v int) string { return fmt.Sprint(v) }
		}
		out = append(out, planLimit{"limits." + l.name, l.at, f})
	}
	return out
}

// LimitLine is one scalar of a compiled shape, named and formatted as the
// plan prints it.
type LimitLine struct {
	Name, Value string
}

// ShapeLimits is every scalar of a compiled shape that is not zero, as the
// plan prints it: the slot and database counts, then the `limits` table.
func ShapeLimits(c *Compiled) []LimitLine {
	var out []LimitLine
	for _, l := range planLimits() {
		if v := *l.at(&c.Shape); v != 0 {
			out = append(out, LimitLine{l.name, l.format(v)})
		}
	}
	return out
}

// guardAddress is what a removal or a data loss is named by on the command
// line: its address, without the explanation in brackets.
func guardAddress(s string) string { return strings.SplitN(s, " (", 2)[0] }
