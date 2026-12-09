package flow

// resolve.go — which function a person means.
//
// A function is its method and its route, or its queue, and people write it the
// way the Driftfile does ("POST /orders", "QUEUE jobs"), the way a plan prints it
// ("post:orders"), or as a bare name ("orders") with a method beside it when the
// name is not enough.

import (
	"fmt"
	"sort"
	"strings"
)

// target is a function by its method and name: the route without a leading slash,
// or the queue's name. The method is lower case, and empty for a bare name.
type target struct {
	method, name string
}

// label writes a target the way the Driftfile labels it.
func (t target) label() string {
	if t.method == "queue" {
		return "QUEUE " + t.name
	}
	return strings.ToUpper(t.method) + " /" + t.name
}

// key is the booking key a plan prints: post:orders, queue:jobs.
func (t target) key() string { return t.method + ":" + t.name }

// parseTarget reads what a person typed for a function, and the method flag beside
// it. A method written in the argument and one in the flag must agree.
func parseTarget(arg, methodFlag string) (target, error) {
	arg = strings.TrimSpace(arg)
	flagged := strings.ToLower(strings.TrimSpace(methodFlag))
	var t target

	switch {
	case strings.Contains(arg, " "):
		verb, rest, _ := strings.Cut(arg, " ")
		t.method, t.name = strings.ToLower(verb), strings.TrimPrefix(strings.TrimSpace(rest), "/")
	case strings.Contains(arg, ":") && isMethodWord(arg[:strings.Index(arg, ":")]):
		verb, rest, _ := strings.Cut(arg, ":")
		t.method, t.name = strings.ToLower(verb), rest
	default:
		t.name = strings.TrimPrefix(arg, "/")
	}
	if t.name == "" {
		return target{}, fmt.Errorf("name the function: its route or queue, such as orders, or its label, such as \"POST /orders\"")
	}
	if t.method != "" && !isMethodWord(t.method) {
		return target{}, fmt.Errorf("%q is not a method: a function is labelled GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS or QUEUE", strings.ToUpper(t.method))
	}
	if flagged != "" {
		if t.method != "" && t.method != flagged {
			return target{}, fmt.Errorf("%q names the method %s, and --method says %s", arg, strings.ToUpper(t.method), strings.ToUpper(flagged))
		}
		t.method = flagged
	}
	return t, nil
}

func isMethodWord(s string) bool {
	switch strings.ToLower(s) {
	case "get", "post", "put", "patch", "delete", "head", "options", "queue":
		return true
	}
	return false
}

// pick chooses the one candidate a target names, or says why none is the one: none
// matches, or the name alone fits several.
func pick(t target, candidates []target, what string) (target, error) {
	var matches []target
	for _, c := range candidates {
		if c.name == t.name && (t.method == "" || c.method == t.method) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		if len(candidates) == 0 {
			return target{}, fmt.Errorf("there is no flow %s", what)
		}
		names := make([]string, len(candidates))
		for i, c := range candidates {
			names[i] = c.key()
		}
		sort.Strings(names)
		return target{}, fmt.Errorf("there is no flow named %q %s. The flows are: %s", t.name, what, strings.Join(names, ", "))
	}
	keys := make([]string, len(matches))
	for i, m := range matches {
		keys[i] = m.key()
	}
	sort.Strings(keys)
	return target{}, ambiguousError{fmt.Sprintf("%q names more than one flow (%s): say which with --method", t.name, strings.Join(keys, ", "))}
}

// ambiguousError is a name that fits more than one function, which no choice among
// the others settles: the person says which.
type ambiguousError struct{ msg string }

func (e ambiguousError) Error() string { return e.msg }
