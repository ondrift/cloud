package flow

import (
	"strings"
	"testing"
)

// A function is written as the Driftfile labels it, as a plan prints it, or as a
// bare name; all of them are the same function.
func TestParseTarget_ReadsTheWaysAFunctionIsWritten(t *testing.T) {
	for _, tc := range []struct {
		arg, flag string
		method    string
		name      string
	}{
		{"orders", "", "", "orders"},
		{"/orders", "", "", "orders"},
		{"POST /orders", "", "post", "orders"},
		{"post /orders", "", "post", "orders"},
		{"POST orders", "", "post", "orders"},
		{"post:orders", "", "post", "orders"},
		{"QUEUE jobs", "", "queue", "jobs"},
		{"queue:jobs", "", "queue", "jobs"},
		{"orders", "GET", "get", "orders"},
		{"POST /orders", "post", "post", "orders"},
		{"groups/:id", "", "", "groups/:id"},
		{"GET /groups/:id", "", "get", "groups/:id"},
		{"  orders  ", "", "", "orders"},
	} {
		got, err := parseTarget(tc.arg, tc.flag)
		if err != nil {
			t.Errorf("parseTarget(%q, %q): %v", tc.arg, tc.flag, err)
			continue
		}
		if got.method != tc.method || got.name != tc.name {
			t.Errorf("parseTarget(%q, %q) = %q / %q, want %q / %q", tc.arg, tc.flag, got.method, got.name, tc.method, tc.name)
		}
	}
}

func TestParseTarget_RefusesWhatIsNoFunction(t *testing.T) {
	for _, tc := range []struct{ arg, flag, want string }{
		{"", "", "name the function"},
		{"POST /", "", "name the function"},
		{"BREW /orders", "", `"BREW" is not a method`},
		{"POST /orders", "get", "--method says GET"},
	} {
		if _, err := parseTarget(tc.arg, tc.flag); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseTarget(%q, %q) = %v, want it to say %q", tc.arg, tc.flag, err, tc.want)
		}
	}
}

func TestTarget_IsWrittenAsALabelAndAsAKey(t *testing.T) {
	for _, tc := range []struct {
		t          target
		label, key string
	}{
		{target{"post", "orders"}, "POST /orders", "post:orders"},
		{target{"queue", "jobs"}, "QUEUE jobs", "queue:jobs"},
		{target{"get", "groups/:id"}, "GET /groups/:id", "get:groups/:id"},
	} {
		if tc.t.label() != tc.label || tc.t.key() != tc.key {
			t.Errorf("%+v is %q / %q, want %q / %q", tc.t, tc.t.label(), tc.t.key(), tc.label, tc.key)
		}
	}
}

func TestPick_ChoosesTheOneFunctionANameFits(t *testing.T) {
	flows := []target{{"post", "orders"}, {"get", "orders"}, {"queue", "jobs"}}

	got, err := pick(target{name: "jobs"}, flows, "here")
	if err != nil || got != (target{"queue", "jobs"}) {
		t.Errorf("a name that fits one: %v, %v", got, err)
	}
	got, err = pick(target{method: "get", name: "orders"}, flows, "here")
	if err != nil || got != (target{"get", "orders"}) {
		t.Errorf("a name settled by its method: %v, %v", got, err)
	}
	if _, err := pick(target{name: "orders"}, flows, "here"); err == nil || !strings.Contains(err.Error(), "get:orders, post:orders") {
		t.Errorf("a name that fits two was picked: %v", err)
	}
	if _, err := pick(target{name: "nothing"}, flows, "here"); err == nil ||
		!strings.Contains(err.Error(), `no flow named "nothing" here. The flows are: get:orders, post:orders, queue:jobs`) {
		t.Errorf("a name that fits none: %v", err)
	}
	if _, err := pick(target{name: "orders"}, nil, "here"); err == nil || !strings.Contains(err.Error(), "there is no flow here") {
		t.Errorf("a choice among nothing: %v", err)
	}
}
