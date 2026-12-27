package project

import (
	"os"
	"strings"
	"testing"
)

// A password written out in the file is refused, and the refusal never repeats
// it: the reader's terminal and CI log are not where it belongs either.
func TestEdgeSiteAuth_RefusesALiteralWithoutPrintingIt(t *testing.T) {
	m := &Manifest{slice: Node{"edge": map[string]any{"site_auth": map[string]any{
		"paths": []any{"*"},
		"users": []any{map[string]any{"user": "alice", "password": "hunter2"}},
	}}}}
	err := preflightEdgeSiteAuth(m)
	if err == nil {
		t.Fatal("a literal password was accepted")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the refusal printed the password: %v", err)
	}
	if !strings.Contains(err.Error(), `"alice"`) {
		t.Errorf("the refusal does not name the user: %v", err)
	}
}

// The same refusal where the file is read: a Driftfile that writes the password
// instead of env("NAME") does not compile, and the message neither carries the
// password nor loses the user it belongs to.
func TestCompile_RefusesALiteralSitePasswordWithoutPrintingIt(t *testing.T) {
	withRealSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\n"+
		"edge {\n  site_auth {\n    paths = [\"*\"]\n    user \"alice\" { password = \"hunter2\" }\n  }\n}\n"))
	if err == nil {
		t.Fatal("a literal password compiled")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the refusal printed the password: %v", err)
	}
	if !strings.Contains(err.Error(), `"alice"`) {
		t.Errorf("the refusal does not name the user: %v", err)
	}
}

// A variable that is not set keeps the password of a user the gate holds, so an
// apply is not stopped here for it: the platform's plan says which users need
// one. The apply goes ahead on a plan that keeps the user.
func TestApply_AGatePasswordThatIsNotSetKeepsTheUser(t *testing.T) {
	f := &scripted{run: ranOnce, answer: `{"slice":"fxevm-testnode","verdict":"differs","fingerprint":"fp-1","restart":"no",
	 "lines":[{"mark":" ","address":"site_auth drift","detail":"present; kept as it is, since $EXPLORER_PASS was not sent"},
	          {"mark":"~","address":"function POST /rpc","detail":"code changed"}]}`}
	scriptedIn(t, f, nil)
	// Restored by the Setenv of scriptedIn's fixture when the test ends.
	if err := os.Unsetenv("EXPLORER_PASS"); err != nil {
		t.Fatal(err)
	}
	if out, err := runApplyTest(t, noAnswers(), ""); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(f.applies) != 1 {
		t.Fatalf("applied %d times", len(f.applies))
	}
	if _, sent := f.applies[0].Env["EXPLORER_PASS"]; sent {
		t.Error("a variable that is not set was sent")
	}
}

// An empty password is no password, so it is not sent either.
func TestPlan_AnEmptyGatePasswordIsNotSent(t *testing.T) {
	f := &scripted{}
	scriptedIn(t, f, nil)
	t.Setenv("EXPLORER_PASS", "")
	if _, err := planOutput(t, "--no-env-file"); err != nil {
		t.Fatal(err)
	}
	if _, sent := f.plans[0].Env["EXPLORER_PASS"]; sent {
		t.Error("an empty gate password was sent")
	}
	if f.plans[0].Env["RESET_KEY"] == "" {
		t.Error("the other variables were not sent")
	}
}

// A user the gate does not hold needs a password: the plan refuses the line, and
// nothing is applied.
func TestApply_AGateUserWithNoPasswordIsRefusedByThePlan(t *testing.T) {
	f := &scripted{run: ranOnce, answer: `{"slice":"fxevm-testnode","verdict":"differs","fingerprint":"fp-1","restart":"no",
	 "lines":[{"mark":"!","address":"site_auth drift","detail":"$EXPLORER_PASS is not set here: apply would refuse"}]}`}
	scriptedIn(t, f, nil)
	if err := os.Unsetenv("EXPLORER_PASS"); err != nil {
		t.Fatal(err)
	}
	_, err := runApplyTest(t, noAnswers(), "")
	if err == nil || !strings.Contains(err.Error(), "site_auth drift: $EXPLORER_PASS is not set") {
		t.Fatalf("err = %v", err)
	}
	if len(f.applies) != 0 {
		t.Error("something was sent")
	}
}

// Two entries for one user cannot both be the truth, and the platform refuses
// the write after everything else is live. Refused first, here.
func TestEdgeSiteAuth_RefusesADuplicateUser(t *testing.T) {
	t.Setenv("P1", "x")
	t.Setenv("P2", "y")
	m := &Manifest{slice: Node{"edge": map[string]any{"site_auth": map[string]any{
		"paths": []any{"*"},
		"users": []any{
			map[string]any{"user": "alice", "password": "$P1"},
			map[string]any{"user": "alice", "password": "$P2"},
		},
	}}}}
	err := preflightEdgeSiteAuth(m)
	if err == nil || err.Error() != `edge.site_auth: user "alice" is declared more than once` {
		t.Errorf("err = %v, want a refusal naming the repeated user", err)
	}
}

// A gate that does not say which paths it covers is refused where the file is
// read, with its position. Neither reading of the omission is safe: "every path"
// locks a site because a line was left out, and "none" protects nothing.
func TestCompile_SiteAuthMustNameItsPaths(t *testing.T) {
	withRealSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\n"+
		"edge {\n  site_auth {\n    user \"alice\" { password = env(\"P\") }\n  }\n}\n"))
	if err == nil {
		t.Fatal("a site_auth with no paths compiled")
	}
	for _, want := range []string{"Missing paths", `paths = ["*"]`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
}

// Every shape that could never match, or that means something other than it
// reads as, is refused at its line.
func TestCompile_SiteAuthRefusesAPathThatCouldNeverMatch(t *testing.T) {
	withRealSchema(t)
	for name, paths := range map[string]string{
		"relative":           `["admin"]`,
		"the root":           `["/"]`,
		"star and a path":    `["*", "/admin"]`,
		"a dot segment":      `["/a/../b"]`,
		"a query":            `["/a?x=1"]`,
		"the same one twice": `["/admin", "/admin/"]`,
		"none":               `[]`,
	} {
		_, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\n"+
			"edge {\n  site_auth {\n    paths = "+paths+"\n    user \"alice\" { password = env(\"P\") }\n  }\n}\n"))
		if err == nil {
			t.Errorf("%s: paths = %s compiled", name, paths)
		}
	}
}

// One trailing slash is dropped, so the document carries what the platform
// stores and a plan compares like with like.
func TestCompile_SiteAuthPathsAreWrittenNormalised(t *testing.T) {
	withRealSchema(t)
	c, err := CompileDriftfile(writeDriftfile(t, "slice \"demo\" {}\n"+
		"edge {\n  site_auth {\n    paths = [\"/admin/\", \"/secret/page\"]\n    user \"alice\" { password = env(\"P\") }\n  }\n}\n"))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	got := c.Manifest.Slice().Sub("edge", "site_auth").Strings("paths")
	if strings.Join(got, ",") != "/admin,/secret/page" {
		t.Errorf("paths = %v, want /admin and /secret/page", got)
	}
}
