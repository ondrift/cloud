package cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// api is a stub platform: it answers the list with listed, a change with status
// and reply, and records every change it was sent.
type api struct {
	listed, reply string
	status        int
	changes       []string
}

func serve(t *testing.T, a *api) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/ops/canvas") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, a.listed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		a.changes = append(a.changes, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		if a.status != 0 {
			w.WriteHeader(a.status)
		}
		_, _ = io.WriteString(w, a.reply)
	}))
	t.Cleanup(srv.Close)

	t.Setenv("HOME", t.TempDir())
	t.Setenv(common.SliceEnv, "demo")
	if err := common.SaveSession("test-token", "test-refresh"); err != nil {
		t.Fatalf("seeding the session: %v", err)
	}
	prev := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = prev })
}

func run(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := GetCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

const twoEarlier = `{"deployed":true,"keeps_versions":true,"limit_bytes":52428800,"kept_bytes":3670016,"sites":[
 {"slug":"default","route":"/","version":7,"published_at":"2026-12-27T14:02:11Z","bytes":1887436,"files":42,"versions":[
  {"version":6,"published_at":"2026-12-26T09:15:40Z","bytes":1887000,"files":41},
  {"version":3,"published_at":"2026-12-20T17:40:02Z","bytes":1783016,"files":39}]},
 {"slug":"blog","route":"/blog","version":1,"published_at":"2026-12-01T08:00:00Z","bytes":2048,"files":1,"versions":[]}]}`

const noneKept = `{"deployed":true,"keeps_versions":true,"limit_bytes":52428800,"sites":[
 {"slug":"default","route":"/","bytes":1887436,"files":42,"versions":[]}]}`

const noRoom = `{"deployed":true,"keeps_versions":true,"limit_bytes":52428800,"sites":[
 {"slug":"default","route":"/","bytes":50331648,"files":42,"versions":[]},
 {"slug":"blog","route":"/blog","bytes":2097152,"files":1,"versions":[]}]}`

const olderSlice = `{"deployed":true,"sites":[{"slug":"default","route":"/","bytes":1887436,"files":42}]}`

func TestHistory(t *testing.T) {
	for name, c := range map[string]struct {
		listed, want string
		args         []string
	}{
		"two earlier": {twoEarlier, "Versions of the site at / (2 earlier):\n\n" +
			"#     FILES  SIZE       PUBLISHED\n" +
			"live  42     1.8 MiB    2026-12-27 14:02:11\n" +
			"1     41     1.8 MiB    2026-12-26 09:15:40\n" +
			"2     39     1.7 MiB    2026-12-20 17:40:02\n\n" +
			"Earlier versions of all sites take 3.5 MiB of the slice's 50 MiB.\n" +
			"Put one back:  drift canvas rollback / <#>\n", []string{"history"}},
		"another path": {twoEarlier, "No earlier version of the site at /blog is kept.\n", []string{"history", "blog/"}},
		"none":         {noneKept, "No earlier version of the site at / is kept.\n", []string{"history", "/"}},
		"no room":      {noRoom, "No earlier version is kept: the sites take 50 MiB of the slice's 50 MiB.\n", []string{"history"}},
		"older slice":  {olderSlice, "This slice keeps no earlier versions yet: try again later.\n", []string{"history"}},
	} {
		t.Run(name, func(t *testing.T) {
			serve(t, &api{listed: c.listed})
			out, err := run(t, "", c.args...)
			t.Logf("\n%s", out)
			if err != nil || out != c.want {
				t.Errorf("drift canvas %v: %v\n%q\nwant\n%q", c.args, err, out, c.want)
			}
		})
	}
}

func TestHistoryOfAPathWithNoSiteNamesTheOnesThereAre(t *testing.T) {
	serve(t, &api{listed: twoEarlier})
	_, err := run(t, "", "history", "/x")
	if want := "there is no site at /x: this slice serves /, /blog"; err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
}

func TestRollbackSendsTheNumberOfThePosition(t *testing.T) {
	a := &api{listed: twoEarlier, reply: `{"site":"default","route":"/","version":3,"published_at":"2026-12-20T17:40:02Z"}`}
	serve(t, a)
	out, err := run(t, "", "rollback", "/", "2")
	t.Logf("\n%s", out)
	want := "The site at / is back to the version published on 2026-12-20 17:40:02.\n" +
		"The next drift apply publishes the folder again.\n"
	if err != nil || out != want {
		t.Errorf("rollback: %v\n%q\nwant\n%q", err, out, want)
	}
	if got := strings.Join(a.changes, "\n"); got != `POST /ops/canvas/rollback {"site":"default","version":3}` {
		t.Errorf("sent %q", got)
	}
}

func TestRollbackThatNamesNothingSendsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		listed, path, position, want string
	}{
		"out of range":   {twoEarlier, "/", "3", "position 3 out of range (2 entries)"},
		"not a position": {twoEarlier, "/", "0", "position must be a positive integer (1 = the version live before this one)"},
		"no such site":   {twoEarlier, "/x", "1", "there is no site at /x: run drift canvas history"},
		"none kept":      {noneKept, "/", "1", "No earlier version of the site at / is kept."},
		"no room":        {noRoom, "/", "1", "No earlier version is kept: the sites take 50 MiB of the slice's 50 MiB."},
		"older slice":    {olderSlice, "/", "1", "this slice keeps no earlier versions yet: try again later"},
	} {
		t.Run(name, func(t *testing.T) {
			a := &api{listed: c.listed}
			serve(t, a)
			_, err := run(t, "", "rollback", c.path, c.position)
			if err == nil || err.Error() != c.want {
				t.Errorf("error %v, want %q", err, c.want)
			}
			if len(a.changes) != 0 {
				t.Errorf("sent %q", a.changes)
			}
		})
	}
}

func TestRollbackSaysThePlatformsRefusal(t *testing.T) {
	a := &api{listed: twoEarlier, status: http.StatusNotFound, reply: `{"error":"version 6 of this site is no longer kept"}`}
	serve(t, a)
	_, err := run(t, "", "rollback", "/", "1")
	t.Logf("%v", err)
	if err == nil || !strings.Contains(err.Error(), "Couldn't roll back") ||
		!strings.Contains(err.Error(), "version 6 of this site is no longer kept") {
		t.Errorf("error %v", err)
	}
}

func TestForgetAsksFirst(t *testing.T) {
	const question = "Delete 2 earlier versions of the site at /? They cannot be put back. [y/N] "
	const done = "Deleted 2 earlier versions of the site at /, 3.5 MiB. Files only they had are no longer answered.\n"
	for name, c := range map[string]struct {
		stdin, want string
		args        []string
		sent        int
	}{
		"no answer": {"", question + "Cancelled.\n", []string{"forget", "/"}, 0},
		"no":        {"n\n", question + "Cancelled.\n", []string{"forget", "/"}, 0},
		"yes":       {"y\n", question + done, []string{"forget", "/"}, 1},
		"--yes":     {"", done, []string{"forget", "/", "--yes"}, 1},
		"none kept": {"", "No earlier version of the site at /blog is kept.\n", []string{"forget", "/blog"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := &api{listed: twoEarlier, reply: `{"removed":2,"bytes":3670016}`}
			serve(t, a)
			out, err := run(t, c.stdin, c.args...)
			t.Logf("\n%s", out)
			if err != nil || out != c.want {
				t.Errorf("forget: %v\n%q\nwant\n%q", err, out, c.want)
			}
			if len(a.changes) != c.sent {
				t.Fatalf("sent %q, want %d", a.changes, c.sent)
			}
			if c.sent == 1 && a.changes[0] != "DELETE /ops/canvas/versions?site=default" {
				t.Errorf("sent %q", a.changes[0])
			}
		})
	}
}

func TestForgetThatNamesNothingSendsNothing(t *testing.T) {
	for name, c := range map[string]struct{ listed, path, want string }{
		"no such site": {twoEarlier, "/x", "there is no site at /x: run drift canvas history"},
		"older slice":  {olderSlice, "/", "this slice keeps no earlier versions yet: try again later"},
	} {
		t.Run(name, func(t *testing.T) {
			a := &api{listed: c.listed}
			serve(t, a)
			_, err := run(t, "", "forget", c.path, "--yes")
			if err == nil || err.Error() != c.want || len(a.changes) != 0 {
				t.Errorf("error %v, sent %q, want %q and nothing", err, a.changes, c.want)
			}
		})
	}
}

func TestAnythingElseIsRefused(t *testing.T) {
	const want = "`drift canvas` does not publish a site: it is declared in the Driftfile " +
		"(`canvas { site \"/\" { dir = \"./site\" } }`, a `path` for any mount but the root), " +
		"and `drift apply` uploads its files. `drift plan` shows what it would change"
	for _, args := range [][]string{{}, {"deploy", "./dist", "--route", "/admin"}, {"list"}, {"deploy", "--help"}} {
		if _, err := run(t, "", args...); err == nil || err.Error() != want {
			t.Errorf("drift canvas %v: %v", args, err)
		}
	}
	out, err := run(t, "", "--help")
	for _, verb := range []string{"history", "rollback", "forget"} {
		if err != nil || !strings.Contains(out, verb) {
			t.Errorf("drift canvas --help: %v, no %q in\n%s", err, verb, out)
		}
	}
}
