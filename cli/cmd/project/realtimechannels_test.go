package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// needRealtimeSchema installs the platform's schema and skips when it is older
// than the release that added `backbone.realtime`: a file declaring the block
// cannot compile against a schema that has no such key. The cases run wherever
// the api serves 2.1.0 or later.
func needRealtimeSchema(t *testing.T) {
	t.Helper()
	withRealSchema(t)
	raw, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".drift", "driftfile.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"realtimeSection"`) {
		t.Skip("the cached Driftfile schema predates 2.1.0 and has no backbone.realtime")
	}
}

// realtimeManifest is a manifest whose document carries the given
// backbone.realtime value, for the cases that do not need a compile.
func realtimeManifest(realtime any) *Manifest {
	return &Manifest{slice: Node{"backbone": map[string]any{"realtime": realtime}}}
}

const realtimeFile = `slice "demo" {}

canvas {
  site "/" { dir = "site" }
}

backbone {
  realtime {
    client_channels = ["chat", "room:*"]
  }
}
`

const noRealtimeFile = `slice "demo" {}

canvas {
  site "/" { dir = "site" }
}
`

// ─── reading the document ───────────────────────────────────────────────────

// A file with no realtime block declares nothing.
func TestClientChannels_AbsentDeclaresNothing(t *testing.T) {
	m := &Manifest{slice: Node{"backbone": map[string]any{}}}
	declared, channels, err := declaredClientChannels(m)
	if err != nil || declared || len(channels) != 0 {
		t.Errorf("declaredClientChannels = %v %v %v, want nothing declared", declared, channels, err)
	}
	if err := preflightClientChannels(m); err != nil {
		t.Errorf("an absent realtime block failed the preflight: %v", err)
	}
}

// The list is read as written, and an empty one is a declaration: it closes
// every channel.
func TestClientChannels_ReadsTheDeclaredList(t *testing.T) {
	declared, channels, err := declaredClientChannels(realtimeManifest(map[string]any{
		"client_channels": []any{"chat", "room:*"},
	}))
	if err != nil || !declared || strings.Join(channels, ",") != "chat,room:*" {
		t.Errorf("declaredClientChannels = %v %v %v, want chat and room:*", declared, channels, err)
	}

	declared, channels, err = declaredClientChannels(realtimeManifest(map[string]any{
		"client_channels": []any{},
	}))
	if err != nil || !declared || len(channels) != 0 {
		t.Errorf("an empty list = %v %v %v, want a declaration of no channels", declared, channels, err)
	}
}

func TestClientChannels_PreflightRefusesWhatIsNotAListOfNames(t *testing.T) {
	for _, c := range []struct {
		realtime any
		want     string
	}{
		{map[string]any{"client_channels": "chat"},
			`realtime.client_channels must be a list of channel names, such as ["chat", "room:*"]`},
		{map[string]any{"client_channels": []any{"chat", 7}},
			`realtime.client_channels[1]: 7 is not a channel name`},
		{map[string]any{},
			`realtime.client_channels must be a list of channel names, such as ["chat", "room:*"]`},
	} {
		err := preflightClientChannels(realtimeManifest(c.realtime))
		if err == nil || err.Error() != c.want {
			t.Errorf("preflight of %v = %v, want %q", c.realtime, err, c.want)
		}
	}
}

// ─── compiling the block ────────────────────────────────────────────────────

func TestCompile_RealtimeWritesTheDocumentKey(t *testing.T) {
	needRealtimeSchema(t)
	c, err := CompileDriftfile(writeDriftfile(t, realtimeFile, "site/"))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	got := c.Manifest.Slice().Strings("backbone", "realtime", "client_channels")
	if strings.Join(got, ",") != "chat,room:*" {
		t.Errorf("backbone.realtime.client_channels = %v, want chat and room:*", got)
	}
}

func TestCompile_AnEmptyRealtimeListIsKept(t *testing.T) {
	needRealtimeSchema(t)
	c, err := CompileDriftfile(writeDriftfile(t,
		noRealtimeFile+"backbone {\n  realtime {\n    client_channels = []\n  }\n}\n", "site/"))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !c.Manifest.Slice().Has("backbone", "realtime", "client_channels") {
		t.Error("an empty client_channels was dropped from the document, so it would not close anything")
	}
}

func TestCompile_RealtimeMustNameClientChannels(t *testing.T) {
	needRealtimeSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t, noRealtimeFile+"backbone {\n  realtime {}\n}\n", "site/"))
	if err == nil || !strings.Contains(err.Error(), "client_channels") {
		t.Errorf("an empty realtime block compiled, or was refused without naming client_channels: %v", err)
	}
}

func TestCompile_OneRealtimeBlock(t *testing.T) {
	needRealtimeSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t,
		noRealtimeFile+"backbone {\n  realtime {\n    client_channels = [\"a\"]\n  }\n  realtime {\n    client_channels = [\"b\"]\n  }\n}\n", "site/"))
	if err == nil || !strings.Contains(err.Error(), "one realtime block") {
		t.Errorf("two realtime blocks = %v, want a refusal saying a slice has one", err)
	}
}

// An entry the slice would refuse is refused by the schema, at the file's line.
func TestCompile_AnInvalidChannelIsRefusedAtItsLine(t *testing.T) {
	needRealtimeSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t,
		noRealtimeFile+"backbone {\n  realtime {\n    client_channels = [\"chat\", \"not a channel\"]\n  }\n}\n", "site/"))
	if err == nil || !strings.Contains(err.Error(), "Driftfile:8:") {
		t.Errorf("an invalid channel = %v, want a refusal at Driftfile:8", err)
	}
}

// ─── applying ───────────────────────────────────────────────────────────────

// ─── planning ───────────────────────────────────────────────────────────────
