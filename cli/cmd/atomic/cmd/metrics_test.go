package atomic_cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// runMetrics runs the command against a stub API answering status and body, and
// returns what it printed and the queries the API was asked.
func runMetrics(t *testing.T, status int, body string, args ...string) (string, []string, error) {
	t.Helper()
	withAPI(t, status, body)
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The first request of a process also fetches the file formats.
		if r.URL.Path == "/ops/atomic/metrics" {
			asked = append(asked, r.URL.RawQuery)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	common.APIBaseURL = srv.URL

	var err error
	out := capturePrinted(t, func() {
		cmd := Metrics()
		cmd.SetArgs(args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		err = cmd.Execute()
	})
	return out, asked, err
}

const periodAnswer = `{"period":"24h","from":"2026-12-27T14:00:00Z","to":"2026-12-28T14:20:11Z",
	"counted_from":"2026-12-28T09:02:11Z","complete":false,"not_counted":["stream"],
	"total_requests":412,"error_requests":3,"error_rate":0.00728,"avg_duration_ms":18.4}`

const totalsAnswer = `{"total_requests":9000,"error_requests":0,"error_rate":0,"avg_duration_ms":5,
	"peak_rss_bytes":1,"last_rss_bytes":1,"rss_shared":false}`

func TestMetrics_APeriodSaysWhatItCoversAndWhatItDoesNot(t *testing.T) {
	out, asked, err := runMetrics(t, http.StatusOK, periodAnswer, "send-email", "--period", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "function=send-email&period=24h" {
		t.Errorf("asked %q", asked)
	}
	for _, want := range []string{
		"Period:          24h, 2026-12-27 14:00:00 UTC to 2026-12-28 14:20:11 UTC\n",
		"Partial:         calls counted only since 2026-12-28 09:02:11 UTC\n",
		"Not counted:     streaming calls\n",
		"Total requests:  412\n",
		"Error requests:  3\n",
		"Error rate:      0.7%\n",
		"Avg duration:    18.4ms\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "since the slice last started") {
		t.Errorf("a period read as totals:\n%s", out)
	}
}

func TestMetrics_AWholePeriodIsNotCalledPartial(t *testing.T) {
	out, _, err := runMetrics(t, http.StatusOK, `{"period":"1h","from":"2026-12-28T13:20:00Z",
		"to":"2026-12-28T14:20:11Z","counted_from":"2026-12-28T09:02:11Z","complete":true,
		"not_counted":[],"total_requests":4,"error_requests":0,"error_rate":0,"avg_duration_ms":2}`,
		"send-email", "--period", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Partial") || strings.Contains(out, "Not counted") {
		t.Errorf("a whole period printed:\n%s", out)
	}
}

func TestMetrics_WithoutAPeriodTheFiguresAreSaidToBeTotals(t *testing.T) {
	out, asked, err := runMetrics(t, http.StatusOK, totalsAnswer, "send-email")
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "function=send-email" {
		t.Errorf("asked %q", asked)
	}
	want := "Function:           send-email\nTotal requests:  9000\nError requests:  0\n" +
		"Error rate:      0.0%\nAvg duration:    5.0ms\nThese are totals since the slice last started.\n"
	if out != want {
		t.Errorf("printed:\n%s", out)
	}
}

func TestMetrics_AnotherPeriodIsRefusedBeforeAnyRequest(t *testing.T) {
	for _, bad := range []string{"", "30d", "1d", "24H"} {
		_, asked, err := runMetrics(t, http.StatusOK, periodAnswer, "send-email", "--period", bad)
		if err == nil || !strings.Contains(err.Error(), "1h, 24h or 7d") {
			t.Errorf("--period %q: %v", bad, err)
		}
		if len(asked) != 0 {
			t.Errorf("--period %q asked %q", bad, asked)
		}
	}
}

func TestMetrics_TotalsAreNeverShownAsAPeriods(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"a platform that ignores the period": {http.StatusOK, totalsAnswer},
		"another period than the one asked":  {http.StatusOK, periodAnswer},
		"a slice that cannot count one":      {http.StatusNotImplemented, `{"error":"this slice cannot count a period yet"}`},
	} {
		out, _, err := runMetrics(t, answer.status, answer.body, "send-email", "--period", "7d")
		if err == nil || !strings.Contains(err.Error(), "can't count a period yet") ||
			!strings.Contains(err.Error(), "without --period") {
			t.Errorf("%s: %v", name, err)
		}
		if out != "" {
			t.Errorf("%s printed:\n%s", name, out)
		}
	}
}

func TestMetrics_ASleepingSliceIsToldAsBefore(t *testing.T) {
	_, _, err := runMetrics(t, http.StatusServiceUnavailable, `{"error":"the slice is waking"}`,
		"send-email", "--period", "1h")
	if err == nil || !strings.Contains(err.Error(), "the slice is waking") || common.CodeOf(err) != "DRIFT-1012" {
		t.Errorf("a 503: %v", err)
	}
}
