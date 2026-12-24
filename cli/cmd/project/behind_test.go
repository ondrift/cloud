package project

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

const behindJSON = `{"base":5,"current":7,"changes":[
 {"address":"nosql orders","change":"changed","version":7,"actor":"ben","at":"2026-12-24T10:30:00Z"},
 {"address":"queue txs","change":"added","version":6,"actor":"ana","at":"2026-12-23T09:00:00Z"}]}`

// behindSlice is a slice two versions ahead of the Driftfile in the working
// directory.
func behindSlice(t *testing.T) *scripted {
	t.Helper()
	f := &scripted{run: ranOnce, answer: strings.Replace(scriptedPlan, `"fingerprint":"fp-1",`, `"fingerprint":"fp-1","version":7,"behind":`+behindJSON+`,`, 1)}
	scriptedIn(t, f, nil)
	if err := writeBaseVersion("fxevm-testnode", driftfileName, 5, []byte("the file at version 5")); err != nil {
		t.Fatal(err)
	}
	return f
}

// saysWhoChangedWhat fails unless said names each changed block, who changed it
// and when.
func saysWhoChangedWhat(t *testing.T, said string) {
	t.Helper()
	for _, want := range []string{
		"nosql orders  changed, version 7, ben, 2026-12-24 10:30 UTC",
		"queue txs     added, version 6, ana, 2026-12-23 09:00 UTC",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("it does not say %q:\n%s", want, said)
		}
	}
}

func TestPlatformApply_AFileBehindTheSliceIsRefusedWithWhoChangedWhat(t *testing.T) {
	f := behindSlice(t)
	_, err := runApplyTest(t, allAgreed(), "")
	if err == nil {
		t.Fatal("a file that is behind was applied")
	}
	saysWhoChangedWhat(t, err.Error())
	for _, want := range []string{"nothing was applied", "at version 7, and yours is based on version 5", "`drift file pull`", "`drift apply --force`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q:\n%v", want, err)
		}
	}
	if len(f.plans) != 1 || f.plans[0].BaseVersion != 5 {
		t.Errorf("asked %d plans, the first of base %d", len(f.plans), f.plans[0].BaseVersion)
	}
	if len(f.applies) != 0 {
		t.Error("something was sent")
	}
	if rec, _ := readBaseVersion("fxevm-testnode", driftfileName); rec.Version != 5 {
		t.Errorf("a refused apply left the record at version %d", rec.Version)
	}
}

func TestPlatformApply_ForceAppliesOverNewerVersions(t *testing.T) {
	f := behindSlice(t)
	var err error
	out := captureStdout(t, func() {
		err = runApply(applyOptions{noEnvFile: true, answers: allAgreed(), force: true, out: os.Stdout, in: strings.NewReader("")})
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	saysWhoChangedWhat(t, out)
	if len(f.applies) != 1 || !f.applies[0].Force || f.applies[0].BaseVersion != 5 || f.applies[0].Redeploy {
		t.Fatalf("sent %d applies", len(f.applies))
	}
}

// --force on a slice that is not ahead applies as without it, and says that
// deploying everything again is another flag.
func TestPlatformApply_ForceOnASliceThatIsNotAheadPointsAtRedeploy(t *testing.T) {
	f := &scripted{run: ranOnce}
	scriptedIn(t, f, nil)
	var err error
	out := captureStdout(t, func() {
		err = runApply(applyOptions{noEnvFile: true, answers: allAgreed(), force: true, out: os.Stdout, in: strings.NewReader("")})
	})
	if err != nil || len(f.applies) != 1 {
		t.Fatalf("%d applies: %v", len(f.applies), err)
	}
	if !strings.Contains(out, "--force changes nothing here") || !strings.Contains(out, "--redeploy deploys everything again") {
		t.Errorf("it does not point at --redeploy:\n%s", out)
	}
}

// Somebody applies between the plan and the send: the platform's refusal carries
// what changed, and is told as the plan's is.
func TestPlatformApply_ASliceThatMovedOnBeforeTheSendIsToldAsBehind(t *testing.T) {
	f := &scripted{onApply: func(w http.ResponseWriter, _ *scripted) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"the slice's Driftfile is at version 7","behind":`+behindJSON+`}`)
	}}
	scriptedIn(t, f, nil)
	_, err := runApplyTest(t, allAgreed(), "")
	if err == nil || strings.Contains(err.Error(), "Run `drift plan` again") {
		t.Fatalf("refused with: %v", err)
	}
	saysWhoChangedWhat(t, err.Error())
}

func TestPlatformPlan_SaysWhatChangedOnTheSliceSinceTheFile(t *testing.T) {
	behindSlice(t)
	out, err := planOutput(t, "--no-env-file")
	if err != nil {
		t.Fatal(err)
	}
	saysWhoChangedWhat(t, out)
	for _, want := range []string{"based on version 5, and the slice's is at version 7", "drift file pull", "Apply with:  drift apply --force"} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan does not say %q:\n%s", want, out)
		}
	}
}

func TestSliceBehind_SaysWhatCannotBeTold(t *testing.T) {
	for want, b := range map[string]sliceBehind{
		"version 3 is not kept, so these are the changes since version 9": {Base: 3, Current: 60, ComparedFrom: 9},
		"version 4, 6 cannot be read as a Driftfile":                      {Base: 3, Current: 7, Unreadable: []int{4, 6}},
		"only comments or layout differ":                                  {Base: 3, Current: 4},
	} {
		if got := strings.Join(b.lines(), "\n"); !strings.Contains(got, want) {
			t.Errorf("got %q, want %q in it", got, want)
		}
	}
}
