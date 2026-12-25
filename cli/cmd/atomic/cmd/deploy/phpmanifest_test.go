package atomic_cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	atomic_cmd_new "github.com/ondrift/cloud/cli/cmd/atomic/cmd/new"
	atomic_common "github.com/ondrift/cloud/cli/cmd/atomic/common"
)

// Composer finds the SDK as a branch alone, because it reads no version in a tag
// named sdk/vX.Y.Z, and it installs a branch only where the requirement carries
// @dev. The manifest `drift atomic new` writes and the one a refused deploy tells
// a person to paste both have to say so, or the first package added beside the
// SDK fails the install.
func TestThePHPManifestsLetComposerTakeABranch(t *testing.T) {
	const want = "*@dev"

	_, scaffold := atomic_cmd_new.Manifest("php", "probe")
	var manifest struct {
		Require map[string]string `json:"require"`
	}
	if err := json.Unmarshal([]byte(scaffold), &manifest); err != nil {
		t.Fatalf("the scaffolded composer.json is not JSON: %v", err)
	}
	if got := manifest.Require["ondrift/sdk"]; got != want {
		t.Errorf("the scaffolded composer.json asks for the SDK as %q, want %q", got, want)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "h.php"), []byte("<?php\nuse Drift\\Backbone;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := atomic_common.VerifySDKManifest(dir, "php")
	if err == nil || !strings.Contains(err.Error(), `"ondrift/sdk": "`+want+`"`) {
		t.Errorf("the refusal does not show the SDK as %q: %v", want, err)
	}
}
