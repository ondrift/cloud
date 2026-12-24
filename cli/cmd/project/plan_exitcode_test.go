package project

import (
	"fmt"
	"strings"
	"testing"
)

// What a script reads from the status is in the plan's help: each status, and
// what it means.
func TestPlan_HelpSaysWhatEachExitStatusMeans(t *testing.T) {
	help := GetPlanCmd().Long
	for _, status := range []int{0, 1, 2, 3} {
		if !strings.Contains(help, fmt.Sprintf("%d when", status)) {
			t.Errorf("the plan's help does not say when --exit-code exits %d:\n%s", status, help)
		}
	}
	if !strings.Contains(help, "Without the flag a difference exits 0") {
		t.Errorf("the plan's help does not say that a difference exits 0 without the flag:\n%s", help)
	}
}

// A value that is not one of the four states is no match: a script reading it
// gets a failure.
func TestVerdict_ZeroVerdictExitsAsAFailure(t *testing.T) {
	err := Verdict{}.exitError()
	if err == nil {
		t.Fatal("a verdict with no state is a match to a script")
	}
	if got := exitStatusOf(err); got != 1 {
		t.Errorf("a verdict with no state exits %d, want 1", got)
	}
}
