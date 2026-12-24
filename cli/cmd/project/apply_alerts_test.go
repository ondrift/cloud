package project

import (
	"strings"
	"testing"
)

// The webhook is a credential: a literal in the file is refused, as every other
// write-only value is.
func TestAnAlertWebhookMustBeAReference(t *testing.T) {
	withRealSchema(t)
	one := func(name string, lines ...string) string {
		return "      alert \"" + name + "\" {\n        " + strings.Join(lines, "\n        ") + "\n      }"
	}
	for _, tc := range []struct{ blocks, want string }{
		{one("a", `webhook = "https://hooks.example.com/x"`), "write-only"},
		{one("a", `threshold = 1`), "Missing webhook"},
		{one("A", `webhook = env("H")`), "Not an alert name"},
		{one("a", `webhook = env("H")`, `on = "latency"`), "Not a condition"},
		{one("a", `webhook = env("H")`, `threshold = 0`), "Out of range"},
		{one("a", `webhook = env("H")`, `window = "30s"`), "at least 1m"},
		{one("a", `webhook = env("H")`) + "\n" + one("a", `webhook = env("H")`), "Duplicate alert"},
	} {
		_, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\natomic {\n  backend \"default\" {\n    function \"GET /ping\" {\n      handler = \"Get\"\n      memory = \"16MiB\"\n"+
			tc.blocks+"\n    }\n  }\n}\n", "atomic/"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v; want it to say %q", tc.blocks, err, tc.want)
		}
	}
}
