package project

// planread.go — what this machine makes of the platform's plan before it prints,
// saves or applies it: one name for each slot, a mark of its own for what apply
// keeps, and which limits the file leaves to their defaults.

import "strings"

// markKept marks a line for something the slice holds, the file does not name
// and apply leaves where it is.
const markKept = "="

// readAnswer rewrites the plan the platform answered into the one that is shown,
// saved and answered to.
func readAnswer(a *platformPlan) {
	markRetained(a)
	nameFlows(a)
}

// markRetained gives a site the file does not name the kept mark. The platform
// writes such a line as a "-", but apply removes a line's resource only when the
// plan lists it under what it removes.
func markRetained(a *platformPlan) {
	removed := map[string]bool{}
	for _, r := range a.Removes {
		removed[guardAddress(r)] = true
	}
	for i, l := range a.Lines {
		if l.Mark == "-" && strings.HasPrefix(l.Address, "site ") && !removed[l.Address] {
			a.Lines[i].Mark = markKept
		}
	}
}

// nameFlows calls a flow's slot by the flow's name wherever the plan names it.
// The plan's lines say "flow <route>"; its removals and questions can say
// "function <route>" for the same slot.
func nameFlows(a *platformPlan) {
	flows := map[string]string{}
	for _, l := range a.Lines {
		if route, ok := strings.CutPrefix(l.Address, "flow "); ok {
			flows["function "+route] = l.Address
		}
	}
	if len(flows) == 0 {
		return
	}
	rename := func(s string) string {
		address := guardAddress(s)
		if flow, ok := flows[address]; ok {
			return flow + strings.TrimPrefix(s, address)
		}
		return s
	}
	for i := range a.Removes {
		a.Removes[i] = rename(a.Removes[i])
	}
	for i := range a.DataLoss {
		a.DataLoss[i] = rename(a.DataLoss[i])
	}
	for i := range a.Questions {
		a.Questions[i].Address = rename(a.Questions[i].Address)
	}
}

// answered reports whether set agrees to address. A flow's slot is also agreed
// to as "function <route>", which a script or a saved plan can hold.
func answered(set map[string]bool, address string) bool {
	if set[address] {
		return true
	}
	route, isFlow := strings.CutPrefix(address, "flow ")
	return isFlow && set["function "+route]
}

// isDefaultLimit reports whether a plan's line is a limit the file does not
// write, so that its figure is a default.
func (in *planInputs) isDefaultLimit(address string) bool {
	return strings.HasPrefix(address, "limits.") && !in.c.WrittenLimits[address]
}
