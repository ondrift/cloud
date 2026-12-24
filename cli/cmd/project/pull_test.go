package project

// `drift file pull` against a platform that holds the versions each test writes,
// and what `drift apply` records and sends of the version a file is based on.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// kept is a platform holding versions of one slice's Driftfile: files[0] is
// version 1.
type kept struct {
	mu    sync.Mutex
	files []string
	// asked is each request: its path, the slice the header and the query name,
	// and the version read.
	asked []string
}

func (k *kept) handle(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	version := r.URL.Query().Get("version")
	k.asked = append(k.asked, strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s", r.Method, r.URL.Path,
		r.Header.Get("X-Slice"), r.URL.Query().Get("name"), version)))
	actors := []string{"ana", "bo", "cy", "dee"}
	switch r.URL.Path {
	case versionsRoute:
		var list []string
		for v := len(k.files); v >= 1; v-- {
			list = append(list, fmt.Sprintf(`{"version":%d,"bytes":%d,"actor":%q,"at":"2026-03-0%dT10:00:00Z"}`,
				v, len(k.files[v-1]), actors[(v-1)%len(actors)], v))
		}
		_, _ = fmt.Fprintf(w, `{"current":%d,"versions":[%s]}`, len(k.files), strings.Join(list, ","))
	case versionRoute:
		v, _ := strconv.Atoi(version)
		if v < 1 || v > len(k.files) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"that version is not kept"}`)
			return
		}
		_, _ = io.WriteString(w, k.files[v-1])
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// pullIn puts a platform holding files behind the CLI, in an empty project with
// an empty home, and writes local as its Driftfile unless it is "".
func pullIn(t *testing.T, local string, files ...string) *kept {
	t.Helper()
	k := &kept{files: files}
	srv := httptest.NewServer(http.HandlerFunc(k.handle))
	t.Cleanup(srv.Close)
	previous := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = previous })
	t.Setenv("HOME", t.TempDir())
	t.Setenv(common.SliceEnv, "")
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if local != "" {
		if err := os.WriteFile(driftfileName, []byte(local), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

// pull runs the command with nobody to ask.
func pull(edit ...func(*pullOptions)) (string, error) {
	var out bytes.Buffer
	o := pullOptions{out: &out, in: strings.NewReader("")}
	for _, e := range edit {
		e(&o)
	}
	err := runPull(o)
	return out.String(), err
}

func yes(o *pullOptions)     { o.yes = true }
func discard(o *pullOptions) { o.discardLocal = true }
func answer(a string) func(*pullOptions) {
	return func(o *pullOptions) { o.ask, o.in = true, strings.NewReader(a+"\n") }
}

// shop is a Driftfile of slice shop with a collection of each size.
func shop(orders, users string) string {
	return fmt.Sprintf(`slice "shop" {}

backbone {
  nosql "orders" {
    size = %q
  }
  nosql "users" {
    size = %q
  }
}
`, orders, users)
}

func wantDriftfile(t *testing.T, want string) {
	t.Helper()
	got, err := os.ReadFile(driftfileName)
	if err != nil || string(got) != want {
		t.Errorf("the Driftfile is %q (%v), want %q", got, err, want)
	}
}

func basedOn(t *testing.T, version int, content string) {
	t.Helper()
	if err := writeBaseVersion("shop", driftfileName, version, []byte(content)); err != nil {
		t.Fatal(err)
	}
}

func wantRecord(t *testing.T, version int, content string) {
	t.Helper()
	rec, ok := readBaseVersion("shop", driftfileName)
	if version == 0 {
		if ok {
			t.Errorf("a version is recorded: %+v", rec)
		}
		return
	}
	if !ok || rec.Version != version || rec.SHA256 != fileHash([]byte(content)) {
		t.Errorf("recorded %+v (%v), want version %d of %q", rec, ok, version, content)
	}
}

func wantSaid(t *testing.T, said string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(said, p) {
			t.Errorf("does not say %q:\n%s", p, said)
		}
	}
}

// Each changed block is shown with the newest version that changed it, and the
// versions are read no further back than the base.
func TestPull_ShowsWhoChangedEachBlockAndWritesOnAYes(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	v3, v4 := shop("2MiB", "3MiB"), "# cy was here\n"+shop("2MiB", "3MiB")
	k := pullIn(t, v2, v1, v2, v3, v4)
	basedOn(t, 2, v2)

	out, err := pull(answer("y"))
	if err != nil {
		t.Fatal(err, out)
	}
	wantSaid(t, out,
		"slice shop: version 4, dee, 2026-03-04 10:00 UTC",
		"based on version 2",
		"~ nosql users", "version 3, cy, 2026-03-03 10:00 UTC",
		`-   size = "1MiB"`, `+   size = "3MiB"`,
		"Write version 4 to Driftfile? [y/N]")
	if strings.Contains(out, "nosql orders") {
		t.Errorf("a block that does not differ is shown:\n%s", out)
	}
	wantDriftfile(t, v4)
	wantRecord(t, 4, v4)
	if st, _ := os.Stat(driftfileName); st.Mode().Perm() != 0o640 {
		t.Errorf("the permissions are %v", st.Mode().Perm())
	}
	for _, asked := range k.asked {
		if !strings.HasPrefix(asked, "GET ") || !strings.Contains(asked, " shop shop") || strings.HasSuffix(asked, " shop 1") {
			t.Errorf("asked %q", asked)
		}
	}
	entries, _ := os.ReadDir(".")
	if len(entries) != 1 {
		t.Errorf("the folder holds %v", entries)
	}
}

func TestPull_WritesNothingWithoutAYes(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	for name, c := range map[string]struct {
		edit []func(*pullOptions)
		want string
	}{
		"nobody to ask": {nil, "--yes"},
		"a no":          {[]func(*pullOptions){answer("n")}, "nothing was written"},
		"no answer":     {[]func(*pullOptions){answer("")}, "nothing was written"},
	} {
		t.Run(name, func(t *testing.T) {
			pullIn(t, v1, v1, v2)
			basedOn(t, 1, v1)
			_, err := pull(c.edit...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
			wantDriftfile(t, v1)
			wantRecord(t, 1, v1)
		})
	}
}

func TestPull_StopsOnEditsThatOverlapAndNamesThem(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	local := shop("9MiB", "1MiB")
	for name, edit := range map[string][]func(*pullOptions){
		"--yes": {yes}, "at a terminal": {answer("y")},
	} {
		t.Run(name, func(t *testing.T) {
			pullIn(t, local, v1, v2)
			basedOn(t, 1, v1)
			out, err := pull(edit...)
			if err == nil {
				t.Fatal(out)
			}
			wantSaid(t, err.Error(), "You and the slice both changed these since version 1:\n    nosql orders", "--discard-local")
			wantSaid(t, out, "version 2, bo")
			wantDriftfile(t, local)
			wantRecord(t, 1, v1)
		})
	}
}

func TestPull_StopsOnEditsItWouldLose(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	local := shop("1MiB", "9MiB")
	pullIn(t, local, v1, v2)
	basedOn(t, 1, v1)

	out, err := pull(yes)
	if err == nil {
		t.Fatal(out)
	}
	wantSaid(t, err.Error(), "would lose your edits", "does not merge them:\n    nosql users")
	if strings.Contains(err.Error(), "nosql orders") || strings.Contains(err.Error(), "both changed") {
		t.Errorf("an incoming change is named as the person's: %v", err)
	}
	wantSaid(t, out, "your edit, not applied")
	wantDriftfile(t, local)

	out, err = pull(discard, answer("y"))
	if err != nil {
		t.Fatal(err, out)
	}
	wantSaid(t, out, "losing your edits to nosql users? [y/N]")
	wantDriftfile(t, v2)
	wantRecord(t, 2, v2)
}

// Comments are not a block, and writing the platform's file would still lose
// them.
func TestPull_DoesNotReplaceCommentsUnasked(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	local := "# mine\n" + v1
	pullIn(t, local, v1, v2)
	basedOn(t, 1, v1)

	if _, err := pull(yes); err == nil || !strings.Contains(err.Error(), "comments or layout") {
		t.Fatal(err)
	}
	wantDriftfile(t, local)
	if out, err := pull(yes, discard); err != nil {
		t.Fatal(err, out)
	}
	wantDriftfile(t, v2)
}

func TestPull_LeavesEditsWhenTheSliceHasNotChanged(t *testing.T) {
	v1 := shop("1MiB", "1MiB")
	local := shop("1MiB", "9MiB")
	pullIn(t, local, v1)
	basedOn(t, 1, v1)

	out, err := pull(yes)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "Nothing to pull", "your edit, not applied")
	wantDriftfile(t, local)
	wantRecord(t, 1, v1)
}

func TestPull_AnUnknownBaseNeedsDiscardLocal(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	local := shop("2MiB", "9MiB")
	for name, record := range map[string]func(*testing.T){
		"no record":        func(*testing.T) {},
		"a foreign record": func(t *testing.T) { basedOn(t, 1, "slice \"other\" {}\n") },
		"a later version":  func(t *testing.T) { basedOn(t, 7, v1) },
		"an unreadable record": func(t *testing.T) {
			path, _ := baseVersionsPath()
			if err := os.WriteFile(path, []byte("not JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			pullIn(t, local, v1, v2)
			record(t)

			out, err := pull(yes)
			if err == nil || !strings.Contains(err.Error(), "--discard-local") || !strings.Contains(err.Error(), "is not known") {
				t.Fatal(err)
			}
			// users has been 1MiB in the slice from its first version.
			wantSaid(t, out, "is not known", "~ nosql users", "version 1, ana")
			wantDriftfile(t, local)

			out, err = pull(answer("n"))
			if err == nil {
				t.Fatal(out)
			}
			wantSaid(t, out, "Whatever differs that is your own edit is lost")
			wantDriftfile(t, local)

			if out, err := pull(yes, discard); err != nil {
				t.Fatal(err, out)
			}
			wantDriftfile(t, v2)
			wantRecord(t, 2, v2)
		})
	}
}

func TestPull_SaysWhenOnlyCommentsDiffer(t *testing.T) {
	v1 := shop("1MiB", "1MiB")
	v2 := "# the shop\n" + v1
	pullIn(t, v1, v1, v2)
	basedOn(t, 1, v1)

	out, err := pull(yes)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "Only comments or layout differ from version 2.")
	wantDriftfile(t, v2)
}

func TestPull_RecordsAFileThatIsAlreadyTheNewest(t *testing.T) {
	v1 := shop("1MiB", "1MiB")
	pullIn(t, v1, v1)
	before, _ := os.Stat(driftfileName)

	out, err := pull()
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "is version 1 of slice shop already")
	wantRecord(t, 1, v1)
	if after, _ := os.Stat(driftfileName); !os.SameFile(before, after) {
		t.Error("the file was written")
	}
}

func TestPull_WritesTheSlicesFileWhereThereIsNone(t *testing.T) {
	v1 := shop("1MiB", "1MiB")
	for name, c := range map[string]struct {
		flag, env string
	}{"--name": {flag: "shop"}, "DRIFT_SLICE": {env: "shop"}} {
		t.Run(name, func(t *testing.T) {
			pullIn(t, "", v1)
			t.Setenv(common.SliceEnv, c.env)
			named := func(o *pullOptions) { o.name = c.flag }

			if _, err := pull(named); err == nil || !strings.Contains(err.Error(), "--yes") {
				t.Fatal(err)
			}
			if _, err := os.Stat(driftfileName); err == nil {
				t.Fatal("a file was written unasked")
			}
			out, err := pull(named, yes)
			if err != nil {
				t.Fatal(err)
			}
			wantSaid(t, out, "slice shop: version 1, ana")
			wantDriftfile(t, v1)
			wantRecord(t, 1, v1)
		})
	}
}

func TestPull_SaysHowToNameTheSlice(t *testing.T) {
	k := pullIn(t, "", shop("1MiB", "1MiB"))
	if _, err := pull(yes); err == nil || !strings.Contains(err.Error(), "pass --name <slice>, or set DRIFT_SLICE") {
		t.Fatal(err)
	}
	if err := os.WriteFile(driftfileName, []byte(shop("1MiB", "1MiB")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pull(yes, func(o *pullOptions) { o.name = "other" }); err == nil || !strings.Contains(err.Error(), `is for slice "shop"`) {
		t.Fatal(err)
	}
	if len(k.asked) != 0 {
		t.Errorf("asked %v", k.asked)
	}
}

func TestPull_AnEnvironmentPullsItsOwnSlice(t *testing.T) {
	v1 := shop("1MiB", "1MiB")
	local := v1 + "\nenvironment \"staging\" {}\n"
	k := pullIn(t, local, v1)
	if out, err := pull(yes, discard, func(o *pullOptions) { o.env = "staging" }); err != nil {
		t.Fatal(err, out)
	}
	if len(k.asked) == 0 || !strings.Contains(k.asked[0], "shop-staging shop-staging") {
		t.Errorf("asked %v", k.asked)
	}
}

func TestPull_ASliceWithNoVersionIsSaid(t *testing.T) {
	local := shop("1MiB", "1MiB")
	pullIn(t, local)
	if _, err := pull(yes); err == nil || !strings.Contains(err.Error(), "has no Driftfile version yet") {
		t.Fatal(err)
	}
	wantDriftfile(t, local)
}

// A file that does not parse has no blocks, so it is compared whole and is the
// person's edit like any other.
func TestPull_AFileThatDoesNotParseIsNotOverwrittenUnasked(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	local := v1 + "backbone {\n"
	pullIn(t, local, v1, v2)
	basedOn(t, 1, v1)
	named := func(o *pullOptions) { o.name = "shop" }

	out, err := pull(yes, named)
	if err == nil || !strings.Contains(err.Error(), wholeFile) {
		t.Fatal(err, out)
	}
	wantSaid(t, out, "does not parse")
	wantDriftfile(t, local)
	if out, err := pull(yes, named, discard); err != nil {
		t.Fatal(err, out)
	}
	wantDriftfile(t, v2)
}

// A link is followed to a file inside the folder, and to none outside it.
func TestPull_FollowsNoLinkOutOfTheFolder(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(outside, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	pullIn(t, "", v1, v2)
	if err := os.Symlink(outside, driftfileName); err != nil {
		t.Fatal(err)
	}
	basedOn(t, 1, v1)

	if _, err := pull(yes); err == nil || !strings.Contains(err.Error(), "outside its folder") {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != v1 {
		t.Errorf("the file outside was written: %q", got)
	}
}

func TestPull_KeepsAnEditMadeWhileItWaits(t *testing.T) {
	v1, v2 := shop("1MiB", "1MiB"), shop("2MiB", "1MiB")
	meanwhile := shop("7MiB", "1MiB")
	pullIn(t, v1, v1, v2)
	basedOn(t, 1, v1)

	// The edit is made when the answer is read.
	answered := strings.NewReader("y\n")
	_, err := pull(func(o *pullOptions) {
		o.ask, o.in = true, readerFunc(func(p []byte) (int, error) {
			if err := os.WriteFile(driftfileName, []byte(meanwhile), 0o600); err != nil {
				return 0, err
			}
			return answered.Read(p)
		})
	})
	if err == nil || !strings.Contains(err.Error(), "changed while this was waiting") {
		t.Fatal(err)
	}
	wantDriftfile(t, meanwhile)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// An apply that succeeded records the version it stored, and the next one sends
// it as base_version.
func TestPlatformApply_RecordsTheVersionAndSendsItNext(t *testing.T) {
	f := &scripted{run: func(read int) string {
		if read%2 == 0 {
			return ""
		}
		return succeededRun
	}}
	scriptedIn(t, f, nil)
	apply := func() {
		t.Helper()
		var out bytes.Buffer
		if err := runApply(applyOptions{noEnvFile: true, answers: allAgreed(), out: &out, in: strings.NewReader("")}); err != nil {
			t.Fatal(err, out.String())
		}
	}
	data, err := os.ReadFile(driftfileName)
	if err != nil {
		t.Fatal(err)
	}
	apply()
	rec, ok := readBaseVersion("fxevm-testnode", driftfileName)
	if !ok || rec.Version != 7 || rec.SHA256 != fileHash(data) {
		t.Fatalf("recorded %+v (%v)", rec, ok)
	}
	f.mu.Lock()
	f.reads = 0
	f.mu.Unlock()
	apply()

	if len(f.applies) != 2 || f.applies[0].BaseVersion != 0 || f.applies[1].BaseVersion != 7 {
		t.Errorf("sent %+v", f.applies)
	}
	if first, last := f.plans[0], f.plans[len(f.plans)-1]; first.BaseVersion != 0 || last.BaseVersion != 7 {
		t.Errorf("the plans say base %d, then %d: a plan and its apply say the same", first.BaseVersion, last.BaseVersion)
	}
}

func TestPlatformApply_AFailedRunRecordsNothing(t *testing.T) {
	f := &scripted{run: func(read int) string {
		if read == 0 {
			return ""
		}
		return `{"run":"run-1","fingerprint":"fp-1","state":"failed","error":"a step failed","steps":[]}`
	}}
	scriptedIn(t, f, nil)
	err := runApply(applyOptions{noEnvFile: true, answers: allAgreed(), out: io.Discard, in: strings.NewReader("")})
	if err == nil {
		t.Fatal("the run failed")
	}
	if rec, ok := readBaseVersion("fxevm-testnode", driftfileName); ok {
		t.Errorf("recorded %+v", rec)
	}
}
