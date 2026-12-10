package flow

// test.go — `drift flow test`: run a flow once, on the slice, and see every step.
//
// The run is the platform's: the slice's own runtime interprets the flow, so what
// the trace shows is what a call would do. A dry run, the default, reads the slice's
// real data and holds every write back; a live run writes, so it asks first.
//
// The flow that is run is the file the Driftfile names for the function when the
// project declares it, which is how a flow is tried before it is deployed, and the
// flow that is deployed when it does not. The input is what the caller would send,
// and the CLI shapes it into what the starting step hands on.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/cmd/project"
	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
)

type testOptions struct {
	input  string
	method string
	live   bool
	yes    bool
}

func getTestCmd() *cobra.Command {
	var o testOptions
	cmd := &cobra.Command{
		Use:   "test <function>",
		Short: "Run a flow once on the slice and see every step",
		Long: "Runs a flow on the slice's own runtime and prints each step that ran, the reply, and what the flow " +
			"wrote to its log.\n\n" +
			"A dry run, the default, reads the slice's real data and writes nothing: every write is held back and " +
			"counted. --live writes for real, once you have said yes, and cannot be undone.\n\n" +
			"The function is its label (\"POST /orders\", \"QUEUE jobs\") or its name (orders), with --method when " +
			"a name is not enough. When this project's Driftfile declares it, the file it names is the flow that " +
			"runs, so a flow can be tried before it is applied; otherwise the deployed flow is.\n\n" +
			"--input is a JSON file, or - for what is piped in, holding what the caller would send: the body of a " +
			"web request (its query string for a GET), the fields of a form, the body of a queue message. A " +
			"schedule is handed nothing.",
		Example: "  drift flow test orders\n  drift flow test \"POST /orders\" --input order.json\n" +
			"  echo '{\"email\":\"a@b.nl\"}' | drift flow test orders --input -\n  drift flow test orders --live --yes",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTest(cmd, args[0], o)
		},
	}
	cmd.Flags().StringVar(&o.input, "input", "", "A JSON file holding what the caller would send, or - to read it from standard input")
	cmd.Flags().StringVarP(&o.method, "method", "m", "", "The function's method, when its name is not enough")
	cmd.Flags().BoolVar(&o.live, "live", false, "Write for real: the run changes the slice's data, and asks first")
	cmd.Flags().BoolVar(&o.yes, "yes", false, "Agree to a live run without being asked")
	return cmd
}

// testSource is the flow a test runs and the function it runs as.
type testSource struct {
	target target
	raw    []byte
	// from says where the flow came from, for the line that opens the run.
	from string
	decl *common.FlowDeclaration
}

func runTest(cmd *cobra.Command, arg string, o testOptions) error {
	out := cmd.OutOrStdout()
	t, err := parseTarget(arg, o.method)
	if err != nil {
		return err
	}
	if o.input == "-" && o.live && !o.yes {
		return errors.New("a live run asks before it writes, and standard input carries the input: add --yes to agree to it")
	}

	src, err := testSourceFor(t)
	if err != nil {
		return err
	}
	facts, ok := project.ReadFlowFacts(src.raw)
	if !ok {
		return fmt.Errorf("%s is not a flow file: it is not one JSON object", src.from)
	}
	input, err := buildInput(cmd.InOrStdin(), o.input, src.target, facts)
	if err != nil {
		return err
	}

	if o.live {
		if !o.yes && !confirmLive(cmd, src) {
			return errors.New("nothing was run: a live run writes to the slice, and was not agreed to. Without --live the run writes nothing")
		}
	}

	mode := "Dry run"
	if o.live {
		mode = "Live run"
	}
	fmt.Fprintf(out, "%s of %s, from %s", mode, src.target.label(), src.from)
	if o.live {
		fmt.Fprintf(out, ": it writes to the slice.\n\n")
	} else {
		fmt.Fprintf(out, ": it reads the slice's data and writes nothing.\n\n")
	}

	res, err := common.RunFlowTest(src.raw, src.decl, input, o.live)
	if err != nil {
		return err
	}
	printRun(out, res, o.live)
	if !res.OK {
		msg := "it did not finish"
		if res.Error != nil {
			msg = res.Error.Message
		}
		return fmt.Errorf("the run failed: %s", msg)
	}
	return nil
}

// testSourceFor finds the flow to run and the function to run it as: the file the
// project's Driftfile names for the function, and failing that the deployed flow.
func testSourceFor(t target) (*testSource, error) {
	if src, err := localSource(t); err != nil || src != nil {
		return src, err
	}
	return deployedSource(t)
}

// localSource looks for the function in the Driftfile of the project the person is
// in. It answers nil, nil when there is none or the project does not declare the
// function, which is the deployed flow's cue; and an error for what the project
// does wrong, or for a function that is code.
func localSource(t target) (*testSource, error) {
	path, err := project.FindDriftfileFor(".")
	if err != nil {
		return nil, nil
	}
	c, err := project.CompileDriftfile(path)
	if err != nil {
		return nil, err
	}
	var flows, code []target
	byKey := map[string]atomic_cmd.FunctionSpec{}
	for _, s := range project.FunctionSpecs(c.Manifest) {
		method, name := s.Wire()
		tg := target{method: method, name: name}
		if s.IsFlow() {
			flows = append(flows, tg)
			byKey[tg.key()] = s
		} else {
			code = append(code, tg)
		}
	}
	chosen, err := pick(t, flows, "in this Driftfile")
	if err != nil {
		var several ambiguousError
		if errors.As(err, &several) {
			return nil, err
		}
		if _, isCode := pick(t, code, ""); isCode == nil {
			return nil, fmt.Errorf("%s is a function of code, and `drift flow test` runs flows", t.name)
		}
		return nil, nil // not this project's: the deployed flow, if there is one
	}
	// The compile above has held the file to the flow format, so what is read here is
	// a flow.
	spec := byKey[chosen.key()]
	raw, err := project.ReadFlowFile(spec.Dir, spec.Flow)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.Flow, err)
	}
	return &testSource{
		target: chosen, raw: raw, from: spec.Flow,
		decl: &common.FlowDeclaration{Name: chosen.name, Method: chosen.method, Declared: true, Secrets: spec.Secrets, Env: spec.Env},
	}, nil
}

// deployedSource reads the flow the slice runs for the function.
func deployedSource(t target) (*testSource, error) {
	chosen, err := deployedTarget(t)
	if err != nil {
		return nil, err
	}
	read, err := common.ReadFlowFromPlatform(chosen.name, chosen.method, 0)
	if err != nil {
		return nil, err
	}
	return &testSource{
		target: chosen, raw: read.Flow, from: fmt.Sprintf("the deployed flow (version %d)", read.Version),
		decl: &common.FlowDeclaration{Name: chosen.name, Method: chosen.method},
	}, nil
}

// deployedTarget finds which deployed function a target names, among the flows the
// slice runs.
func deployedTarget(t target) (target, error) {
	fns, err := atomic_cmd.DeployedFunctions()
	if err != nil {
		return target{}, err
	}
	var flows, code []target
	for _, f := range fns {
		tg := target{method: strings.ToLower(f.Method), name: f.Name}
		if f.Kind == "flow" {
			flows = append(flows, tg)
		} else {
			code = append(code, tg)
		}
	}
	chosen, err := pick(t, flows, "on this slice")
	if err != nil {
		var several ambiguousError
		if _, isCode := pick(t, code, ""); isCode == nil && !errors.As(err, &several) {
			return target{}, fmt.Errorf("%s is a function of code, and this command works on flows", t.name)
		}
		return target{}, err
	}
	return chosen, nil
}

// ─── the input ───────────────────────────────────────────────────────────────

// buildInput shapes what the person gave into what the step that starts the flow
// hands on (the platform's docs of a flow, section 4): the trigger's own output.
// With nothing given, a web flow gets an empty request, a form no fields and a
// queue an empty message.
func buildInput(stdin io.Reader, source string, t target, f project.FlowFacts) (json.RawMessage, error) {
	data := json.RawMessage(`{}`)
	if source != "" {
		raw, err := readInput(stdin, source)
		if err != nil {
			return nil, err
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("the input is not JSON: %s must hold one JSON value", source)
		}
		data = raw
	}
	if f.Trigger == "t.cron" {
		if source != "" {
			return nil, errors.New("a schedule hands its flow nothing, so there is no input to give: leave --input out")
		}
		cron, _ := f.TriggerCfg["cron"].(string)
		return marshal(map[string]any{"scheduled": time.Now().UTC().Format(time.RFC3339), "cron": cron})
	}

	switch f.Trigger {
	case "t.http":
		verb, _ := f.TriggerCfg["method"].(string)
		in := map[string]any{
			"method": verb, "path": "/api/" + t.name,
			"params": map[string]any{}, "headers": map[string]any{},
		}
		if strings.EqualFold(verb, "GET") {
			in["query"], in["body"] = data, nil
		} else {
			in["query"], in["body"] = map[string]any{}, data
		}
		return marshal(in)
	case "t.form":
		return marshal(map[string]any{"form": data, "page": "/", "method": "POST", "path": "/api/" + t.name})
	case "t.queue":
		return marshal(map[string]any{"id": "test", "tries": 1, "body": data})
	}
	return nil, fmt.Errorf("this flow is started by %q, which this CLI cannot hand an input to", f.Trigger)
}

func marshal(v map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	return raw, err
}

// readInput reads the file the input is in, or what is piped in for "-".
func readInput(stdin io.Reader, source string) ([]byte, error) {
	if source == "-" {
		raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return nil, fmt.Errorf("read the input from standard input: %w", err)
		}
		return raw, nil
	}
	raw, err := os.ReadFile(source) // #nosec G304 -- the file the person named
	if err != nil {
		return nil, fmt.Errorf("read the input: %w", err)
	}
	return raw, nil
}

// ─── the question ────────────────────────────────────────────────────────────

// confirmLive asks whether to write for real. Nobody at the other end, or any
// answer but yes, is a no: a run that writes is never started by a silence.
func confirmLive(cmd *cobra.Command, src *testSource) bool {
	fmt.Fprintf(cmd.ErrOrStderr(),
		"A live run of %s writes to the slice: documents, queue messages, files, cache entries and rows. "+
			"Nothing undoes it. Run it for real? [y/N] ", src.target.label())
	line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// ─── the answer ──────────────────────────────────────────────────────────────

// printRun shows a run: every step that ran, the reply, the log, and how it came
// out. What the reply says is the flow's; the lines about the run are the CLI's.
func printRun(out io.Writer, res *common.FlowTestResult, live bool) {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for i, e := range res.Trace {
		name := e.Name
		if e.Iter > 0 {
			name += fmt.Sprintf(" (round %d)", e.Iter+1)
		}
		detail := e.Note
		if e.Port != "" && e.Port != "out" {
			detail = strings.TrimSpace("took the " + e.Port + " exit. " + detail)
		}
		for _, w := range e.Warns {
			detail = strings.TrimSpace(detail + " (" + w + ")")
		}
		if detail == "" {
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%d ms\n", i+1, e.Status, name, e.MS)
			continue
		}
		fmt.Fprintf(tw, "  %d\t%s\t%s\t%d ms\t%s\n", i+1, e.Status, name, e.MS, detail)
	}
	_ = tw.Flush()

	fmt.Fprintf(out, "\nReply: %d%s\n", res.Reply.Status, replyKind(res.Reply))
	for _, line := range replyLines(res.Reply) {
		fmt.Fprintf(out, "  %s\n", line)
	}
	if len(res.Logs) > 0 {
		fmt.Fprintf(out, "\nLog:\n")
		for _, l := range res.Logs {
			fmt.Fprintf(out, "  %s\n", l)
		}
	}
	if res.Error != nil {
		fmt.Fprintf(out, "\nStopped: %s\n", res.Error.Message)
	}
	writes := fmt.Sprintf("%d %s", res.Writes, plural(res.Writes, "write", "writes"))
	switch {
	case live:
		fmt.Fprintf(out, "\nDone in %d ms. %s made.\n", res.MS, writes)
	default:
		fmt.Fprintf(out, "\nDone in %d ms. %s held back: a dry run writes nothing.\n", res.MS, writes)
	}
}

// replyKind is the reply's content type, in brackets after its status, or nothing.
func replyKind(r common.FlowReply) string {
	for k, v := range r.Headers {
		if strings.EqualFold(k, "Content-Type") {
			if s, ok := v.(string); ok && s != "" {
				return " (" + s + ")"
			}
		}
	}
	return ""
}

// replyLines is what the flow answered with, a line each: its message when it is
// a failure, and its body, indented when it is JSON.
func replyLines(r common.FlowReply) []string {
	var lines []string
	if r.Message != "" {
		lines = append(lines, r.Message)
	}
	body := strings.TrimSpace(string(r.Body))
	if body == "" || body == "null" {
		if len(lines) == 0 {
			lines = append(lines, "(no body)")
		}
		return lines
	}
	var text string
	if json.Unmarshal(r.Body, &text) == nil {
		return append(lines, strings.Split(strings.TrimRight(text, "\n"), "\n")...)
	}
	var pretty strings.Builder
	enc := json.NewEncoder(&pretty)
	enc.SetIndent("", "  ")
	var v any
	if json.Unmarshal(r.Body, &v) == nil && enc.Encode(v) == nil {
		return append(lines, strings.Split(strings.TrimRight(pretty.String(), "\n"), "\n")...)
	}
	return append(lines, body)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
