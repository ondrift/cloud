package project

// What the CLI makes of the platform's plan: what the plan file holds for a
// script, one name for a flow, the kept mark and the default limits.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
)

// flowSwapPlan is the plan of a file that replaces one flow by another and no
// longer names a site: the platform's lines say "flow" and its removals
// "function" for the slot that goes.
const flowSwapPlan = `{"slice":"fxevm-testnode","verdict":"differs","fingerprint":"fp-1",
 "lines":[{"mark":"+","address":"flow POST /new","detail":"books 16MiB, and deploys"},
          {"mark":"-","address":"flow POST /old","detail":"deployed flow, triggers and history are deleted"},
          {"mark":"-","address":"site /docs","detail":"still served: no drift command removes a site yet"},
          {"mark":"+","address":"limits.requests_per_minute","detail":"60"},
          {"mark":"+","address":"limits.backup_retention","detail":"1d"},
          {"mark":" ","address":"queue txs","detail":"unchanged"}],
 "price":"","restart":"yes: the slice restarts once,\n            which means a few seconds of errors",
 "removes":["function POST /old"],"data_loss":[],
 "questions":[{"kind":"remove","address":"function POST /old"}],
 "unread":["secrets could not be read"],"notes":[],"warnings":["a warning"],
 "held":{"databases":["ledger"],"domains":[],"sites":["docs"]}}`

func readPlanJSON(t *testing.T, path string) planRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r planRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPlanFile_HoldsWhatThePlanSays(t *testing.T) {
	f := &scripted{run: ranOnce, answer: flowSwapPlan}
	scriptedIn(t, f, nil)
	r := readPlanJSON(t, planFileIn(t))

	if r.Version != 2 || r.Verdict != VerdictDiffers {
		t.Errorf("version %d, verdict %q", r.Version, r.Verdict)
	}
	var changed []string
	for _, c := range r.Changes {
		changed = append(changed, c.Mark+" "+c.Address)
	}
	want := []string{"+ flow POST /new", "- flow POST /old", "+ limits.requests_per_minute", "+ limits.backup_retention"}
	if !slices.Equal(changed, want) {
		t.Errorf("changes %q, want %q", changed, want)
	}
	var kept []string
	for _, k := range r.Kept {
		kept = append(kept, k.Address)
	}
	if !slices.Equal(kept, []string{"site /docs", "sql database ledger"}) {
		t.Errorf("kept %q", kept)
	}
	if !slices.Equal(r.Unread, []string{"secrets could not be read"}) || !slices.Equal(r.Warnings, []string{"a warning"}) {
		t.Errorf("unread %q, warnings %q", r.Unread, r.Warnings)
	}
	if r.Restart != "yes: the slice restarts once, which means a few seconds of errors" {
		t.Errorf("restart %q", r.Restart)
	}
	if !slices.Equal(r.Removes, []string{"flow POST /old"}) {
		t.Errorf("removes %q", r.Removes)
	}
}

func TestPlan_AFlowHasOneNameAndAKeptSiteItsOwnMark(t *testing.T) {
	f := &scripted{run: ranOnce, answer: flowSwapPlan}
	scriptedIn(t, f, nil)
	out, err := planOutput(t, "--no-env-file")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "function POST /old") {
		t.Errorf("the plan calls a flow a function:\n%s", out)
	}
	for _, want := range []string{
		"Removes   flow POST /old",
		`--approve-remove "flow POST /old"`,
		"= site /docs",
		"= sql database ledger",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "- site /docs") {
		t.Errorf("a site that stays is marked as removed:\n%s", out)
	}
}

// A limit the file writes is not a default, and one it leaves out is.
func TestPlan_ADefaultLimitSaysSo(t *testing.T) {
	f := &scripted{run: ranOnce, answer: flowSwapPlan}
	scriptedIn(t, f, func(s string) string {
		return strings.Replace(s, "    backup_retention     = \"3d\"\n", "", 1)
	})
	path := filepath.Join(t.TempDir(), "plan.json")
	out, err := planOutput(t, "--no-env-file", "--out", path)
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	defaults := map[string]bool{}
	for _, c := range readPlanJSON(t, path).Changes {
		if strings.HasPrefix(c.Address, "limits.") {
			defaults[c.Address] = c.Default
		}
	}
	if defaults["limits.requests_per_minute"] || !defaults["limits.backup_retention"] {
		t.Errorf("defaults %v:\n%s", defaults, out)
	}
	if !strings.Contains(out, "1d  (default)") || strings.Contains(out, "60  (default)") {
		t.Errorf("the printed plan marks the wrong limits:\n%s", out)
	}
}

// A plan file an earlier drift wrote names a flow's slot "function", holds
// nothing of what the plan says, and applies.
func TestPlanFile_AFileThatNamesAFlowAsAFunctionApplies(t *testing.T) {
	f := &scripted{run: ranOnce, answer: flowSwapPlan}
	scriptedIn(t, f, nil)
	raw, err := os.ReadFile("Driftfile")
	if err != nil {
		t.Fatal(err)
	}
	old := `{"version":2,"slice":"fxevm-testnode","driftfile_sha256":"` + fileHash(raw) + `",
	 "fingerprint":"fp-1","price_monthly_cents":-1,"removes":["function POST /old"],"data_loss":[]}`
	if err := os.WriteFile("plan.json", []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runApplyTest(t, noAnswers(), "plan.json"); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(f.applies) != 1 {
		t.Fatalf("applied %d times", len(f.applies))
	}
}

func TestPlan_AMatchSaysWriteOnlyValuesAreSentAgain(t *testing.T) {
	f := &scripted{answer: `{"slice":"fxevm-testnode","verdict":"match","fingerprint":"fp-1","lines":[],"restart":"no"}`}
	scriptedIn(t, f, nil)
	out, err := planOutput(t, "--no-env-file")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Nothing to change.") || !strings.Contains(out, "cannot be compared") {
		t.Errorf("a match of a file with secrets:\n%s", out)
	}
}

// The build says which SDK it put into the functions.
func TestApply_TheBuildSaysWhichSDKItShipped(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)
	previous := buildBackend
	t.Cleanup(func() { buildBackend = previous })
	buildBackend = func(el atomic_cmd.Backend, digest string, keep atomic_cmd.SlotSink) error {
		atomic_cmd.NoteShippedSDK("go", "v0.18.0")
		return previous(el, digest, keep)
	}
	out, err := runApplyTest(t, allAgreed(), "")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Drift SDK in the Go functions: v0.18.0") {
		t.Errorf("the build does not say which SDK it shipped:\n%s", out)
	}
}

func TestCompile_AParameterAsTheFirstPartOfARouteSaysWhy(t *testing.T) {
	withRealSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\natomic {\n  backend \"a\" {\n    dir = \".\"\n"+
		"    function \"GET /:id\" {\n      handler = \"h\"\n      memory = \"16MiB\"\n    }\n  }\n}\n"))
	if err == nil || !strings.Contains(err.Error(), "a parameter cannot be the first part of a route") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlan_HelpSaysWhichExitStatusWins(t *testing.T) {
	help := strings.Join(strings.Fields(GetPlanCmd().Long), " ")
	if !strings.Contains(help, "the status is the first of 1, 2, 3 and 0") {
		t.Errorf("the help does not define the precedence:\n%s", help)
	}
}
