package project

import (
	"strings"
	"testing"
)

const identityFile = `variable "m" { default = "32MiB" }
slice "prorata" {}
environment "staging" {}
environment "prod" {}
environment "demo" {
  slice = "prorata-demo-box"
}
`

// The slice block's label is the identity.
func TestSliceIdentity_TheSliceBlockIsTheIdentity(t *testing.T) {
	withRealSchema(t)
	if m := planManifest(t, identityFile); m.Name() != "prorata" {
		t.Errorf("Name() = %q, want prorata", m.Name())
	}
}

// Every environment's slice is named by the compile: the default slice, a
// derived `<slice>-<env>`, production's bare name, and one an environment names.
func TestSliceIdentity_EachEnvironmentNamesItsSlice(t *testing.T) {
	withRealSchema(t)
	path := writeDriftfile(t, identityFile)
	for env, want := range map[string]string{
		"":        "prorata",
		"staging": "prorata-staging",
		"prod":    "prorata",
		"demo":    "prorata-demo-box",
	} {
		c, err := CompileDriftfileEnv(path, env)
		if err != nil {
			t.Fatalf("compile %q: %v", env, err)
		}
		if c.Manifest.Name() != want {
			t.Errorf("environment %q: the compile names %q, want %q", env, c.Manifest.Name(), want)
		}
	}
}

// The derived slice name never appears in the file, so nothing but the compile
// catches a long name plus `-staging` going over 32 characters.
//
// NamePattern reading a key that stopped existing would return nil and turn this
// guard into a silent skip, which is the failure mode being pinned.
func TestSliceIdentity_ADerivedNameOverTheLimitIsRefused(t *testing.T) {
	withRealSchema(t)
	if NamePattern() == nil {
		t.Fatal("NamePattern() is nil against this machine's schema, so the derived-name " +
			"check is skipped entirely rather than failed")
	}
	long := strings.Repeat("a", 28) // 28 + len("-staging") = 36, over the 32 limit
	path := writeDriftfile(t, "slice \""+long+"\" {}\nenvironment \"staging\" {}\n")
	if _, err := CompileDriftfileEnv(path, "staging"); err == nil || !strings.Contains(err.Error(), "not a slice name") {
		t.Fatalf("a derived slice name of %d characters: got %v", len(long)+len("-staging"), err)
	}

	// The control: the same file's own slice, and a short name's environment,
	// compile, so the guard is refusing length rather than everything.
	if _, err := CompileDriftfileEnv(path, ""); err != nil {
		t.Errorf("the default slice of the same file was refused: %v", err)
	}
	if _, err := CompileDriftfileEnv(writeDriftfile(t, identityFile), "staging"); err != nil {
		t.Errorf("prorata-staging is 15 characters and must be accepted: %v", err)
	}
}
