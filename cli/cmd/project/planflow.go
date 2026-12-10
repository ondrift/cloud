package project

// planflow.go — flows in the plan.
//
// A flow is a function, so it is a line of the plan like any other: the booking, and
// whether what is deployed is what the file would deploy, by the same digest the
// deploy skips an unchanged one with. What the plan adds for a flow is two things.
//
//   - It names the function as a flow, with the steps of the file.
//   - For a flow that would be deployed, it asks the platform whether it could be:
//     the checks that need the platform's own knowledge, a step that reads a step
//     that does not come before it, a limit, a name the slice does not hold. The
//     platform answers with the same words it uses at deploy. An error is a line
//     the plan marks and an apply refuses, and a warning is said and stops nothing.
//
// The platform's check is a request that deploys nothing, so the plan stays a read.
// A flow that is as deployed is not asked about, a slice that does not exist yet has
// nothing to check against, and a platform that cannot answer is said so and left
// to the deploy, which makes the same check and refuses with the same words.

import (
	"fmt"
	"sort"
	"strings"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"
)

// planFlow is one flow function the file declares, as the plan reads it.
type planFlow struct {
	spec atomic_cmd.FunctionSpec
	raw  []byte
	// digest is what a deploy would record for it, and steps how many steps the
	// file has. err is why the file could not be read.
	digest string
	steps  int
	err    error
	// problems is what the platform said of it, and checkErr why it could not.
	problems []common.FlowProblem
	checkErr error
}

// readFlows reads every flow the file declares, so the plan can say what each would
// deploy as. It touches no network.
func (p *planState) readFlows(specs []atomic_cmd.FunctionSpec) {
	flows := flowSpecs(specs)
	if len(flows) == 0 {
		return
	}
	// The schedule a flow is declared with is part of its digest, so it is
	// published before any digest is taken, as the deploy publishes it.
	atomic_cmd.SetDeclaredSchedules(declaredSchedules(p.c.Manifest))
	p.flows = map[string]*planFlow{}
	if p.local == nil {
		p.local = map[string]string{}
	}
	for _, f := range flows {
		fl := &planFlow{spec: f}
		p.flows[f.Name] = fl
		raw, err := readFlowFile(f.Dir, f.Flow)
		if err != nil {
			fl.err = err
			continue
		}
		fl.raw = raw
		fl.digest = atomic_cmd.FlowDeployDigest(raw, f)
		p.local[f.Name] = fl.digest
		if facts, ok := ReadFlowFacts(raw); ok {
			fl.steps = facts.Steps
		}
	}
}

// checkFlows asks the platform about each flow that would be deployed. It asks about
// none when the slice does not exist yet, since there is nothing to check a flow
// against, and about none that is as deployed.
func (p *planState) checkFlows() {
	if len(p.flows) == 0 || p.live == nil {
		return
	}
	keys := make([]string, 0, len(p.flows))
	for key := range p.flows {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	crons := declaredSchedules(p.c.Manifest)
	known := p.knownNames()
	for _, key := range keys {
		fl := p.flows[key]
		if fl.err != nil {
			continue
		}
		if digest, there := p.deployed[deployedKeyOf(key)]; p.deployedErr == nil && there && digest == fl.digest {
			continue
		}
		method, name := fl.spec.Wire()
		check, err := common.CheckFlowOnPlatform(fl.raw, &common.FlowDeclaration{
			Name: name, Method: method, Declared: true,
			Secrets: fl.spec.Secrets, Env: fl.spec.Env,
			Cron: crons[key], PollMS: fl.spec.PollMS, MaxRetry: fl.spec.MaxRetry,
			Known: known,
		})
		if err != nil {
			fl.checkErr = err
			continue
		}
		fl.problems = check.Problems
	}
}

// knownNames is what the slice will hold once the file is applied, which is what
// the platform checks a flow's names against: the file declares the slice's shape,
// and an apply makes the slice that shape. A list the file leaves empty is a list
// of nothing, and so a name in it is one the slice will not hold.
func (p *planState) knownNames() *common.FlowKnown {
	m := p.c.Manifest
	queues := stringSet(DeclaredQueues(m))
	for _, s := range FunctionSpecs(m) {
		if q := s.QueueSource(); q != "" {
			queues[q] = true
		}
	}
	return &common.FlowKnown{
		Queues:      sortedNames(queues),
		Collections: sortedNames(stringSet(entryNames(m, "slot", "backbone", "nosql"))),
		Buckets:     sortedNames(stringSet(entryNames(m, "name", "backbone", "blobs"))),
		Databases:   sortedNames(stringSet(entryNames(m, "name", "backbone", "sql"))),
	}
}

func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// stepsWord says how many steps a flow has: "1 step", "5 steps".
func stepsWord(n int) string {
	return fmt.Sprintf("%d %s", n, plural(n, "step", "steps"))
}

// flowStepsNote is the steps of a flow in brackets, for the end of a line, and
// nothing for a slot that is not one.
func (p *planState) flowStepsNote(key string) string {
	if fl, ok := p.flows[key]; ok && fl.err == nil {
		return " (" + stepsWord(fl.steps) + ")"
	}
	return ""
}

// flowStatus says whether a flow's file and declaration are what is deployed, by
// the digest the deploy compares with. It is codeStatus for a flow.
func (p *planState) flowStatus(d *planDiff, addr string, fl *planFlow, deployed bool, digest string) (string, bool) {
	switch {
	case p.deployedErr != nil:
		d.noteUnread(addr, "code", p.deployedErr)
		return fmt.Sprintf("flow not compared (%v)", p.deployedErr), false
	case fl.err != nil:
		d.noteUnread(addr, "code", fl.err)
		return fmt.Sprintf("flow not compared (%v)", fl.err), false
	case !deployed:
		return "not deployed yet: deploys (" + stepsWord(fl.steps) + ")", true
	case digest == fl.digest:
		return fmt.Sprintf("unchanged (digest %s, %s)", shortDigest(digest), stepsWord(fl.steps)), false
	}
	return fmt.Sprintf("flow or declaration changed (digest %s → %s, %s)",
		shortDigest(digest), shortDigest(fl.digest), stepsWord(fl.steps)), true
}

// addFlowCheck says what the platform made of a flow: a refused flow is a marked
// line, and what it found, and a check that did not run, are notes under the plan.
func (p *planState) addFlowCheck(d *planDiff, key, addr string) {
	fl, ok := p.flows[key]
	if !ok {
		return
	}
	if fl.checkErr != nil {
		d.notes = append(d.notes, fmt.Sprintf("the platform's own check of %s did not run (%s), so only this machine's checks were made",
			addr, firstLine(fl.checkErr.Error())))
		return
	}
	errs := 0
	for _, problem := range fl.problems {
		if problem.IsError() {
			errs++
		}
	}
	if errs > 0 {
		d.add("!", addr, "the platform refuses this flow, and apply would stop: %d %s, below",
			errs, plural(errs, "problem", "problems"))
	}
	for _, problem := range fl.problems {
		d.notes = append(d.notes, addr+": "+common.DescribeFlowProblem(problem))
	}
}

// flowRefusal is the refusal an apply makes, before it creates, resizes or sends
// anything, when the platform said a flow cannot be deployed. It is nil when the
// platform refused none.
func (p *planState) flowRefusal() error {
	keys := make([]string, 0, len(p.flows))
	for key := range p.flows {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var sections []string
	for _, key := range keys {
		var errs []common.FlowProblem
		for _, problem := range p.flows[key].problems {
			if problem.IsError() {
				errs = append(errs, problem)
			}
		}
		if len(errs) > 0 {
			sections = append(sections, p.c.Addresses[key]+":\n"+common.FormatFlowProblems(errs))
		}
	}
	if len(sections) == 0 {
		return nil
	}
	return common.Failf(common.CodeFlowInvalid,
		"nothing was applied: the platform refuses %s.\n%s\n\nChange the flow, then run `drift plan` again.",
		plural(len(sections), "a flow", "flows"), strings.Join(sections, "\n"))
}

// firstLine is the first line of a message, for a note that has one line to give.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}
