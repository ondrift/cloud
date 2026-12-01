package atomic_cmd

import (
	"net/http"
	"testing"
	"time"
)

// The trace id rides the log entry the slice returns: a line written by a
// request that carried a valid traceparent shows the request's trace id with
// --trace, and a line no single call caused (a worker's) shows none.
func TestFetchLogs_ReadsTheTraceIDBesideEachLine(t *testing.T) {
	withAPI(t, http.StatusOK, `[
		{"timestamp":"2026-01-02T03:04:05.000Z","line":"handled","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"},
		{"timestamp":"2026-01-02T03:04:06.000Z","line":"worker heartbeat"}
	]`)

	entries, err := fetchLogs("send-email")
	if err != nil {
		t.Fatalf("fetching logs: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("trace id = %q, want the request's trace id", entries[0].TraceID)
	}
	if entries[1].TraceID != "" {
		t.Errorf("a worker's line carried trace id %q, want none", entries[1].TraceID)
	}
}

// --trace prints the trace id beside the line, and without the flag the line
// prints exactly as before. The line text is byte for byte what the function
// wrote.
func TestFormatLog_TraceFlagShowsTheTraceID(t *testing.T) {
	e := logEntry{
		Timestamp: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Line:      "handled order 7",
		TraceID:   "4bf92f3577b34da6a3ce929d0e0e4736",
	}

	plain := formatLog(e, false)
	if plain != "2026-01-02 03:04:05.000  handled order 7" {
		t.Errorf("without --trace: %q", plain)
	}
	with := formatLog(e, true)
	if with != "2026-01-02 03:04:05.000  handled order 7  trace:4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("with --trace: %q", with)
	}

	// A line with no trace id prints the same with and without the flag.
	worker := logEntry{Timestamp: e.Timestamp, Line: "heartbeat"}
	if formatLog(worker, true) != formatLog(worker, false) {
		t.Errorf("a line without a trace id changed under --trace: %q vs %q",
			formatLog(worker, true), formatLog(worker, false))
	}
}
