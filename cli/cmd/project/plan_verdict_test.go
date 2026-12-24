package project

import (
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// What a plan concludes is one of four things: the slice would be created, the
// slice differs from the file, part of the slice could not be read, or the slice
// is the file. A plan that could not read a fact must not claim the last: "nothing
// to change" is a statement about everything, and a read that failed is not
// everything.

// exitStatusOf is the status the process exits with for the error a command
// returned, the function main exits with.
func exitStatusOf(err error) int { return common.ExitStatus(err) }

// The flag is in the plan's help, which is where a script's author looks for
// what each status means.
func TestPlan_ExitCodeIsInThePlanHelp(t *testing.T) {
	flag := GetPlanCmd().Flags().Lookup("exit-code")
	if flag == nil {
		t.Fatal("drift plan has no --exit-code")
	}
	if strings.TrimSpace(flag.Usage) == "" {
		t.Error("--exit-code says nothing in the plan's help")
	}
}
