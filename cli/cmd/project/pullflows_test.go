package project

// The flow files `drift file pull` writes: those the pulled Driftfile names and
// the project does not have.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

const flowsPulled = `slice "shop" {}

atomic {
  backend "api" {
    flow "POST /orders/:id" {
      file   = "flows/post-orders.flow.json"
      memory = "16MiB"
    }
    flow "QUEUE jobs" {
      file   = "flows/jobs.flow.json"
      memory = "16MiB"
    }
    flow "GET /away" {
      file   = "../away.flow.json"
      memory = "16MiB"
    }
  }
}
`

// pullFlows is a platform holding flowsPulled that answers the read of a flow
// with status, and records each flow asked for.
func pullFlows(t *testing.T, status int) *[]string {
	t.Helper()
	k := pullIn(t, "", flowsPulled)
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ops/atomic/flow" {
			k.handle(w, r)
			return
		}
		asked = append(asked, r.URL.Query().Get("method")+" "+r.URL.Query().Get("name"))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"store_unavailable","message":"the store did not answer","flow":{"v":1,"nodes":[]},"rev":"r","version":1}`)
	}))
	t.Cleanup(srv.Close)
	common.APIBaseURL = srv.URL
	return &asked
}

func named(o *pullOptions) { o.name = "shop" }

func TestPull_WritesTheFlowsTheProjectLacks(t *testing.T) {
	asked := pullFlows(t, http.StatusOK)
	if err := os.Mkdir("flows", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("flows/jobs.flow.json", []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := pull(named, yes)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "wrote flows/post-orders.flow.json, the flow POST /orders/:id")
	if got, err := os.ReadFile("flows/post-orders.flow.json"); err != nil || string(got) != "{\n  \"v\": 1,\n  \"nodes\": []\n}\n" {
		t.Errorf("the flow is %q (%v)", got, err)
	}
	if got, _ := os.ReadFile("flows/jobs.flow.json"); string(got) != "mine" {
		t.Errorf("the project's own flow was written over: %q", got)
	}
	if len(*asked) != 1 || (*asked)[0] != "post orders/:id" {
		t.Errorf("asked for %v, want the one flow that is missing", *asked)
	}
	if _, err := os.Lstat("../away.flow.json"); err == nil {
		t.Error("a file was written outside the project")
	}

	// A project whose Driftfile is the newest already gets what it lacks too.
	if err := os.Remove("flows/post-orders.flow.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := pull(yes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("flows/post-orders.flow.json"); err != nil {
		t.Error(err)
	}
}

func TestPull_AFlowThatCannotBeWrittenIsSaidAndStopsNothing(t *testing.T) {
	pullFlows(t, http.StatusServiceUnavailable)
	out, err := pull(named, yes)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "names flows/post-orders.flow.json, which is not in this project")
	wantDriftfile(t, flowsPulled)

	pullFlows(t, http.StatusOK)
	away := t.TempDir()
	if err := os.Symlink(away, "flows"); err != nil {
		t.Fatal(err)
	}
	out, err = pull(named, yes)
	if err != nil {
		t.Fatal(err)
	}
	wantSaid(t, out, "flows is not a folder of this project")
	if held, _ := filepath.Glob(filepath.Join(away, "*")); len(held) != 0 {
		t.Errorf("a flow was written through a link: %s", strings.Join(held, ", "))
	}
}
