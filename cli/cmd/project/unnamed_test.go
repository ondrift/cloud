package project

import (
	"bytes"
	"strings"
	"testing"
)

// What the slice holds and the file does not name is one list, the plan's, and
// `drift apply` closes by printing it. These tests pin how each class is joined
// to what the file declares, and the text of the report.

// The report names each class, the resource, and the command that removes it,
// the three things that turn "something is live" into an action.
func TestReportUnnamedResources_NamesEachClassAndHowToRemoveIt(t *testing.T) {
	var out bytes.Buffer
	reportUnnamedResources(unnamedResources{
		Databases: []string{"ledger"},
		Domains:   []string{"admin.example.com"},
	}, &out)

	got := out.String()
	for _, want := range []string{
		"ledger", "drift backbone sql drop ledger",
		"admin.example.com", "drift slice domain remove admin.example.com",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report must carry %q, got %q", want, got)
		}
	}
	if !strings.Contains(got, "Nothing was removed") {
		t.Errorf("the report must say that nothing was deleted, and why, got %q", got)
	}
}

// The control: nothing unnamed prints nothing at all, so an ordinary apply
// gains no noise.
func TestReportUnnamedResources_NothingUnnamedPrintsNothing(t *testing.T) {
	var out bytes.Buffer
	reportUnnamedResources(unnamedResources{}, &out)

	if out.Len() != 0 {
		t.Errorf("nothing is unnamed, so nothing must be printed, got %q", out.String())
	}
}

// The plan's section names a database and a domain with what removes each. A site is
// one of the plan's own lines, so it is not said twice, and alone prints nothing.
func TestPrintHeld_LeavesOutWhatThePlanSaysInItsLines(t *testing.T) {
	var out bytes.Buffer
	unnamedResources{
		Databases: []string{"ledger"}, Domains: []string{"admin.example.com"}, CanvasSites: []string{"blog"},
	}.printHeld(&out)
	for _, want := range []string{
		"sql database ledger       remove it with: drift backbone sql drop ledger",
		"domain admin.example.com  remove it with: drift slice domain remove admin.example.com",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the section lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "blog") {
		t.Errorf("the section names a site:\n%s", out.String())
	}

	out.Reset()
	unnamedResources{CanvasSites: []string{"blog"}}.printHeld(&out)
	if out.Len() != 0 {
		t.Errorf("a site alone printed:\n%s", out.String())
	}
}

// The canvas class names no removal command, because no drift verb removes a
// site: the slice takes a keep list and nothing sends it. Printing an invented
// command would be worse than printing none.
func TestReportUnnamedResources_SaysNoCommandRemovesACanvasSite(t *testing.T) {
	var out bytes.Buffer
	reportUnnamedResources(unnamedResources{CanvasSites: []string{"blog"}}, &out)

	got := out.String()
	if !strings.Contains(got, "canvas site blog") {
		t.Errorf("the unnamed site must be reported, got %q", got)
	}
	if !strings.Contains(got, "no drift command removes a site") {
		t.Errorf("the report must say no verb removes one rather than invent one, got %q", got)
	}
	if strings.Contains(got, "remove it with") {
		t.Errorf("no removal command exists for a site, so none must be offered, got %q", got)
	}
}
