package account

import (
	"strings"
	"testing"
)

// A username is public and kept for good, so the person is told before they are
// asked for one. The command stops at the weak password, before any request.
func TestAccountCreate_SaysWhereAUsernameShowsBeforeAskingForIt(t *testing.T) {
	out := captureStdout(t, func() {
		cmd := GetCreateCmd()
		cmd.SetArgs([]string{"--email", "a@example.com", "--password", "short"})
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		if err := cmd.Execute(); err == nil {
			t.Error("a five-character password was taken")
		}
	})
	note := strings.Index(out, "part of the free address")
	prompt := strings.Index(out, "Username: ")
	if note < 0 || prompt < 0 || note > prompt {
		t.Errorf("the note does not come before the prompt:\n%s", out)
	}
}
