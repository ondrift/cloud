package project

import (
	"strings"
	"testing"
)

// A fact the plan could not read is unread and never a match, and a value that
// is write-only by design is not unread: the help says both, once.
func TestPlan_HelpSaysWhatIsUnreadAndWhatIsNot(t *testing.T) {
	help := GetPlanCmd().Long
	for _, want := range []string{
		"could not read",
		"never takes it for a match",
		"is not unread",
		"write-only",
	} {
		if n := strings.Count(help, want); n != 1 {
			t.Errorf("the plan's help says %q %d times, want once:\n%s", want, n, help)
		}
	}
}
