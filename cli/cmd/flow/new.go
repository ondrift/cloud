package flow

// new.go — `drift flow new`: a flow to start from.
//
// It writes the smallest flow that is valid for how it is started, and prints the
// block of the Driftfile that declares it. Every part of the printed block is
// something the Driftfile has to agree with the flow about, so the file and the
// block are made together, from the same facts, and checked together.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ondrift/cloud/cli/cmd/project"
	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
)

// The four ways a flow is started, as `--trigger` spells them.
const (
	triggerHTTP  = "http"
	triggerForm  = "form"
	triggerQueue = "queue"
	triggerCron  = "cron"
)

// starterCron is the schedule a new schedule flow runs on: every day at three in the
// morning, UTC, with the editor's own description of it so the Portal reads it as a
// schedule the person set.
const starterCron = "0 3 * * *"

// starterMemory is what a new flow function books, in the block that is printed. A
// flow runs in the platform's own runtime, so this is the Node floor with room.
const starterMemory = "16MiB"

func getNewCmd() *cobra.Command {
	var trigger, route string
	cmd := &cobra.Command{
		Use:   "new <name> --trigger http|form|queue|cron",
		Short: "Write a flow to start from, and print the Driftfile block that declares it",
		Long: "Writes flows/<name>.flow.json: the smallest valid flow for the way it is started, and prints the " +
			"`function` block to put inside a backend of the Driftfile's atomic block.\n\n" +
			"  http    a web request, answered with a reply\n" +
			"  form    a form posted from a site, answered with a redirect\n" +
			"  queue   a message on a queue, taken one at a time\n" +
			"  cron    a schedule, every day at 03:00 UTC\n\n" +
			"--route is the function's route (for a web request, a name and then an address with parts such as " +
			"orders/:id), or the queue's name for a queue flow. It defaults to the flow's name.",
		Example: "  drift flow new orders --trigger http\n  drift flow new orders --trigger http --route orders/:id\n" +
			"  drift flow new welcome --trigger queue --route welcome-mail\n  drift flow new nightly --trigger cron",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := plan(args[0], trigger, route)
			if err != nil {
				return err
			}
			return s.write(cmd)
		},
	}
	cmd.Flags().StringVar(&trigger, "trigger", "", "How the flow is started: http, form, queue or cron (required)")
	cmd.Flags().StringVar(&route, "route", "", "The function's route, or the queue's name for a queue flow (default: the flow's name)")
	return cmd
}

// starter is a flow about to be written: the file, and the block that declares it.
type starter struct {
	name    string // flows/<name>.flow.json, without the folder and the suffix
	path    string // flows/<name>.flow.json
	trigger string
	label   string // POST /orders, QUEUE jobs
	cron    string // the schedule of a schedule flow
	body    string // the file
}

// unsafeInRoute is what a route or a queue's name has no place for.
var unsafeInRoute = regexp.MustCompile(`[^a-z0-9]+`)

// slug turns a flow's name into something that may be a route or a queue: lower
// case letters and digits, joined by hyphens.
func slug(name string) string {
	return strings.Trim(unsafeInRoute.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

// fileName is what a flow's name may be made of. The Driftfile format's own pattern
// for the path is checked beside it, when this machine holds the format.
var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// plan works out what to write from the three things the person said, refusing any
// that cannot make a flow that is valid and a block that agrees with it.
func plan(name, trigger, route string) (*starter, error) {
	if !fileName.MatchString(name) {
		return nil, fmt.Errorf("%q is not a name for a flow file: use letters, digits, . _ and -, starting with a letter or a digit", name)
	}
	s := &starter{name: name, path: "flows/" + name + ".flow.json", trigger: trigger}
	if why := project.FlowPathProblem(s.path); why != "" {
		return nil, fmt.Errorf("%s %s", s.path, why)
	}
	if route == "" {
		route = slug(name)
	}
	route = strings.TrimPrefix(route, "/")

	var method string
	switch trigger {
	case triggerHTTP:
		suffix, err := splitAddress(route)
		if err != nil {
			return nil, err
		}
		method, s.label = "POST", "POST /"+route
		s.body = httpStarter(suffix)
	case triggerForm:
		method, s.label = "POST", "POST /"+route
		s.body = formStarter()
	case triggerQueue:
		method, s.label = "QUEUE", "QUEUE "+route
		s.body = queueStarter(route)
	case triggerCron:
		method, s.label = "POST", "POST /"+route
		s.cron = starterCron
		s.body = cronStarter()
	case "":
		return nil, errors.New("say how the flow is started: --trigger http, form, queue or cron")
	default:
		return nil, fmt.Errorf("%q is not a way to start a flow: --trigger is http, form, queue or cron", trigger)
	}

	// The function's route and the file's path are held to the Driftfile format the
	// platform serves, so the block that is printed is one the compile accepts.
	entry := map[string]any{"route": route, "method": strings.ToLower(method), "flow": s.path}
	if err := project.CheckFunctionEntry(entry); err != nil {
		var problems project.ParseErrors
		if errors.As(err, &problems) {
			return nil, fmt.Errorf("the route %q does not make a function a Driftfile accepts: %s", route, strings.Join(problems, "; "))
		}
		return nil, err
	}
	// And the flow is held to the flow format: a file this command writes is a flow.
	problems, err := project.FlowShapeProblems([]byte(s.body))
	if err != nil && !errors.Is(err, project.ErrNoFlowSchema) {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%q cannot start a %s flow: %s", route, trigger, strings.Join(problems, "; "))
	}
	// The label has to agree with the step that starts the flow, by the rules the
	// compile holds it to, so what is printed is accepted by `drift apply`.
	if disagree := project.FlowLabelProblems(s.path, s.label, strings.ToLower(method), route, s.cron, []byte(s.body)); len(disagree) > 0 {
		return nil, fmt.Errorf("the route %q does not suit a %s flow: %s", route, trigger, strings.Join(disagree, "; "))
	}
	return s, nil
}

// splitAddress finds the address a web flow's request step ends with: from the
// first part of the route that is a parameter such as :id. What is before it is the
// function's own name, which the flow does not repeat, so a route with no parameter
// has no address of its own. A parameter is a whole part of the route.
func splitAddress(route string) (suffix string, err error) {
	parts := strings.Split(route, "/")
	for i, part := range parts {
		switch {
		case strings.HasPrefix(part, ":") && i == 0:
			return "", fmt.Errorf("the route %q begins with the part %s: a route begins with a name, such as orders/%s", route, part, part)
		case strings.HasPrefix(part, ":"):
			return "/" + strings.Join(parts[i:], "/"), nil
		case strings.Contains(part, ":"):
			return "", fmt.Errorf("the route %q has a colon inside the part %q: a parameter is a whole part, such as :id", route, part)
		}
	}
	return "", nil
}

// write puts the file down, refusing to replace one, and says what to do next.
func (s *starter) write(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	if _, err := os.Stat(s.path); err == nil {
		return fmt.Errorf("%s exists already: choose another name, or delete it first", s.path)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("make the flows folder: %w", err)
	}
	if err := os.WriteFile(s.path, []byte(s.body), 0o644); err != nil { // #nosec G306 -- a file of the person's own project
		return fmt.Errorf("write %s: %w", s.path, err)
	}

	fmt.Fprintf(out, "%s Wrote %s: %s.\n\n", common.Check(), s.path, s.describe())
	fmt.Fprintf(out, "Declare it inside a backend of the Driftfile's atomic block:\n\n")
	fmt.Fprintf(out, "    function %q {\n", s.label)
	fmt.Fprintf(out, "      flow   = %q\n", s.path)
	fmt.Fprintf(out, "      memory = %q\n", starterMemory)
	if s.cron != "" {
		fmt.Fprintf(out, "      cron   = %q\n", s.cron)
	}
	fmt.Fprintf(out, "    }\n\n")
	if s.cron != "" {
		fmt.Fprintf(out, "The schedule is in two places that must agree: the flow's schedule step and the function's cron.\n")
	}
	fmt.Fprintf(out, "Check it with `drift flow check`, and ship it with `drift apply`.\n")
	return nil
}

// describe says what the file does, in a clause.
func (s *starter) describe() string {
	switch s.trigger {
	case triggerHTTP:
		return "a web request that is answered with a reply"
	case triggerForm:
		return "a form that is answered with a redirect to /thanks"
	case triggerQueue:
		return "a message on a queue, taken and logged"
	}
	return "a schedule that runs every day at 03:00 UTC and writes to the log"
}

// ─── the files ───────────────────────────────────────────────────────────────

// Each starter is a trigger step and one step after it, joined, laid out the way
// the editor lays a flow out: the steps a card width apart, and the counters the
// editor numbers new steps and connections from.

func httpStarter(suffix string) string {
	return fmt.Sprintf(`{
  "v": 1,
  "seq": 2,
  "eseq": 1,
  "settings": { "timeout": 10 },
  "nodes": [
    { "id": "n1", "type": "t.http", "name": "A web request arrives", "x": 0, "y": 0,
      "cfg": { "method": "POST", "suffix": %q, "who": "anyone", "fields": [] } },
    { "id": "n2", "type": "r.end", "name": "Reply to the caller", "x": 336, "y": 0,
      "cfg": { "outcome": "ok", "status": 200, "kind": "json",
               "json": { "t": "object", "items": [ { "k": "ok", "v": { "t": "bool", "v": true } } ] },
               "text": [], "location": [], "message": [], "headers": [] } }
  ],
  "edges": [
    { "id": "e1", "from": "n1", "port": "out", "to": "n2" }
  ]
}
`, suffix)
}

func formStarter() string {
	return `{
  "v": 1,
  "seq": 2,
  "eseq": 1,
  "settings": { "timeout": 10 },
  "nodes": [
    { "id": "n1", "type": "t.form", "name": "A form on my site is sent", "x": 0, "y": 0,
      "cfg": { "site": "/", "then": "thanks", "fields": [] } },
    { "id": "n2", "type": "r.end", "name": "Thank the visitor", "x": 336, "y": 0,
      "cfg": { "outcome": "ok", "status": 302, "kind": "redirect",
               "json": { "t": "object", "items": [] },
               "text": [], "location": [ "/thanks" ], "message": [], "headers": [] } }
  ],
  "edges": [
    { "id": "e1", "from": "n1", "port": "out", "to": "n2" }
  ]
}
`
}

func queueStarter(queue string) string {
	return fmt.Sprintf(`{
  "v": 1,
  "seq": 2,
  "eseq": 1,
  "settings": { "timeout": 10 },
  "nodes": [
    { "id": "n1", "type": "t.queue", "name": "A message arrives on a queue", "x": 0, "y": 0,
      "cfg": { "queue": %q } },
    { "id": "n2", "type": "l.log", "name": "Write to the log", "x": 336, "y": 0,
      "cfg": { "msg": [ "A message arrived." ] } }
  ],
  "edges": [
    { "id": "e1", "from": "n1", "port": "out", "to": "n2" }
  ]
}
`, queue)
}

func cronStarter() string {
	return `{
  "v": 1,
  "seq": 2,
  "eseq": 1,
  "settings": { "timeout": 10 },
  "nodes": [
    { "id": "n1", "type": "t.cron", "name": "On a schedule", "x": 0, "y": 0,
      "cfg": { "sch": { "mode": "every", "n": 1, "unit": "days", "at": "03:00", "minute": 0, "days": [ 1 ], "dom": 1, "cron": "0 3 * * *" },
               "cron": "0 3 * * *" } },
    { "id": "n2", "type": "l.log", "name": "Write to the log", "x": 336, "y": 0,
      "cfg": { "msg": [ "The schedule ran." ] } }
  ],
  "edges": [
    { "id": "e1", "from": "n1", "port": "out", "to": "n2" }
  ]
}
`
}
