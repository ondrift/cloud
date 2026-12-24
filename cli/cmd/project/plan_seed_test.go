package project

import (
	"strings"
	"testing"
)

// What the help says is what the plan prints.
func TestPlan_HelpSaysWhatItPrintsForASeedAndACacheEntry(t *testing.T) {
	help := GetPlanCmd().Long
	for _, want := range []string{
		"seed: 2 missing, 1 differs: apply writes 3 of 12",
		"differs: apply sets it again",
		"runs only while the database holds no data",
		"seed not compared",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("the plan's help does not say %q:\n%s", want, help)
		}
	}
}

// What apply does with a seeded collection is in its help.
func TestApply_HelpSaysASeedNeverDropsTheCollection(t *testing.T) {
	help := GetApplyCmd().Long
	for _, want := range []string{"never dropped", "by its _id"} {
		if !strings.Contains(help, want) {
			t.Errorf("apply's help does not say %q:\n%s", want, help)
		}
	}
}
