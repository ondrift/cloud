package project

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// planFileIn writes the plan file of f's plan and answers its path.
func planFileIn(t *testing.T, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.json")
	out, err := planOutput(t, append([]string{"--no-env-file", "--out", path}, args...)...)
	if err != nil {
		t.Fatalf("plan --out: %v", err)
	}
	if !strings.Contains(out, "Plan written to "+path) {
		t.Errorf("the plan does not say it wrote the file:\n%s", out)
	}
	return path
}

// A plan file carries the answers of the plan a person reviewed, so its apply asks
// nothing. It holds no value of a variable.
func TestPlanFile_AppliesWithTheAnswersItRecords(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)
	path := planFileIn(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"reset-key-4321", "explorer-pass"} {
		if strings.Contains(string(raw), value) {
			t.Errorf("the plan file holds a variable's value")
		}
	}

	if out, err := runApplyTest(t, noAnswers(), path); err != nil {
		t.Fatalf("apply plan.json: %v\n%s", err, out)
	}
	if len(f.applies) != 1 {
		t.Fatalf("applied %d times", len(f.applies))
	}
}

// What moved since the plan refuses the file before anything is sent, and says
// how to plan again.
func TestPlanFile_IsRefusedWhenAnythingMoved(t *testing.T) {
	for name, tc := range map[string]struct {
		move func(t *testing.T, f *scripted)
		want string
	}{
		"the Driftfile": {func(t *testing.T, _ *scripted) {
			raw, err := os.ReadFile("Driftfile")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("Driftfile", append(raw, []byte("\n# an edit\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "the Driftfile changed after the plan was made"},
		"the slice": {func(_ *testing.T, f *scripted) {
			f.answer = strings.Replace(scriptedPlan, `"fp-1"`, `"fp-2"`, 1)
		}, `slice "fxevm-testnode", or a file the Driftfile names, changed after the plan was made`},
		"which slice it is": {func(_ *testing.T, f *scripted) {
			f.answer = strings.Replace(scriptedPlan, `"slice":"fxevm-testnode"`, `"slice":"another"`, 1)
		}, `the plan file is for slice "fxevm-testnode"`},
	} {
		t.Run(name, func(t *testing.T) {
			f := &scripted{run: ranOnce}
			scriptedIn(t, f, nil)
			path := planFileIn(t)
			tc.move(t, f)
			_, err := runApplyTest(t, noAnswers(), path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q: %v", tc.want, err)
			}
			if len(f.applies) != 0 {
				t.Error("something was sent")
			}
		})
	}
}

// A plan file names the environment it was made for, and its apply needs no
// second mention of it. The status of --exit-code does not keep it from being
// written.
func TestPlanFile_CarriesItsEnvironmentAndIsWrittenWithExitCode(t *testing.T) {
	f := &scripted{run: ranOnce, answer: strings.Replace(scriptedPlan, `"slice":"fxevm-testnode"`, `"slice":"fxevm-testnode-staging"`, 1)}
	scriptedIn(t, f, withEnvironments(""))
	path := planFileIn(t, "staging")
	if _, err := runApplyTest(t, noAnswers(), path); err != nil {
		t.Fatalf("apply plan.json: %v", err)
	}
	if len(f.applies) != 1 || f.applies[0].Slice != "fxevm-testnode-staging" || f.applies[0].Environment != "staging" {
		t.Fatalf("the plan file's environment was not the one applied: %d applies", len(f.applies))
	}

	_, err := planOutput(t, "--no-env-file", "--exit-code", "--out", "with-status.json", "staging")
	if exitStatusOf(err) != 2 {
		t.Errorf("a plan that differs exits %d, want 2", exitStatusOf(err))
	}
	if _, err := os.Stat("with-status.json"); err != nil {
		t.Errorf("the plan file is not written: %v", err)
	}
}

// At a terminal each question is asked and answered on its own: a yes to one is
// not a yes to another, and a loss of data takes the resource's name and no yes.
func TestApply_EachQuestionIsAskedOnItsOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		typed   string
		missing string
	}{
		"all agreed":               {"y\nyes\nqueue old\n", ""},
		"the price refused":        {"n\ny\nqueue old\n", "--approve-price 768"},
		"the removal refused":      {"y\n\nqueue old\n", `--approve-remove "function GET /old"`},
		"a yes to a loss of data":  {"y\ny\ny\n", `--allow-data-loss "queue old"`},
		"nobody answers after two": {"y\ny\n", `--allow-data-loss "queue old"`},
	} {
		t.Run(name, func(t *testing.T) {
			f := &scripted{run: ranOnce}
			scriptedIn(t, f, nil)
			var out strings.Builder
			var err error
			captureStdout(t, func() {
				err = runApply(applyOptions{noEnvFile: true, answers: noAnswers(), ask: true, out: &out, in: strings.NewReader(tc.typed)})
			})
			for _, want := range []string{"Agree to €7.68 a month?", "Remove function GET /old", `Type "queue old" to agree`} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("not asked %q:\n%s", want, out.String())
				}
			}
			if tc.missing == "" {
				if err != nil || len(f.applies) != 1 {
					t.Fatalf("agreed to and not applied: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.missing) || strings.Count(err.Error(), "--a") != 1 {
				t.Errorf("want only %q unanswered: %v", tc.missing, err)
			}
			if len(f.applies) != 0 {
				t.Error("something was sent")
			}
		})
	}
}

// A price agreed to with a flag is the one the platform quoted, or nothing is sent.
func TestApply_AnotherPriceThanTheQuotedOneIsRefused(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	a := allAgreed()
	a.price = 700
	_, err := runApplyTest(t, a, "")
	if err == nil || !strings.Contains(err.Error(), "quotes €7.68 a month for this shape, not the €7.00 agreed to") || len(f.applies) != 0 {
		t.Fatalf("%v, %d applies", err, len(f.applies))
	}
}

const newSlicePlan = `{"slice":"fxevm-testnode","verdict":"create","fingerprint":"fp-1",
 "lines":[{"mark":"+","address":"queue txs","detail":"16MiB"}],"price":"free","restart":"no",
 "questions":[{"kind":"use_free_slice"}]}`

// A new slice that fits the free grant is asked about in the platform's numbers. A
// no plans it again as a priced one.
func TestApply_ANewSliceAsksForAFreeOne(t *testing.T) {
	held := FreeSlots{Limit: 3, Held: []FreeSliceRef{{Name: "first", Slot: 1}}}
	was := fetchFreeSlots
	t.Cleanup(func() { fetchFreeSlots = was })
	fetchFreeSlots = func() (FreeSlots, error) { return held, nil }

	f := &scripted{answer: newSlicePlan, run: ranOnce}
	scriptedIn(t, f, nil)
	_, err := runApplyTest(t, noAnswers(), "")
	if err == nil || !strings.Contains(err.Error(), "--use-free-slice") || len(f.applies) != 0 {
		t.Fatalf("without a terminal: %v", err)
	}

	var out strings.Builder
	captureStdout(t, func() {
		err = runApply(applyOptions{noEnvFile: true, answers: noAnswers(), ask: true, out: &out, in: strings.NewReader("n\n")})
	})
	if !strings.Contains(out.String(), "You have 1 of 3 free slices — make this the 2nd?") || !strings.Contains(out.String(), "Then it is a priced slice") {
		t.Errorf("not asked in the platform's numbers:\n%s", out.String())
	}
	if last := f.plans[len(f.plans)-1]; !last.DeclinedFree {
		t.Errorf("a no was not planned as a priced slice: %v", err)
	}

	// None is open: refused, naming the ones held.
	held.Held = append(held.Held, FreeSliceRef{Name: "second", Slot: 2}, FreeSliceRef{Name: "third", Slot: 3})
	f.answer = strings.Replace(newSlicePlan, `[{"kind":"use_free_slice"}]`, `[],"free":"it fits the free slice, and you hold all 3"`, 1)
	_, err = runApplyTest(t, noAnswers(), "")
	if err == nil || !strings.Contains(err.Error(), "you hold all 3") || !strings.Contains(err.Error(), "second") || len(f.applies) != 0 {
		t.Errorf("a full account: %v", err)
	}
}

// Where the platform takes no payment a plan says nothing of a price or a free
// slice: a new slice is applied with nothing asked, and the plan prints neither.
func TestApply_ANewSliceIsAskedNothingWhereNobodyPays(t *testing.T) {
	f := &scripted{run: ranOnce, answer: `{"slice":"fxevm-testnode","verdict":"create","fingerprint":"fp-1",
 "lines":[{"mark":"+","address":"queue txs","detail":"16MiB"}],"price":"","restart":"no","questions":[]}`}
	scriptedIn(t, f, nil)
	out, err := runApplyTest(t, noAnswers(), "")
	if err != nil || len(f.applies) != 1 {
		t.Fatalf("%v, %d applies", err, len(f.applies))
	}
	if strings.Contains(out, "Price") || strings.Contains(out, "Free ") {
		t.Errorf("the plan speaks of money:\n%s", out)
	}
}

// PlanVerdict is what the plan concludes, printed to nobody, and it leaves the
// slice the caller has active as it was.
func TestPlanVerdict_IsWhatThePlanConcludes(t *testing.T) {
	for state, header := range map[VerdictState]string{
		VerdictCreate: "+ create", VerdictDiffers: "~ change", VerdictUnread: "unchanged (not fully read)", VerdictMatch: "unchanged",
	} {
		t.Run(string(state), func(t *testing.T) {
			f := &scripted{answer: strings.Replace(scriptedPlan, `"verdict":"differs"`, `"verdict":"`+string(state)+`"`, 1)}
			scriptedIn(t, f, nil)
			t.Setenv(common.SliceEnv, "the-callers-slice")
			v, err := PlanVerdict(PlanOptions{NoEnvFile: true}, io.Discard)
			if err != nil || v.State != state || v.State.header() != header {
				t.Errorf("%+v, %v", v, err)
			}
			if got := os.Getenv(common.SliceEnv); got != "the-callers-slice" {
				t.Errorf("the caller's slice is %q", got)
			}
		})
	}
}

// Everything that can refuse a file without the network does so before the
// platform is asked anything.
func TestApply_AFileThatCannotBeAppliedAsksThePlatformNothing(t *testing.T) {
	const gate = "\n  site_auth {\n    paths = [\"*\"]\n    user \"alice\" { password = env(\"ALICE\") }\n    user \"bob\" { password = env(\"BOB\") }\n  }\n"
	edge := func(body string) string { return "slice \"demo\" {}\nedge {" + body + "}\n" }
	for name, tc := range map[string]struct {
		file  string
		alice *string
		want  string
	}{
		"a link to itself":  {edge("\n  links = [\"billing\", \"demo\"]\n"), nil, `edge.links names "demo", the slice this file is applied to`},
		"an unset password": {edge(gate), nil, "$ALICE, which is not set"},
		"an empty password": {edge(gate), new(string), "$ALICE, which is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &scripted{}
			scriptedIn(t, f, func(string) string { return tc.file })
			t.Setenv("BOB", "bob-secret")
			if tc.alice != nil {
				t.Setenv("ALICE", *tc.alice)
			}
			_, err := runApplyTest(t, noAnswers(), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "bob-secret") {
				t.Errorf("want %q: %v", tc.want, err)
			}
			if len(f.plans)+len(f.applies) != 0 {
				t.Error("the platform was asked")
			}
		})
	}
}

// Two sites on one slug overwrite each other on the slice, so the file is refused;
// one that names no path is the root.
func TestCanvasSites_RefusesTwoOnOneSlug(t *testing.T) {
	sites := func(entries ...any) *Manifest {
		return &Manifest{slice: Node{"name": "demo", "canvas": map[string]any{"sites": entries}}}
	}
	got, err := canvasSites(sites("public", map[string]any{"dir": "admin", "path": "/admin"}))
	if err != nil || len(got) != 2 || got[0] != (canvasSite{"public", "/", "default"}) || got[1] != (canvasSite{"admin", "/admin", "admin"}) {
		t.Errorf("%+v, %v", got, err)
	}
	_, err = canvasSites(sites(map[string]any{"dir": "a", "path": "/admin"}, map[string]any{"dir": "b", "path": "/admin/"}))
	if err == nil || !strings.Contains(err.Error(), `"admin" is served by 2 sites`) {
		t.Errorf("two sites on one slug: %v", err)
	}
}
