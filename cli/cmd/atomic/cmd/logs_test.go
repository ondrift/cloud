package atomic_cmd

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// --since keeps the lines of the window and no older one.
func TestLogs_SinceKeepsOnlyTheWindow(t *testing.T) {
	now := time.Now().UTC()
	withAPI(t, http.StatusOK, `[
		{"timestamp":"`+now.Add(-3*time.Hour).Format(time.RFC3339Nano)+`","line":"three hours old"},
		{"timestamp":"`+now.Add(-time.Minute).Format(time.RFC3339Nano)+`","line":"a minute old"}
	]`)
	run := func(args ...string) (string, error) {
		var err error
		out := capturePrinted(t, func() {
			cmd := Logs()
			cmd.SetArgs(args)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			err = cmd.Execute()
		})
		return out, err
	}

	out, err := run("send-email", "--since", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a minute old") || strings.Contains(out, "three hours old") {
		t.Errorf("--since 1h printed:\n%s", out)
	}
	if out, _ = run("send-email", "--since", "1d"); !strings.Contains(out, "three hours old") {
		t.Errorf("--since 1d printed:\n%s", out)
	}
	if out, _ = run("send-email", "--since", "1s"); !strings.Contains(out, `No logs for "send-email" in the last 1s`) {
		t.Errorf("an empty window printed:\n%s", out)
	}
	for _, bad := range []string{"", "0s", "-1h", "soon", "999999999999d"} {
		if _, err := run("send-email", "--since", bad); err == nil {
			t.Errorf("--since %q was taken", bad)
		}
	}
}

func capturePrinted(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = previous }()
	f()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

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
