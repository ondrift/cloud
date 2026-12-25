package atomic_cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What a Go handler of the wrong shape is told.
//
// The generated entry point calls the handler as
// `status, message, payload, headers := Name(req)`, so any other shape fails as
// `assignment mismatch: 4 variables but Name returns 1 value` — in a main.go the
// author never wrote and cannot open. The shape it collides with most is the
// SDK's own `func(drift.Request) drift.Response`, which is what `drift.Run`
// takes and what every handler in Drift's platform repo is.

const mismatch = `# audit
./main.go:41:40: assignment mismatch: 4 variables but Head returns 1 value`

var head = goEntry{handler: "Head", method: "get"}

// THE ONE THAT MATTERS: the hint has to name the drift.Response case, because
// that is the shape someone arrives with, and the compiler's message gives them
// no way to discover that a second convention exists.
func TestHandlerShapeHint_NamesTheResponseShapeAndTheWayOut(t *testing.T) {
	hint := handlerShapeHint(head, mismatch)
	if hint == "" {
		t.Fatal("an assignment mismatch on the handler produced no hint at all")
	}
	for _, want := range []string{
		"drift.Response", // the shape they have
		"drift.Run",      // where they got it
		"`handler`",      // where the fix is declared
		"r.Status",       // the unpacking, spelled out
		"Head",           // their function, by name
	} {
		if !strings.Contains(hint, want) {
			t.Errorf("the hint never mentions %q:\n%s", want, hint)
		}
	}
}

// THE CONTROL, and the reason the match is narrow. An ordinary compile error in
// the user's own code must not be dressed up as a signature problem — that would
// send someone rewriting a correct handler to chase a mistake they did not make.
func TestHandlerShapeHint_StaysSilentOnAnOrdinaryBuildError(t *testing.T) {
	for _, out := range []string{
		"./ingest.go:12:2: undefined: fmt",
		"./verify.go:7:1: syntax error: unexpected }",
		"# audit\n./record.go:40:9: cannot use x (variable of type int) as string value",
		"",
	} {
		if h := handlerShapeHint(head, out); h != "" {
			t.Errorf("a plain build error produced a signature hint:\n  build: %q\n  hint: %s", out, h)
		}
	}
}

// The mismatch has to be about THIS handler. An assignment mismatch somewhere
// else in the backend is the user's own bug, and claiming it is the entry point's
// shape points them at the wrong file.
func TestHandlerShapeHint_OnlyFiresForTheFunctionBeingBuilt(t *testing.T) {
	other := `./lib.go:9:2: assignment mismatch: 2 variables but helper returns 1 value`
	if h := handlerShapeHint(head, other); h != "" {
		t.Errorf("a mismatch in unrelated code was blamed on the handler:\n%s", h)
	}
	for _, out := range []string{
		"./lib.go:9:2: not enough arguments in call to helper",
		"./lib.go:9:2: cannot use x (variable of type int) as string value in argument to helper",
	} {
		if h := handlerShapeHint(head, out); h != "" {
			t.Errorf("a bad call in unrelated code was blamed on the handler:\n  build: %s\n  hint: %s", out, h)
		}
	}
}

// A handler whose arguments do not fit the call the generated main makes is a
// shape mismatch too, and the hint names the context-first shape beside the
// plain one, since a handler half-converted to take a context is a likely way to
// get here.
func TestHandlerShapeHint_FiresOnAWrongArgumentListAndNamesTheContextShapes(t *testing.T) {
	for _, out := range []string{
		"./main.go:16:44: not enough arguments in call to PostRPC\n\thave (context.Context, Body)\n\twant (context.Context, Body, drift.Request)",
		"./main.go:16:44: too many arguments in call to PostRPC",
		"./main.go:16:48: cannot use body (variable of type Body) as context.Context value in argument to PostRPC",
	} {
		hint := handlerShapeHint(goEntry{handler: "PostRPC", method: "post"}, out)
		if hint == "" {
			t.Errorf("no hint for a call that does not fit the handler:\n%s", out)
			continue
		}
		for _, want := range []string{
			"func PostRPC(ctx context.Context, body map[string]any, req drift.Request)",
			"func PostRPC(body map[string]any, req drift.Request)",
		} {
			if !strings.Contains(hint, want) {
				t.Errorf("the hint does not name %q:\n%s", want, hint)
			}
		}
	}
}

// EVERY SHAPE THE HINT SHOWS IS ONE THE BUILD ACCEPTS, for every method: each is
// written as a real handler, bound by the entry point generateMain renders for
// that method, and compiled. A DELETE carries a body, so a hint that shows it the
// shape of a GET sends the author from one refusal to the next.
func TestHandlerShapeHint_ShowsOnlyShapesTheBuildAccepts(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("this test compiles handlers and needs a Go toolchain on PATH: %v", err)
	}
	sdk, err := filepath.Abs(sdkRoot)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "go.mod"), "module shapes\n\ngo 1.26\n\nrequire github.com/ondrift/cloud/sdk v0.0.0\n\n"+
		"replace github.com/ondrift/cloud/sdk => "+sdk+"\n")

	entries := []goEntry{{handler: "H", method: "get", stream: "sse"}, {handler: "H", method: "post", stream: "sse"}}
	for _, method := range SlotMethods {
		entries = append(entries, goEntry{handler: "H", method: method})
	}
	for _, e := range entries {
		hint := handlerShapeHint(e, "./main.go:9:2: too many arguments in call to H")
		for i, shape := range goHandlerShapes(e) {
			if !strings.Contains(hint, shape+"\n") {
				t.Errorf("%s: the hint does not show %q:\n%s", e.method, shape, hint)
			}
			returns, imports := `return 200, "OK", nil, nil`, ""
			if e.method == WorkerMethod {
				returns = "return nil"
			}
			if strings.Contains(shape, "context.Context") {
				imports += "import \"context\"\n"
			}
			if strings.Contains(shape, "drift.Request") {
				imports += "import drift \"github.com/ondrift/cloud/sdk/go\"\n"
			}
			dir := filepath.Join(root, fmt.Sprintf("%s%s%d", e.method, e.stream, i))
			write(filepath.Join(dir, "h.go"), "package main\n\n"+imports+"\n"+shape+" { "+returns+" }\n")
			if err := generateMain(dir, e, withGenmain); err != nil {
				t.Errorf("%s: %q is refused: %v", e.method, shape, err)
			}
		}
		for _, line := range strings.Split(hint, "\n") {
			shown := strings.TrimSuffix(strings.TrimSpace(line), " {")
			if strings.HasPrefix(shown, "func ") && !slices.Contains(goHandlerShapes(e), shown) {
				t.Errorf("%s: the hint shows %q, which is not one of its shapes", e.method, shown)
			}
		}
	}

	cmd := exec.Command(goBin, "vet", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("a shape the hint shows does not build: %v\n%s", err, out)
	}
}

// writeHandler writes one Go source file declaring a handler and returns its
// directory.
func writeHandler(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "handler.go"), []byte("package main\n\n"+src), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The four handler shapes, read the way the body type always was: the body is
// the first parameter after a leading context.Context, and only a first
// parameter of that type says the handler takes the call's context.
func TestGoHandlerShape_ReadsEveryShape(t *testing.T) {
	for name, tc := range map[string]struct {
		src      string
		body     string
		takesCtx bool
	}{
		"body":         {"func H(body LoginBody, req drift.Request) (int, string, any, map[string]string)", "LoginBody", false},
		"request only": {"func H(req drift.Request) (int, string, any, map[string]string)", "drift.Request", false},
		"ctx, body":    {"func H(ctx context.Context, body LoginBody, req drift.Request) (int, string, any, map[string]string)", "LoginBody", true},
		"ctx, request": {"func H(ctx context.Context, req drift.Request) (int, string, any, map[string]string)", "drift.Request", true},
		"unnamed ctx":  {"func H(_ context.Context, body map[string]any, req drift.Request) (int, string, any, map[string]string)", "map[string]any", true},
		"over lines": {"func H(\n\tctx context.Context,\n\tbody json.RawMessage,\n\treq drift.Request,\n) (int, string, any, map[string]string)",
			"json.RawMessage", true},
		"a body named ctx": {"func H(ctx LoginBody, req drift.Request) (int, string, any, map[string]string)", "LoginBody", false},
	} {
		t.Run(name, func(t *testing.T) {
			body, takesCtx := GoHandlerShape(writeHandler(t, tc.src+" {\n\treturn 200, \"\", nil, nil\n}\n"), "H")
			if body != tc.body || takesCtx != tc.takesCtx {
				t.Errorf("GoHandlerShape = (%q, %v), want (%q, %v)", body, takesCtx, tc.body, tc.takesCtx)
			}
		})
	}
}

// A handler it cannot find keeps the historical fallback and no context, so
// the main renders exactly as it did; and the generated main.go is never read
// as the user's declaration.
func TestGoHandlerShape_FallsBackWhereItCannotRead(t *testing.T) {
	dir := writeHandler(t, "func Other(body LoginBody, req drift.Request) {}\n")
	if err := os.WriteFile(filepath.Join(dir, "main.go"),
		[]byte("package main\n\nfunc H(ctx context.Context, body Wrong, req drift.Request) {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body, takesCtx := GoHandlerShape(dir, "H"); body != "RequestBody" || takesCtx {
		t.Errorf("GoHandlerShape = (%q, %v), want the fallback (\"RequestBody\", false)", body, takesCtx)
	}
}
