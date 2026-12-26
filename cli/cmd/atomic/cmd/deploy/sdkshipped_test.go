package atomic_cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A copied SDK is named by its release, and by what set it when something did.
func TestVendorDriftSDK_NotesWhatItShipped(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sdk", "python"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sdk", "python", "drift.py"), []byte("# sdk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DRIFT_SDK_SOURCE", root)
	TakeShippedSDKs()

	for tag, want := range map[string]string{
		"":            "Drift SDK in the Python functions: a local checkout (DRIFT_SDK_SOURCE)",
		"sdk/v0.18.0": "Drift SDK in the Python functions: sdk/v0.18.0 (set by DRIFT_SDK_TAG)",
	} {
		t.Setenv("DRIFT_SDK_TAG", tag)
		if err := vendorDriftSDK("python", t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if got := TakeShippedSDKs(); !slices.Equal(got, []string{want}) {
			t.Errorf("DRIFT_SDK_TAG=%q noted %q, want %q", tag, got, want)
		}
	}
}

// Each package manager records the commit it resolved, and a record that does
// not say gives no commit.
func TestInstalledSDKCommit_ReadsEachLockFile(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for lang, file := range map[string]struct{ path, body string }{
		"node": {"node_modules/.package-lock.json",
			`{"packages":{"node_modules/@ondrift/sdk":{"resolved":"git+ssh://git@github.com/ondrift/cloud.git#` + sha + `"}}}`},
		"python": {"vendor/drift_sdk-0.18.0.dist-info/direct_url.json", `{"vcs_info":{"vcs":"git","commit_id":"` + sha + `"}}`},
		"php":    {"composer.lock", `{"packages":[{"name":"ondrift/sdk","source":{"reference":"` + sha + `"}}]}`},
		"ruby":   {"Gemfile.lock", "GIT\n  remote: https://github.com/ondrift/cloud\n  revision: " + sha + "\n  glob: sdk/ruby/*.gemspec\n"},
		"rust": {"Cargo.lock", "[[package]]\nname = \"drift-sdk\"\nversion = \"0.18.0\"\nsource = \"git+https://github.com/ondrift/cloud#" +
			sha + "\"\n"},
	} {
		dir := t.TempDir()
		if got := installedSDKCommit(lang, dir); got != "" {
			t.Errorf("%s: no record gave %q", lang, got)
		}
		path := filepath.Join(dir, filepath.FromSlash(file.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := installedSDKCommit(lang, dir); got != sha[:12] {
			t.Errorf("%s: commit %q, want %q", lang, got, sha[:12])
		}
	}
}
