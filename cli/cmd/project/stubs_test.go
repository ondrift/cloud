package project

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// recorder collects every request a command makes, so a test can assert on what
// the CLI did and not only on what it printed.
type recorder struct {
	mu   sync.Mutex
	hits []string
}

func (r *recorder) note(method, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hits = append(r.hits, method+" "+path)
}

func (r *recorder) count(want string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, h := range r.hits {
		if h == want {
			n++
		}
	}
	return n
}

// stubAPI points the CLI at an httptest server for the duration of one test and
// seeds a scratch session, so no request reaches the real ~/.drift.
func stubAPI(t *testing.T, h http.HandlerFunc) *recorder {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.note(r.Method, r.URL.Path)
		h(w, r)
	}))
	t.Cleanup(srv.Close)

	previous := common.APIBaseURL
	common.APIBaseURL = srv.URL
	t.Cleanup(func() { common.APIBaseURL = previous })

	t.Setenv("HOME", t.TempDir())
	if err := common.SaveSession("access-token", "refresh-token"); err != nil {
		t.Fatalf("seeding the session: %v", err)
	}
	return rec
}
