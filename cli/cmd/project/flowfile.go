package project

// flowfile.go — reading a flow file, checking its shape, and reading out of it the
// few facts the Driftfile has to agree with.
//
// A flow is a function a person builds from steps instead of writing code. It is
// declared with a `flow` block beside a backend's `function` blocks, and its
// program is a JSON file, `flows/<name>.flow.json`, that the block names with
// `file = "..."` where a function names a handler. The platform owns the format of
// that file and everything that compares one part of it with another (a cycle, a
// reference to a step that does not come before, a limit). This CLI holds none of
// that. It does three things with the file, and they are the only three:
//
//  1. it checks the file against the JSON Schema the platform serves, which this
//     machine caches (common/flowschema.go), so a mistake in the shape is found on
//     the laptop and named by its path;
//  2. it reads which step starts the flow, so the flow's label can be held to
//     it: a flow that answers POST /orders and a block labelled GET /orders
//     would deploy and then never be called;
//  3. it reads which secrets and variables the flow refers to, so the block can
//     be held to declaring them: a Driftfile diff has to show which functions and
//     flows gained a credential.
//
// A flow block compiles to the entry a function block does, with a `flow` key in
// place of a `handler`, so the document, the plan and the platform see one kind of
// slot. The first way a flow was declared, a function block that names its flow
// with `flow = "..."`, still compiles to the same entry and says once that it is
// deprecated (flowOnAFunction).
//
// Whatever else is wrong with a flow is the platform's to say, at `drift plan` and
// at deploy, and it says it with the same words wherever the flow came from.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ondrift/cloud/cli/common"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// maxFlowFileBytes is the largest flow file the platform deploys: 256 KiB.
const maxFlowFileBytes = 256 << 10

// flowBlockExample is how a flow is declared, for the messages that send someone to it.
const flowBlockExample = `flow "POST /orders" { file = "flows/orders.flow.json" memory = "16MiB" }`

// flowOnAFunction is the spelling a flow was first declared with: a function block that
// names its flow where it would name a handler. A flow is a block of its own now, so the
// two kinds of slot are told apart where they are written. The old spelling still works
// and says so once.
var flowOnAFunction = common.Deprecation{
	Old:         "a function block with flow =",
	New:         "a flow block with file =",
	RemoveAfter: "the next release",
	Because:     "A flow is declared as " + flowBlockExample + ".",
}

// ErrNoFlowSchema is returned when this machine has never fetched the flow format,
// so a flow file cannot be checked. It is the flow format's DRIFT-1008, and has the
// same remedy: any command that reaches the platform fetches it.
var ErrNoFlowSchema = common.Failf(common.CodeNoFlowSchema,
	"this machine has no copy of the flow format yet, so a flow file cannot be checked.\n"+
		"  The platform defines the format and this CLI fetches it on first contact:\n"+
		"  run any online command once (`drift account login`, `drift slice list`) and it is\n"+
		"  cached at ~/.drift/flow.schema.json. If it is not there after that, the platform\n"+
		"  does not serve flows yet.")

// compiledFlowSchema is the flow format compiled once per process, and
// compiledFlowFrom the document it was compiled from: the memo answers only while
// the copy on disk holds those bytes, as the Driftfile's does.
var (
	compiledFlowSchema *jsonschema.Schema
	compiledFlowFrom   []byte
)

// loadFlowSchema compiles this machine's copy of the flow format, or returns nil
// when it has none. A copy that is corrupt is reported and not ignored.
func loadFlowSchema() (*jsonschema.Schema, error) {
	raw, rerr := common.LocalFlowSchema()
	if rerr != nil {
		return nil, nil
	}
	if compiledFlowSchema != nil && bytes.Equal(raw, compiledFlowFrom) {
		return compiledFlowSchema, nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("the cached flow schema is not valid JSON (%v): delete ~/.drift/flow.schema.json "+
			"and run any online command to fetch it again", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("flow.schema.json", doc); err != nil {
		return nil, fmt.Errorf("the cached flow schema could not be loaded: %w", err)
	}
	sch, err := c.Compile("flow.schema.json")
	if err != nil {
		return nil, fmt.Errorf("the cached flow schema could not be compiled: %w", err)
	}
	compiledFlowSchema, compiledFlowFrom = sch, raw
	return sch, nil
}

// flowPathProblem says what is wrong with the path a Driftfile gives a flow file,
// or returns "" for one that names a file of the project's flows folder.
//
// This is a question about the laptop and not about the format: the path is read
// from the disk, so it must never name anything outside `flows/`, whatever the
// document's own pattern for it would say afterwards. A path is a file directly in
// the folder, spelled as it would be written (no `..`, no leading slash or dot).
func flowPathProblem(rel string) string {
	switch {
	case rel == "":
		return "names no file"
	case filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`):
		return "is an absolute path"
	case strings.Contains(rel, `\`):
		return "has a backslash in it"
	case strings.Contains(rel, ".."):
		return "has `..` in it"
	case !strings.HasPrefix(rel, "flows/"):
		return "is not in the flows folder"
	}
	name := strings.TrimPrefix(rel, "flows/")
	switch {
	case strings.Contains(name, "/"):
		return "is in a folder of the flows folder, and a flow file is directly in it"
	case strings.HasPrefix(name, "."):
		return "is a hidden file"
	case !strings.HasSuffix(name, ".flow.json"):
		return "does not end in .flow.json"
	}
	return ""
}

// readFlowFile reads the flow file a Driftfile names, relative to the Driftfile's
// directory. It reads a regular file of at most the size a flow may be, and nothing
// else: a link is refused, so a repository cannot make the CLI read and send a file
// from somewhere else on this machine by naming a link.
func readFlowFile(baseDir, rel string) ([]byte, error) {
	full := filepath.Join(baseDir, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	switch {
	case err != nil && os.IsNotExist(err):
		return nil, fmt.Errorf("%s does not exist", rel)
	case err != nil:
		return nil, fmt.Errorf("%s cannot be read: %v", rel, err)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", rel)
	case info.Size() > maxFlowFileBytes:
		return nil, fmt.Errorf("%s is %d KiB, and a flow is at most %d KiB", rel, (info.Size()+1023)>>10, maxFlowFileBytes>>10)
	}
	raw, err := os.ReadFile(full) // #nosec G304 — a file of the flows folder the user's own Driftfile names, checked above
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %v", rel, err)
	}
	return raw, nil
}

// ReadFlowFile reads the flow file a Driftfile names, relative to the Driftfile's
// directory, with the limits readFlowFile holds the compile to.
func ReadFlowFile(baseDir, rel string) ([]byte, error) { return readFlowFile(baseDir, rel) }

// FlowPathProblem says what is wrong with the path of a flow file, or returns ""
// for one that names a file of the flows folder.
func FlowPathProblem(rel string) string { return flowPathProblem(rel) }

// CheckFunctionEntry holds one function's entry in the compiled document to the
// Driftfile format the platform serves, so a route, a queue and a flow path are
// refused by the platform's own rules. It returns nil when this machine holds no
// copy of the format: a later compile says what is wrong then.
func CheckFunctionEntry(entry map[string]any) error {
	doc := map[string]any{
		"slice": "flow-new",
		"atomic": map[string]any{"backends": []any{
			map[string]any{"name": "default", "functions": []any{entry}},
		}},
	}
	errs := validateAgainstSchema(doc)
	if len(errs) == 0 {
		return nil
	}
	// The messages lead with where in the document they are, which a function
	// entry made a moment ago has no use for.
	clean := make(ParseErrors, len(errs))
	for i, e := range errs {
		clean[i] = flowAtPrefix.ReplaceAllString(e, "")
	}
	return clean
}

// FlowShapeProblems checks a flow file's bytes against the format on this machine
// and returns what is wrong with them, each as one line that names the place in the
// file. An empty list means the file has the shape of a flow, which is as far as
// this machine can say: the platform checks the rest.
//
// ErrNoFlowSchema is returned when there is no format to check against.
func FlowShapeProblems(raw []byte) ([]string, error) {
	if len(raw) > maxFlowFileBytes {
		return []string{fmt.Sprintf("the file is %d KiB, and a flow is at most %d KiB", (len(raw)+1023)>>10, maxFlowFileBytes>>10)}, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return []string{"the file is empty"}, nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return []string{fmt.Sprintf("the file is not valid JSON: %v", err)}, nil
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return []string{`the file must be one JSON object with the keys "v", "nodes" and "edges"`}, nil
	}

	sch, err := loadFlowSchema()
	if err != nil {
		return nil, err
	}
	if sch == nil {
		return nil, ErrNoFlowSchema
	}

	// A file written for a format newer than the platform runs has a shape the
	// platform does not know, so its shape is not read at all. The format a
	// platform runs is the schema's own statement of it.
	if v, ok := root["v"].(json.Number); ok {
		if n, nerr := v.Int64(); nerr == nil && common.FlowSchemaFormat() > 0 && n > int64(common.FlowSchemaFormat()) {
			return []string{fmt.Sprintf("the file is written in format %d, and the flow format on this machine runs formats up to %d",
				n, common.FlowSchemaFormat())}, nil
		}
	}

	verr := sch.Validate(doc)
	if verr == nil {
		return nil, nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(verr, &ve) {
		return []string{fmt.Sprintf("the file could not be checked: %v", verr)}, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, leaf := range flowLeaves(ve) {
		line := flowProblemLine(root, leaf)
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		out = append(out, "the file is not shaped as a flow is")
	}
	return out, nil
}

// flowLeaves flattens a validation error into the failures that have nothing
// below them, which are the actual violations.
func flowLeaves(e *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(e.Causes) == 0 {
		return []*jsonschema.ValidationError{e}
	}
	var out []*jsonschema.ValidationError
	for _, c := range e.Causes {
		out = append(out, flowLeaves(c)...)
	}
	return out
}

// flowAtPrefix is the `at '/nodes/0/cfg': ` the schema library leads a message
// with. The place is written again by flowProblemLine, in the file's own terms.
var flowAtPrefix = regexp.MustCompile(`^at '[^']*': `)

// flowProblemLine says one violation in the terms of the file: where it is
// (`nodes[1].cfg.coll`), the step it is in when it is in one, and what is wrong.
func flowProblemLine(root map[string]any, leaf *jsonschema.ValidationError) string {
	what := flowAtPrefix.ReplaceAllString(strings.TrimSpace(leaf.Error()), "")
	loc := leaf.InstanceLocation
	// A choice the file got wrong is said with the list it chooses from, and the
	// library does not say what the file has, which is the half a person needs.
	if _, isEnum := leaf.ErrorKind.(*kind.Enum); isEnum {
		if got, found := flowValueAt(root, loc); found {
			what += " (the file has " + flowQuote(got) + ")"
		}
	}
	if len(loc) == 0 {
		return "the file: " + what
	}
	place := flowPlace(loc)
	if len(loc) >= 2 && loc[0] == "nodes" {
		if idx, err := strconv.Atoi(loc[1]); err == nil {
			if nodes, ok := root["nodes"].([]any); ok && idx < len(nodes) {
				if n, ok := nodes[idx].(map[string]any); ok {
					id, _ := n["id"].(string)
					name, _ := n["name"].(string)
					switch {
					case id != "" && name != "":
						place += fmt.Sprintf(" (step %s, %q)", id, name)
					case id != "":
						place += fmt.Sprintf(" (step %s)", id)
					}
				}
			}
		}
	}
	return place + ": " + what
}

// flowValueAt follows a location down the file to the value it names.
func flowValueAt(root any, loc []string) (any, bool) {
	cur := root
	for _, tok := range loc {
		switch t := cur.(type) {
		case map[string]any:
			next, ok := t[tok]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// flowQuote writes a value as it appears in the file: text in quotes, anything
// else as it is.
func flowQuote(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return fmt.Sprint(v)
}

// flowPlace writes a location as a person reads a file: nodes[1].cfg.coll.
func flowPlace(loc []string) string {
	var sb strings.Builder
	for _, tok := range loc {
		if _, err := strconv.Atoi(tok); err == nil {
			sb.WriteString("[" + tok + "]")
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('.')
		}
		sb.WriteString(tok)
	}
	return sb.String()
}

// ─── what the Driftfile has to agree with ───────────────────────────────────

// FlowFacts is what is read out of a flow file for the function that names it.
type FlowFacts struct {
	// Triggers is how many steps start the flow. A valid flow has exactly one.
	Triggers int
	// Trigger is the type of the first trigger step (`t.http`, `t.form`,
	// `t.queue`, `t.cron`) and TriggerCfg its settings.
	Trigger    string
	TriggerCfg map[string]any
	// Secrets are the secrets the flow reads, by name: every `{"r": "$secrets"}`
	// reference and the secret an outside call signs in with. Env are the
	// variables it reads, by name. Both are sorted and hold each name once.
	Secrets []string
	Env     []string
	// Steps is how many steps the flow has, notes not counted.
	Steps int
}

// ReadFlowFacts reads the facts of a flow file's bytes. It reads two kinds of
// reference and one setting; it is no second validator, and a file with problems is
// the platform's and FlowShapeProblems's to say. It reports false for bytes that
// are not a JSON object.
func ReadFlowFacts(raw []byte) (FlowFacts, bool) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return FlowFacts{}, false
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return FlowFacts{}, false
	}
	var f FlowFacts
	secrets, env := map[string]bool{}, map[string]bool{}
	nodes, _ := root["nodes"].([]any)
	for _, item := range nodes {
		n, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := n["type"].(string)
		if typ == "n.note" {
			continue
		}
		f.Steps++
		cfg, _ := n["cfg"].(map[string]any)
		if strings.HasPrefix(typ, "t.") {
			f.Triggers++
			if f.Triggers == 1 {
				f.Trigger, f.TriggerCfg = typ, cfg
			}
		}
		walkFlowRefs(cfg, func(source, path string) {
			switch source {
			case "$secrets":
				if path != "" {
					secrets[path] = true
				}
			case "$env":
				if name, _, _ := strings.Cut(path, "."); name != "" {
					env[name] = true
				}
			}
		})
		// An outside call that signs in names the secret it signs in with, which is
		// as much a read of that secret as a reference is.
		if typ == "x.http" {
			auth, _ := cfg["auth"].(map[string]any)
			if kind, _ := auth["kind"].(string); kind != "" && kind != "none" {
				if secret, _ := auth["secret"].(string); secret != "" {
					secrets[secret] = true
				}
			}
		}
	}
	f.Secrets, f.Env = sortedFlowNames(secrets), sortedFlowNames(env)
	return f, true
}

// walkFlowRefs calls fn for every reference under v: an object with a text `r`, the
// source of the data, and a `p`, the path into it. It does not enter the keys that
// hold an example or the editor's own data (`sample` and `sch`), which may hold any
// JSON and are not templates.
func walkFlowRefs(v any, fn func(source, path string)) {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			walkFlowRefs(item, fn)
		}
	case map[string]any:
		if r, ok := t["r"].(string); ok {
			p, _ := t["p"].(string)
			fn(r, p)
			return
		}
		for k, item := range t {
			if k == "sample" || k == "sch" {
				continue
			}
			walkFlowRefs(item, fn)
		}
	}
}

func sortedFlowNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ─── the label rules ────────────────────────────────────────────────────────

// flowRouteBase is what the route of a web flow must begin with, ahead of the
// address its trigger step ends with: a name of lowercase letters, digits and / _ -.
var flowRouteBase = regexp.MustCompile(`^[a-z0-9][a-z0-9/_-]*$`)

// normalCron collapses a cron line's spaces, so two spellings of one schedule are
// equal.
func normalCron(expr string) string { return strings.Join(strings.Fields(expr), " ") }

// triggerWords says how a trigger step starts a flow, as a person says it.
func triggerWords(typ string) string {
	switch typ {
	case "t.http":
		return "a web request"
	case "t.form":
		return "a form"
	case "t.queue":
		return "a queue message"
	case "t.cron":
		return "a schedule"
	}
	return typ
}

// flowLabelProblems holds a flow's label to the step that starts it. The trigger step
// is the flow's own word on how it is started, so the label that reserves the slot
// must say the same, and every sentence here names both sides: what the label says
// and what the flow says. The sentences say "the label" and "the declaration" and
// never "function" or "flow" for the block, because the same words serve a flow
// block and the function block that first declared a flow.
//
// label is the slot as the Driftfile writes it ("POST /orders"), method its
// lower-case method ("post", or "queue"), route its route or queue, and cron the
// schedule the entry declares ("" for none). The problems come with where the
// Driftfile is to blame: the label, or the cron.
func flowLabelProblems(file, label, method, route, cron string, f FlowFacts) []flowLabelProblem {
	var out []flowLabelProblem
	onLabel := func(format string, args ...any) {
		out = append(out, flowLabelProblem{onCron: false, text: fmt.Sprintf(format, args...)})
	}
	onCron := func(format string, args ...any) {
		out = append(out, flowLabelProblem{onCron: true, text: fmt.Sprintf(format, args...)})
	}
	str := func(key string) string { s, _ := f.TriggerCfg[key].(string); return s }

	if f.Triggers != 1 {
		return nil // the format's own rule, the platform's to say
	}
	if cron != "" && f.Trigger != "t.cron" {
		onCron("the declaration sets the schedule %q, but the flow file %s is started by %s, and a schedule calls a function "+
			"with nothing for it to read. Take the cron off it, and put the schedule in a separate schedule flow",
			cron, file, triggerWords(f.Trigger))
	}

	switch f.Trigger {
	case "t.http":
		verb := strings.ToUpper(str("method"))
		suffix := str("suffix")
		if route == "" {
			break // a function with no route is the format's refusal to make
		}
		if method != strings.ToLower(verb) {
			onLabel("the flow file %s is started by a web request that answers %s, and the label says %s. "+
				"Label it %q, or change the flow's web request step",
				file, verb, strings.ToUpper(method), verb+" /"+route)
			break
		}
		base, ok := strings.CutSuffix(route, suffix)
		switch {
		case !ok:
			onLabel("the flow file %s ends its web address with %q, and the label's route %q does not end with it. "+
				"The route is a name followed by that address, such as %q",
				file, suffix, route, "orders"+suffix)
		case base == "":
			onLabel("the flow file %s ends its web address with %q, and the label's route %q is that and nothing more. "+
				"The route is a name followed by that address, such as %q",
				file, suffix, route, "orders"+suffix)
		case !flowRouteBase.MatchString(base) && suffix == "":
			onLabel("the flow file %s adds no address to the route's name, so the label's route %q must be a name of "+
				"lowercase letters, digits and / _ -. A part such as :id belongs to the flow's web request step",
				file, route)
		case !flowRouteBase.MatchString(base):
			onLabel("the flow file %s ends its web address with %q, so the label's route %q has %q ahead of it, "+
				"which is not a name of lowercase letters, digits and / _ -. A part such as :id belongs to the flow's web request step",
				file, suffix, route, base)
		}
	case "t.form":
		if method != "post" {
			onLabel("the flow file %s is started by a form, which is answered at POST, and the label says %s. Label it %q",
				file, strings.ToUpper(method), "POST /"+route)
		}
	case "t.queue":
		queue := str("queue")
		switch {
		case method != "queue":
			onLabel("the flow file %s is started by the queue %q, and the label is %s. Label it %q",
				file, queue, label, "QUEUE "+queue)
		case route != queue:
			onLabel("the flow file %s is started by the queue %q, and the label is for the queue %q. They must be the same",
				file, queue, route)
		}
	case "t.cron":
		schedule := normalCron(str("cron"))
		if method != "post" {
			onLabel("the flow file %s runs on a schedule, which is answered at POST, and the label says %s. Label it %q",
				file, strings.ToUpper(method), "POST /"+route)
		}
		switch {
		case cron == "":
			onCron("the flow file %s runs on the schedule %q, and the declaration sets none, so the slice would count no scheduled job for it. "+
				"Set it: cron = %q", file, schedule, schedule)
		case normalCron(cron) != schedule:
			onCron("the cron is %q, and the flow's schedule step says %q. They must be the same", normalCron(cron), schedule)
		}
	}
	return out
}

// flowLabelProblem is one disagreement between a function and its flow, and
// whether it is the function's cron that is to blame or its label.
type flowLabelProblem struct {
	onCron bool
	text   string
}

// FlowLabelProblems is flowLabelProblems for a caller outside the compile: the
// sentences for every way the function (its label, its method and route or queue,
// and the schedule it declares) disagrees with the flow whose bytes are given. It
// is how `drift flow new` makes sure the block it prints is one the compile accepts.
func FlowLabelProblems(file, label, method, route, cron string, raw []byte) []string {
	facts, ok := ReadFlowFacts(raw)
	if !ok {
		return nil
	}
	var out []string
	for _, p := range flowLabelProblems(file, label, method, route, cron, facts) {
		out = append(out, p.text)
	}
	return out
}

// quotedNames writes names the way a message lists them: "A", "B".
func quotedNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	return strings.Join(q, ", ")
}

// flowUndeclared returns the names a flow reads that the function does not declare.
func flowUndeclared(read, declared []string) []string {
	have := map[string]bool{}
	for _, d := range declared {
		have[d] = true
	}
	var missing []string
	for _, r := range read {
		if !have[r] {
			missing = append(missing, r)
		}
	}
	return missing
}
