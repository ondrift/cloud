package slice

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// stubLinkAPI points the CLI at a test server and seeds a session whose active
// slice is "app", so no request reaches a real platform or a real ~/.drift.
func stubLinkAPI(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	previous := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = previous })
	t.Setenv("HOME", t.TempDir())
	t.Setenv(common.SliceEnv, "app")
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatalf("seeding the session: %v", err)
	}
}

// The help points at the declarative way, so a reader of `--help` learns that
// a Driftfile owns the list.
func TestLink_HelpPointsAtEdgeLinks(t *testing.T) {
	if !strings.Contains(getLinkCmd().Long, "`links` in its edge block") || !strings.Contains(getLinkCmd().Long, "`drift apply`") {
		t.Errorf("`drift slice link --help` does not point at the Driftfile's links and `drift apply`:\n%s", getLinkCmd().Long)
	}
}

// The links read are those of the slice that was named, not of the active one, and
// a reply that cannot be read is an error rather than a slice with no links.
func TestListLinks_ReadsTheNamedSlice(t *testing.T) {
	reply := `[{"slice":"watch"}]`
	var asked string
	stubLinkAPI(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.Path + " " + r.Header.Get("X-Slice")
		_, _ = w.Write([]byte(reply))
	})
	links, err := ListLinks("shop")
	if err != nil || len(links) != 1 {
		t.Errorf("read %+v, %v", links, err)
	}
	if asked != "GET /ops/slice/link shop" {
		t.Errorf("asked for %q", asked)
	}

	reply = `not json`
	if links, err := ListLinks("shop"); err == nil || links != nil {
		t.Errorf("an unreadable reply gave %+v, %v", links, err)
	}
}

// A Driftfile's `links` is the only way to change a slice's links, so the
// command only reads them.
func TestLink_OnlyListsWhatIsLive(t *testing.T) {
	var names []string
	for _, c := range getLinkCmd().Commands() {
		names = append(names, c.Name())
	}
	if strings.Join(names, ",") != "list" {
		t.Errorf("`drift slice link` has subcommands %v, want only list", names)
	}
}
