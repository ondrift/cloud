package project

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// priceLine is the line of a printed plan that speaks of money, "" for none.
func priceLine(t *testing.T, answer string) string {
	t.Helper()
	var a platformPlan
	if err := json.Unmarshal([]byte(answer), &a); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printPlan(&out, &planInputs{}, &a)
	var said []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "Price") || strings.Contains(line, "€") || strings.Contains(line, "alpha") {
			said = append(said, strings.TrimSpace(line))
		}
	}
	return strings.Join(said, "|")
}

func TestPrintPlan_OneLineSaysWhatTheSliceWouldCost(t *testing.T) {
	for _, tc := range []struct{ name, answer, want string }{
		{"priced", `{"verdict":"differs","estimate":{"monthly_cents":1968,"fits_free":false}}`,
			"Price     nothing now. After the alpha, at today's prices: about €19.68 a month. An estimate, not a promise."},
		{"free", `{"verdict":"differs","estimate":{"monthly_cents":0,"fits_free":true}}`,
			"Price     nothing now. After the alpha, at today's prices: it fits a free slice. An estimate, not a promise."},
		{"no estimate", `{"verdict":"differs"}`, ""},
		{"an account that pays", `{"verdict":"differs","price":"€5.00 a month"}`, "Price     €5.00 a month"},
	} {
		if got := priceLine(t, tc.answer); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// An estimate that moved between two reads of a plan is no other plan: nobody
// agreed to it.
func TestSamePlan_AnEstimateIsNoPartOfIt(t *testing.T) {
	a := platformPlan{Verdict: "differs", Fingerprint: "one", Estimate: &planEstimate{MonthlyCents: 100}}
	b := platformPlan{Verdict: "differs", Fingerprint: "two", Estimate: &planEstimate{MonthlyCents: 200}}
	if !samePlan(a, b) {
		t.Error("two plans that differ only in their estimate are said to differ")
	}
	b.NewCents = 200
	if samePlan(a, b) {
		t.Error("two plans of another price are said to be the same")
	}
}
