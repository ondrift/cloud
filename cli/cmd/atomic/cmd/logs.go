package atomic_cmd

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

type logEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Line      string    `json:"line"`
	// TraceID is the trace id of the request that caused the line, when the
	// request carried a valid traceparent. Empty for a worker's or a
	// long-lived process's lines, which no single call caused.
	TraceID string `json:"trace_id,omitempty"`
}

func fetchLogs(function string) ([]logEntry, error) {
	resp, err := common.DoRequest(
		http.MethodGet,
		common.APIBaseURL+"/ops/atomic/logs?function="+function,
		nil,
	)
	if err != nil {
		return nil, common.TransportError("fetch logs", err)
	}
	defer resp.Body.Close()

	b, err := common.CheckResponse(resp, "fetch logs")
	if err != nil {
		return nil, err
	}

	var entries []logEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("Couldn't fetch logs: the API response didn't look right (%w)", err)
	}
	return entries, nil
}

// formatLog renders one entry the way printLog writes it: the timestamp, the
// line byte for byte, and with withTrace the trace id of the request that
// caused the line, which is the request id and opens the trace.
func formatLog(e logEntry, withTrace bool) string {
	ts := e.Timestamp.Format("2006-01-02 15:04:05.000")
	if withTrace && e.TraceID != "" {
		return fmt.Sprintf("%s  %s  trace:%s", ts, e.Line, e.TraceID)
	}
	return fmt.Sprintf("%s  %s", ts, e.Line)
}

func printLog(e logEntry, withTrace bool) {
	fmt.Println(formatLog(e, withTrace))
}

// parseSince reads the --since window: a Go duration, or a number of days.
func parseSince(s string) (time.Duration, error) {
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		n, err = strconv.Atoi(days)
		if n > int(math.MaxInt64/int64(24*time.Hour)) {
			err = strconv.ErrRange
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--since takes a length of time such as 90s, 15m, 1h or 2d, and %q is not one", s)
	}
	return d, nil
}

// entriesSince is the entries written after from.
func entriesSince(entries []logEntry, from time.Time) []logEntry {
	var out []logEntry
	for _, e := range entries {
		if e.Timestamp.After(from) {
			out = append(out, e)
		}
	}
	return out
}

func Logs() *cobra.Command {
	var tail int
	var follow bool
	var trace bool
	var since string

	cmd := &cobra.Command{
		Use:   "logs <name>",
		Short: "Fetch recent logs for a deployed function or worker",
		Long: "Prints the slice's recent log lines for one function or worker, by name. A function's " +
			"lines arrive when each call returns; a worker's arrive as it writes them, beside the " +
			"slice's own `drift:` lines saying when it started, stopped and was restarted. " +
			"With --trace, each line written by a request also shows that request's trace id, " +
			"which is the request id: open the trace in Drift's trace store by that id.\n\n" +
			"--since keeps the lines written in the last stretch of time, such as 90s, 15m, 1h " +
			"or 2d, by the time on each line and this machine's clock. Times are printed in the " +
			"zone the slice sends, which is UTC. The window reaches back only as far as the slice " +
			"still holds lines: at most 1000 for one function or worker, and none older than the " +
			"slice's log retention, so a busy function may hold less than you ask for.",
		Example: "  drift atomic logs send-email\n  drift atomic logs send-email --tail 50\n  drift atomic logs send-email --since 1h\n  drift atomic logs send-email --trace\n  drift atomic logs sequencer -f\n  drift atomic logs purge send-email",
		GroupID: "operations",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			function := args[0]

			var window time.Duration
			if cmd.Flags().Changed("since") {
				d, err := parseSince(since)
				if err != nil {
					return err
				}
				window = d
			}

			entries, err := fetchLogs(function)
			if err != nil {
				return err
			}
			var from time.Time
			if window > 0 {
				from = time.Now().Add(-window)
				entries = entriesSince(entries, from)
			}

			if !follow && len(entries) == 0 {
				if window > 0 {
					fmt.Printf("No logs for %q in the last %s\n", function, since)
				} else {
					fmt.Printf("No logs found for %q\n", function)
				}
				return nil
			}

			if tail > 0 && tail < len(entries) {
				entries = entries[len(entries)-tail:]
			}

			for _, e := range entries {
				printLog(e, trace)
			}

			if !follow {
				return nil
			}

			// --follow: poll every 1s, print only entries newer than the
			// last printed one. We watch the timestamp of the last entry
			// and skip anything we've already seen. The platform stores
			// logs in-memory and may purge between polls; if the count
			// shrinks we accept the new tail without re-printing the
			// overlap.
			lastTS := from
			if len(entries) > 0 {
				lastTS = entries[len(entries)-1].Timestamp
			}
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				<-ticker.C
				next, err := fetchLogs(function)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "logs fetch error (will retry): %v\n", err)
					continue
				}
				for _, e := range next {
					if e.Timestamp.After(lastTS) {
						printLog(e, trace)
						lastTS = e.Timestamp
					}
				}
			}
		},
	}

	cmd.Flags().IntVarP(&tail, "tail", "n", 0, "Show only the N most recent lines (default: all)")
	cmd.Flags().StringVar(&since, "since", "", "Show only the lines of the last stretch of time, such as 15m, 1h or 2d")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Stream new log lines as they appear (poll every 1s, Ctrl-C to stop)")
	cmd.Flags().BoolVar(&trace, "trace", false, "Show the trace id of the request that caused each line (the request id; open the trace by it)")
	cmd.AddCommand(logsPurgeCmd())
	return cmd
}

func logsPurgeCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "purge <name>",
		Short:   "Clear in-memory log entries for a function or worker",
		Example: "  drift atomic logs purge send-email",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			function := args[0]

			resp, err := common.DoRequest(
				http.MethodDelete,
				common.APIBaseURL+"/ops/atomic/logs?function="+function,
				nil,
			)
			if err != nil {
				return common.TransportError("purge logs", err)
			}
			defer resp.Body.Close()

			_, err = common.CheckResponse(resp, "purge logs")
			if err != nil {
				return err
			}

			fmt.Printf("Logs purged for %s.\n", common.Highlight(function))
			return nil
		},
	}
}
