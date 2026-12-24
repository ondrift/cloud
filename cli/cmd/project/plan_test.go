package project

import (
	"os"
	"path/filepath"
	"testing"
)

// inFixture makes a copy of the fxevm fixture, edited by edit, the working
// directory, with the file's write-only values set.
func inFixture(t *testing.T, edit func(string) string) {
	t.Helper()
	withRealSchema(t)
	dir := t.TempDir()
	src := filepath.Join(mustAbs(t, "testdata"), "fxevm")
	if err := copyTree(src, dir); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		path := filepath.Join(dir, "Driftfile")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(edit(string(raw))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	t.Setenv("RESET_KEY", "reset-key-4321")
	t.Setenv("EXPLORER_PASS", "explorer-pass")
	t.Setenv("DRIFT_SLICE", "")
}

// ─── helpers ────────────────────────────────────────────────────────────────

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// planOutput runs `drift plan` with args and returns what it printed.
func planOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() {
		cmd := GetPlanCmd()
		cmd.SetArgs(args)
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		err = cmd.Execute()
	})
	return out, err
}
