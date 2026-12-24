package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// A migrations directory is a path the file names, so its absence is reported
// at parse time, at the attribute that names it, with every other missing path.
func TestParseDriftfile_ReportsAMissingMigrationsDirectory(t *testing.T) {
	withRealSchema(t)
	body := "slice \"demo\" {}\n" +
		"backbone {\n  sql \"orders\" {\n    size       = \"10MiB\"\n    migrations = \"./migrations\"\n  }\n}\n"
	path := writeDriftfile(t, body)

	_, err := ParseDriftfile(path)
	if err == nil || !strings.Contains(err.Error(), "migrations") || !strings.Contains(err.Error(), "Driftfile:5:") {
		t.Fatalf("got %v, want one error naming the missing migrations directory at line 5", err)
	}

	mustMkdir(t, filepath.Join(filepath.Dir(path), "migrations"))
	if _, err := ParseDriftfile(path); err != nil {
		t.Errorf("the directory exists, so nothing must be reported: %v", err)
	}
}

// `migrations` passes through the parse untouched, under a schema that defines
// it. The CLI holds no typed mirror of a database entry, so this is the whole of
// what "implements 1.18.0" asks of the parse.
//
// The schema is the one under test when DRIFT_SCHEMA_UNDER_TEST is set, and the
// cached one otherwise. A schema older than 1.18.0 refuses the key, so it skips.
func TestParse_CarriesSQLMigrationsThrough(t *testing.T) {
	raw, err := schemaForRoundTrip(t)
	if err != nil {
		t.Skip(err.Error())
	}
	var doc struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(raw, &doc)
	if common.DriftfileMajor(doc.Version) == 1 && minorOf(doc.Version) < 18 {
		t.Skipf("the schema here is %s, which predates `migrations`", doc.Version)
	}
	withSchema(t, string(raw))

	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "migrations"))
	mustWrite(t, filepath.Join(root, "Driftfile"),
		"slice \"demo\" {}\n"+
			"backbone {\n  sql \"orders\" {\n    size       = \"10MiB\"\n    migrations = \"./migrations\"\n  }\n}\n")
	m, err := ParseDriftfile(filepath.Join(root, "Driftfile"))
	if err != nil {
		t.Fatalf("a Driftfile declaring migrations does not parse under %s: %v", doc.Version, err)
	}
	entries := m.Slice().Entries("name", "backbone", "sql")
	if len(entries) != 1 || entries[0].Str("migrations") != "./migrations" {
		t.Errorf("the parsed entry lost `migrations`: %v", entries)
	}
}

func schemaForRoundTrip(t *testing.T) ([]byte, error) {
	t.Helper()
	if p := os.Getenv("DRIFT_SCHEMA_UNDER_TEST"); p != "" {
		return os.ReadFile(p) // #nosec G304 -- a path the operator supplied, in a test
	}
	return common.LocalDriftfileSchema()
}

func minorOf(v string) int {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) < 2 {
		return 0
	}
	n := 0
	for _, c := range parts[1] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}
