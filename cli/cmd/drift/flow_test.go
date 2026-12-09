package main

import (
	"sort"
	"strings"
	"testing"
)

// `drift flow` is a group of the services, beside Atomic, which it is a way of
// writing functions for, and it holds the four things a person does with a flow.
func TestRoot_FlowIsAServiceWithItsFourCommands(t *testing.T) {
	root := newRootCmd("test")
	flow, _, err := root.Find([]string{"flow"})
	if err != nil || flow.Name() != "flow" {
		t.Fatalf("drift flow is not registered on the root command: %v", err)
	}
	atomic, _, _ := root.Find([]string{"atomic"})
	if atomic == nil || flow.GroupID != atomic.GroupID {
		t.Errorf("drift flow is in group %q and drift atomic in %q", flow.GroupID, atomic.GroupID)
	}

	var names []string
	for _, c := range flow.Commands() {
		names = append(names, c.Name())
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "check new show test" {
		t.Errorf("drift flow holds %q, want check, new, show and test", got)
	}
}
