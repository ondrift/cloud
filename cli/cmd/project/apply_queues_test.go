package project

import (
	"net/http"
	"strings"
	"testing"
)

// answerPath answers one path with a status and a body, and leaves every other
// request to the stub.
func answerPath(path string, status int, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return true
	}
}

// A pop takes the OLDEST message of a queue, so making a queue that is already
// there would take a message a Function has not read and leave the marker in its
// place.
func TestApply_LeavesAQueueTheSliceHoldsAlone(t *testing.T) {
	rec := orderProjectAnswering(t, answerPath("/ops/backbone/admin/queue/list", http.StatusOK, `["other","txs"]`))
	if err := applyAgreeingAtZero(t); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if rec.position("POST /ops/atomic") < 0 {
		t.Fatal("apply never deployed the Function, so it may not have reached the queues")
	}
	for _, call := range []string{"POST /ops/backbone/queue/push", "POST /ops/backbone/queue/pop"} {
		if n := rec.count(call); n != 0 {
			t.Errorf("apply made %d %s on a queue the slice already holds", n, call)
		}
	}
}

func TestApply_MakesAQueueTheSliceLacks(t *testing.T) {
	rec := orderProjectAnswering(t, answerPath("/ops/backbone/admin/queue/list", http.StatusOK, `["other"]`))
	if err := applyAgreeingAtZero(t); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, call := range []string{"POST /ops/backbone/queue/push", "POST /ops/backbone/queue/pop"} {
		if n := rec.count(call); n != 1 {
			t.Errorf("apply made %d %s for a queue the slice lacks, want 1", n, call)
		}
	}
}

// Without the list an apply cannot tell a queue with messages from one that is
// not there, so it touches none.
func TestApply_StopsWhenItCannotReadTheQueues(t *testing.T) {
	rec := orderProjectAnswering(t, answerPath("/ops/backbone/admin/queue/list", http.StatusInternalServerError, `{"error":"disk full"}`))
	if err := applyAgreeingAtZero(t); err == nil {
		t.Fatal("apply went on without knowing which queues the slice holds")
	}
	if n := rec.count("POST /ops/backbone/queue/push"); n != 0 {
		t.Errorf("apply pushed %d marker(s) without knowing which queues the slice holds", n)
	}
}

// A marker that stays in the queue reaches the Function that reads it.
func TestApply_FailsWhenAQueuesMarkerStays(t *testing.T) {
	rec := orderProjectAnswering(t, answerPath("/ops/backbone/queue/pop", http.StatusInternalServerError, `{"error":"disk full"}`))
	if err := applyAgreeingAtZero(t); err == nil || !strings.Contains(err.Error(), "txs") {
		t.Fatalf("a marker that stays must fail the apply naming its queue, got %v", err)
	}
	if n := rec.count("POST /ops/atomic"); n != 0 {
		t.Errorf("apply deployed %d Function(s) beside a queue that still holds its marker", n)
	}
}
