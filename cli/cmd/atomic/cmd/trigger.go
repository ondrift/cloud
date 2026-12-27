package atomic_cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

// trigger is one row of `GET /ops/trigger/list`. A schedule also carries when it
// runs next and, once it has run since the slice last started, how its last run
// ended. A platform that sends neither is one that keeps neither.
type trigger struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Source   string      `json:"source"`
	Path     string      `json:"path"`
	Schedule string      `json:"schedule"`
	NextRun  string      `json:"next_run"`
	LastRun  *triggerRun `json:"last_run"`
}

type triggerRun struct {
	At      string `json:"at"`
	Outcome string `json:"outcome"` // "ok" or "failed"
	Reason  string `json:"reason"`
}

// noRunKnown is what a schedule with no last run says. The platform forgets the
// runs when the slice restarts, so it is not a claim that the schedule never ran.
const noRunKnown = "none known since the slice last started"

func Trigger() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "trigger",
		Short: "List a slice's triggers, run a schedule now, or remove a trigger",
		Long: "A function's triggers are declared in the Driftfile: a function labelled QUEUE and the queue it " +
			"drains (with `poll` and `max_retries` to tune it), and a `cron` for a schedule. Nothing here " +
			"registers one. `list` shows what the slice is running and when each schedule last ran and runs " +
			"next, `run` runs a schedule now, and `unregister` removes a trigger the Driftfile no longer " +
			"declares.",
		Example: "  drift atomic trigger list\n  drift atomic trigger run nightly\n" +
			"  drift atomic trigger unregister order-processor",
		GroupID: "operations",
	}

	cmd.AddCommand(triggerListCmd(), triggerRunCmd(), triggerUnregisterCmd())
	return cmd
}

func triggerListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all registered triggers",
		Long: "Lists the slice's triggers. A schedule also shows its last run (when it started, whether it " +
			"worked, and why not if it failed) and its next run, in UTC. The slice keeps the last run " +
			"until it restarts.",
		Example: "  drift atomic trigger list",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := common.DoRequest(
				http.MethodGet,
				common.APIBaseURL+"/ops/trigger/list",
				nil,
			)
			if err != nil {
				e := common.TransportError("list triggers", err)
				return e
			}
			defer resp.Body.Close()

			b, err := common.CheckResponse(resp, "list triggers")
			if err != nil {
				return err
			}

			var triggers []trigger
			if err := json.Unmarshal(b, &triggers); err != nil || len(triggers) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No triggers registered.")
				return nil
			}

			renderTriggers(cmd.OutOrStdout(), triggers)
			return nil
		},
	}
}

// renderTriggers prints the table, then why each schedule's last run failed. The
// two columns about runs are there only when the platform says anything about
// them.
func renderTriggers(w io.Writer, triggers []trigger) {
	runs := false
	for _, t := range triggers {
		if t.NextRun != "" || t.LastRun != nil {
			runs = true
		}
	}

	rows := make([][]string, 0, len(triggers))
	for _, t := range triggers {
		detail := ""
		switch t.Type {
		case "queue":
			detail = t.Source
		case "webhook":
			detail = t.Path
		case "schedule":
			detail = t.Schedule
		}
		row := []string{t.Name, t.Type, detail}
		if runs {
			last, next := "", ""
			if t.Type == "schedule" {
				last, next = lastRunLabel(t.LastRun), runTime(t.NextRun, "2006-01-02 15:04 UTC")
			}
			row = append(row, last, next)
		}
		rows = append(rows, row)
	}

	header := []string{"NAME", "TYPE", "SOURCE / SCHEDULE"}
	rule := []string{strings.Repeat("-", 32), strings.Repeat("-", 10), strings.Repeat("-", 18)}
	widths := []int{32, 10, 0}
	if runs {
		header = append(header, "LAST RUN", "NEXT RUN")
		widths = []int{32, 10, len(header[2]), len(header[3]), 0}
		for _, r := range rows {
			for i := 2; i < len(widths)-1; i++ {
				widths[i] = max(widths[i], len(r[i]))
			}
		}
		rule = []string{rule[0], rule[1], strings.Repeat("-", widths[2]), strings.Repeat("-", widths[3]), strings.Repeat("-", 20)}
	}

	for _, r := range append([][]string{header, rule}, rows...) {
		var line strings.Builder
		for i, cell := range r {
			if i == len(r)-1 {
				line.WriteString(cell)
				break
			}
			fmt.Fprintf(&line, "%-*s  ", widths[i], cell)
		}
		fmt.Fprintln(w, line.String())
	}

	first := true
	for _, t := range triggers {
		if t.LastRun == nil || t.LastRun.Outcome != "failed" || t.LastRun.Reason == "" {
			continue
		}
		if first {
			fmt.Fprintln(w)
			first = false
		}
		fmt.Fprintf(w, "%s failed its last run: %s\n", t.Name, strings.Join(strings.Fields(t.LastRun.Reason), " "))
	}
}

func lastRunLabel(r *triggerRun) string {
	if r == nil {
		return noRunKnown
	}
	return r.Outcome + ", " + runTime(r.At, "2006-01-02 15:04:05 UTC")
}

// runTime writes one of the platform's RFC 3339 times in UTC. A value it cannot
// read is printed as it came.
func runTime(at, layout string) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return at
	}
	return t.UTC().Format(layout)
}

func triggerRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "run <name>",
		Short: "Run a schedule now, without waiting for its time",
		Long: "Starts the function of a schedule now, with the call its own time would make. The command " +
			"returns as soon as the run has started. `drift atomic trigger list` shows how it ended, and the " +
			"function's output is in `drift atomic logs <function>`. The next run keeps its time.",
		Example:      "  drift atomic trigger run nightly",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			payload, _ := json.Marshal(map[string]string{"name": name})
			resp, err := common.DoJSONRequest(
				http.MethodPost,
				common.APIBaseURL+"/ops/trigger/run",
				bytes.NewBuffer(payload),
			)
			if err != nil {
				return common.TransportError("run the schedule", err)
			}
			defer resp.Body.Close()

			b, err := common.CheckResponse(resp, "run the schedule")
			if err != nil {
				return runRefusal(name, err)
			}

			var started struct {
				StartedAt string `json:"started_at"`
			}
			at := ""
			if json.Unmarshal(b, &started) == nil && started.StartedAt != "" {
				at = " at " + runTime(started.StartedAt, "2006-01-02 15:04:05 UTC")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Schedule %q started%s. When it has ended, `drift atomic trigger list` shows how.\n", name, at)
			return nil
		},
	}
}

// runRefusal says what to do about a run the platform refused. It keeps the
// platform's own sentence and reads only the status.
func runRefusal(name string, err error) error {
	var api *common.APIError
	if !errors.As(err, &api) {
		return err
	}
	switch {
	case api.NoSuchRoute():
		return fmt.Errorf("Couldn't run the schedule: this slice's platform cannot run a schedule on demand yet. It still runs at its own times.")
	case api.Status == http.StatusNotFound:
		return fmt.Errorf("%w\nThe name asked for was %q. `drift atomic trigger list` shows the names the slice has.", err, name)
	case api.Status == http.StatusBadRequest:
		return fmt.Errorf("%w\n%q is not run by a clock. `drift atomic trigger list` shows which triggers are of type schedule.", err, name)
	}
	return err
}

func triggerUnregisterCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "unregister <name>",
		Short:   "Unregister a trigger by name",
		Example: "  drift atomic trigger unregister order-processor",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			payload, _ := json.Marshal(map[string]string{"name": name})
			resp, err := common.DoJSONRequest(
				http.MethodDelete,
				common.APIBaseURL+"/ops/trigger/unregister",
				bytes.NewBuffer(payload),
			)
			if err != nil {
				e := common.TransportError("unregister the trigger", err)
				return e
			}
			defer resp.Body.Close()

			if _, err := common.CheckResponse(resp, "unregister the trigger"); err != nil {
				return err
			}

			fmt.Printf("Trigger %q unregistered\n", name)
			return nil
		},
	}
}
