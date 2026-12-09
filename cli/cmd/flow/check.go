package flow

// check.go — `drift flow check`: is this file a flow the platform will take?
//
// Two checks, in order. The first is made on this machine, against the flow format
// the platform serves and this machine keeps, and needs no account and no network:
// it finds a mistake in the shape of the file and names where it is. The second is
// the platform's own, for a person who is logged in: the rules that compare one
// part of the file with another, which only the platform holds. A check that was
// not made is said so, and is never reported as a pass.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ondrift/cloud/cli/cmd/project"
	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
)

func getCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check <file>",
		Short: "Check a flow file: its shape on this machine, then the platform's own rules",
		Long: "Checks a flow file against the format the platform serves, which this machine keeps, and names " +
			"each mistake by where it is in the file. Logged in, it then asks the platform whether the flow " +
			"could be deployed, and says what it makes of the function: how it is started, which secrets and " +
			"variables it reads, which hosts and slices it calls.\n\n" +
			"What it cannot say is whether the flow agrees with the function that names it in the Driftfile: " +
			"`drift file lint` and `drift plan` say that.",
		Example:      "  drift flow check flows/orders.flow.json",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCheck(cmd.OutOrStdout(), args[0])
		},
	}
}

func runCheck(out io.Writer, file string) error {
	raw, err := os.ReadFile(file) // #nosec G304 -- the file the person named
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}

	// 1. The shape, on this machine.
	problems, shapeErr := project.FlowShapeProblems(raw)
	machineHasNoFormat := errors.Is(shapeErr, project.ErrNoFlowSchema)
	if shapeErr != nil && !machineHasNoFormat {
		return shapeErr
	}
	if len(problems) > 0 {
		list := make([]string, len(problems))
		for i, p := range problems {
			list[i] = "  - " + p
		}
		return common.Failf(common.CodeFlowInvalid, "%s is not a valid flow:\n%s", file, strings.Join(list, "\n"))
	}

	// 2. The platform's.
	check, err := common.CheckFlowOnPlatform(raw, nil)
	if err != nil {
		if machineHasNoFormat {
			// Nothing has checked the file at all: this machine has no format and the
			// platform did not answer. That is no pass.
			return project.ErrNoFlowSchema
		}
		fmt.Fprintf(out, "%s %s has the shape of a flow.\n", common.Check(), file)
		fmt.Fprintf(out, "  The platform's own check was not made: %s\n", why(err))
		return nil
	}

	for _, p := range check.Problems {
		fmt.Fprintf(out, "  %s\n", common.DescribeFlowProblem(p))
	}
	if errs := check.Errors(); len(errs) > 0 {
		return common.Failf(common.CodeFlowInvalid, "%s cannot be deployed: the platform found %d %s.",
			file, len(errs), pluralWord(len(errs), "error", "errors"))
	}
	fmt.Fprintf(out, "%s %s is a valid flow%s.\n", common.Check(), file, describeDerived(check.Derived))
	for _, line := range readsLines(check.Derived) {
		fmt.Fprintf(out, "  %s\n", line)
	}
	return nil
}

// why says in one line why the platform's check did not run.
func why(err error) string {
	if common.CodeOf(err) == "DRIFT-1011" {
		return "you are not logged in. `drift account login` adds it"
	}
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// describeDerived is what the platform made of the flow, as a clause: its steps
// and what starts it.
func describeDerived(d *common.FlowDerived) string {
	if d == nil {
		return ""
	}
	how := map[string]string{
		"http": "a web request", "form": "a form", "queue": "a queue message", "cron": "a schedule",
	}[d.Trigger]
	if how == "" {
		return fmt.Sprintf(" of %d %s", d.Steps, pluralWord(d.Steps, "step", "steps"))
	}
	return fmt.Sprintf(" of %d %s, started by %s", d.Steps, pluralWord(d.Steps, "step", "steps"), how)
}

// readsLines lists what the flow reads and calls, which the function that names it
// has to declare or the slice has to allow.
func readsLines(d *common.FlowDerived) []string {
	if d == nil {
		return nil
	}
	var lines []string
	if len(d.Secrets) > 0 {
		lines = append(lines, fmt.Sprintf("reads the %s %s: the function declares them in its secrets",
			pluralWord(len(d.Secrets), "secret", "secrets"), strings.Join(d.Secrets, ", ")))
	}
	if len(d.Env) > 0 {
		lines = append(lines, fmt.Sprintf("reads the %s %s: the function declares them in its env",
			pluralWord(len(d.Env), "variable", "variables"), strings.Join(d.Env, ", ")))
	}
	if len(d.Hosts) > 0 {
		lines = append(lines, "calls "+strings.Join(d.Hosts, ", "))
	}
	if len(d.Links) > 0 {
		lines = append(lines, "calls the "+pluralWord(len(d.Links), "slice", "slices")+" "+strings.Join(d.Links, ", ")+", which this slice is linked to")
	}
	return lines
}
