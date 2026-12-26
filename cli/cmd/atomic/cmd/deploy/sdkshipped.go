package atomic_cmd

// sdkshipped.go — which Drift SDK a build put into its functions, for the build
// to say. A copied SDK is known by its release tag, a Go one by the module
// version go.mod requires, and one a package manager installed by the commit its
// lock file records.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var sdkShipped struct {
	sync.Mutex
	lines map[string]bool
}

var sdkLanguageNames = map[string]string{
	"go": "Go", "python": "Python", "node": "Node", "ruby": "Ruby", "php": "PHP", "rust": "Rust",
}

// NoteShippedSDK records that a build put the SDK named by ref into functions of
// language lang.
func NoteShippedSDK(lang, ref string) {
	sdkShipped.Lock()
	defer sdkShipped.Unlock()
	if sdkShipped.lines == nil {
		sdkShipped.lines = map[string]bool{}
	}
	sdkShipped.lines["Drift SDK in the "+sdkLanguageNames[lang]+" functions: "+ref] = true
}

// TakeShippedSDKs is one line for each SDK the builds noted since the last call,
// sorted.
func TakeShippedSDKs() []string {
	sdkShipped.Lock()
	defer sdkShipped.Unlock()
	out := make([]string, 0, len(sdkShipped.lines))
	for line := range sdkShipped.lines {
		out = append(out, line)
	}
	sort.Strings(out)
	sdkShipped.lines = nil
	return out
}

// vendoredSDKRef names the SDK a build copied from tag.
func vendoredSDKRef(tag string) string {
	switch {
	case strings.TrimSpace(os.Getenv("DRIFT_SDK_TAG")) != "":
		return tag + " (set by DRIFT_SDK_TAG)"
	case sdkSourceDir() != "":
		return "a local checkout (DRIFT_SDK_SOURCE)"
	}
	return tag
}

// noteInstalledSDK records the SDK a package manager installed under stageDir.
func noteInstalledSDK(lang, stageDir string) {
	ref := "installed by the package manager, which recorded no commit"
	if commit := installedSDKCommit(lang, stageDir); commit != "" {
		ref = "commit " + commit
	}
	NoteShippedSDK(lang, ref)
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// installedSDKCommit is the commit of the SDK the install under stageDir
// resolved, shortened, or "" when its records do not say.
func installedSDKCommit(lang, stageDir string) string {
	commit := ""
	switch lang {
	case "node":
		var lock struct {
			Packages map[string]struct {
				Resolved string `json:"resolved"`
			} `json:"packages"`
		}
		readJSON(filepath.Join(stageDir, "node_modules", ".package-lock.json"), &lock)
		_, commit, _ = strings.Cut(lock.Packages["node_modules/"+sdkModule["node"]].Resolved, "#")
	case "python":
		found, _ := filepath.Glob(filepath.Join(stageDir, "vendor", "drift_sdk-*.dist-info", "direct_url.json"))
		if len(found) == 1 {
			var direct struct {
				VCS struct {
					Commit string `json:"commit_id"`
				} `json:"vcs_info"`
			}
			readJSON(found[0], &direct)
			commit = direct.VCS.Commit
		}
	case "php":
		var lock struct {
			Packages []struct {
				Name   string `json:"name"`
				Source struct {
					Reference string `json:"reference"`
				} `json:"source"`
			} `json:"packages"`
		}
		readJSON(filepath.Join(stageDir, "composer.lock"), &lock)
		for _, p := range lock.Packages {
			if p.Name == sdkModule["php"] {
				commit = p.Source.Reference
			}
		}
	case "ruby":
		commit = lockedCommit(filepath.Join(stageDir, "Gemfile.lock"),
			regexp.MustCompile(`remote: https://github\.com/ondrift/cloud(?:\.git)?\n\s+revision: ([0-9a-f]{40})`))
	case "rust":
		commit = lockedCommit(filepath.Join(stageDir, "Cargo.lock"),
			regexp.MustCompile(`name = "drift-sdk"\nversion = "[^"]*"\nsource = "git\+https://github\.com/ondrift/cloud[^#"]*#([0-9a-f]{40})"`))
	}
	if !commitRe.MatchString(commit) {
		return ""
	}
	return commit[:12]
}

func readJSON(path string, into any) {
	data, err := os.ReadFile(path) // #nosec G304 -- a record this build's own install wrote
	if err == nil {
		_ = json.Unmarshal(data, into)
	}
}

func lockedCommit(path string, re *regexp.Regexp) string {
	data, err := os.ReadFile(path) // #nosec G304 -- a lock file this build's own install wrote
	if err != nil {
		return ""
	}
	if m := re.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}
