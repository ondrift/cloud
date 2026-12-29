package atomic_cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

// metricPeriods is the values --period takes.
var metricPeriods = []string{"1h", "24h", "7d"}

// functionMetrics is what the platform answers for one function. Without a
// period only the four figures are set: they are totals since the slice last
// started.
type functionMetrics struct {
	Period      string    `json:"period"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	CountedFrom time.Time `json:"counted_from"`
	// Complete is false when counting began after From.
	Complete bool `json:"complete"`
	// NotCounted names the kinds of call that no figure holds.
	NotCounted []string `json:"not_counted"`

	TotalRequests int64   `json:"total_requests"`
	ErrorRequests int64   `json:"error_requests"`
	ErrorRate     float64 `json:"error_rate"`
	AvgDurationMs float64 `json:"avg_duration_ms"`
}

// errPeriodNotCounted is the failure of a period nobody can count yet.
var errPeriodNotCounted = errors.New("Couldn't fetch function metrics: this slice can't count a period yet. " +
	"Run the command without --period for the totals since the slice last started")

// fetchFunctionMetrics reads a function's totals, or its figures for period when
// that is not empty.
func fetchFunctionMetrics(function, period string) (functionMetrics, error) {
	var m functionMetrics
	address := common.APIBaseURL + "/ops/atomic/metrics?function=" + url.QueryEscape(function)
	if period != "" {
		address += "&period=" + period
	}
	resp, err := common.DoRequest(http.MethodGet, address, nil)
	if err != nil {
		return m, common.TransportError("fetch function metrics", err)
	}
	defer resp.Body.Close()

	if period != "" && resp.StatusCode == http.StatusNotImplemented {
		return m, errPeriodNotCounted
	}
	b, err := common.CheckResponse(resp, "fetch function metrics")
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("Couldn't fetch function metrics: the API response didn't look right (%w)", err)
	}
	// A platform that does not know `period` ignores it and answers the totals,
	// which must not be shown as a period's.
	if period != "" && m.Period != period {
		return m, errPeriodNotCounted
	}
	return m, nil
}

func metricTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05") + " UTC"
}

func printMetrics(function string, m functionMetrics) {
	fmt.Printf("Function:           %s\n", function)
	if m.Period != "" {
		fmt.Printf("Period:          %s, %s to %s\n", m.Period, metricTime(m.From), metricTime(m.To))
		// Above the figures, so that no errors in a part of a period is not
		// read as none in all of it.
		if !m.Complete {
			fmt.Printf("Partial:         calls counted only since %s\n", metricTime(m.CountedFrom))
		}
		if len(m.NotCounted) > 0 {
			kinds := make([]string, len(m.NotCounted))
			for i, kind := range m.NotCounted {
				if kind == "stream" {
					kind = "streaming"
				}
				kinds[i] = kind + " calls"
			}
			fmt.Printf("Not counted:     %s\n", strings.Join(kinds, ", "))
		}
	}
	fmt.Printf("Total requests:  %d\n", m.TotalRequests)
	fmt.Printf("Error requests:  %d\n", m.ErrorRequests)
	fmt.Printf("Error rate:      %.1f%%\n", m.ErrorRate*100)
	fmt.Printf("Avg duration:    %.1fms\n", m.AvgDurationMs)
	if m.Period == "" {
		fmt.Println("These are totals since the slice last started.")
	}
}

func Metrics() *cobra.Command {
	var period string

	cmd := &cobra.Command{
		Use:   "metrics <function-name>",
		Short: "Show request metrics for a deployed function",
		Long: "Prints a function's calls, errors and average duration.\n\n" +
			"Without --period these are totals since the slice last started. With --period 1h, 24h or 7d " +
			"they are the calls that ended in that time: HTTP, queue, schedule and webhook. An error is " +
			"a status of 500 or more. Streaming calls are not counted. Counting starts again when the " +
			"slice restarts, sleeps or is updated, or the function is removed, and the output says so " +
			"when that leaves a period partial.",
		Example: "  drift atomic metrics send-email\n  drift atomic metrics send-email --period 24h",
		GroupID: "operations",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			function := args[0]

			if cmd.Flags().Changed("period") && !slices.Contains(metricPeriods, period) {
				return fmt.Errorf("--period takes 1h, 24h or 7d, and %q is not one", period)
			}

			m, err := fetchFunctionMetrics(function, period)
			if err != nil {
				return err
			}
			printMetrics(function, m)
			return nil
		},
	}
	cmd.Flags().StringVar(&period, "period", "", "Show only the calls that ended in the last 1h, 24h or 7d")
	return cmd
}
