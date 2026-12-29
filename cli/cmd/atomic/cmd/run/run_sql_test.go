package atomic_cmd

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ondrift/cloud/cli/cmd/atomic/localsql"
	"github.com/ondrift/cloud/cli/cmd/project"
)

func startedSQL(t *testing.T) *localsql.Server {
	t.Helper()
	s, err := startSQL(t.TempDir(), []localsql.Database{{Name: "ledger"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func post(t *testing.T, s *localsql.Server, route, body string) string {
	t.Helper()
	resp, err := http.Post(s.URL()+route, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Without --sql the function's SQL calls are answered as they always were: the
// SDK is told of no database. With it, the SDK is told where to send SQL, and
// nothing that would take login or another store away from the SDK.
func TestProcessEnv_NamesTheSQLDatabaseOnlyWhenAsked(t *testing.T) {
	for _, name := range []string{"DRIFT_SQL_URL", "BACKBONE_URL", "DEED_URL"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	added := func(r *devRunner) map[string]string {
		out := map[string]string{}
		for _, e := range r.processEnv() {
			name, value, _ := strings.Cut(e, "=")
			if name == "DRIFT_SQL_URL" || name == "BACKBONE_URL" || name == "DEED_URL" {
				out[name] = value
			}
		}
		return out
	}

	if got := added(&devRunner{srcDir: t.TempDir(), port: 3000}); len(got) != 0 {
		t.Errorf("without --sql the function is told %v", got)
	}
	s := startedSQL(t)
	got := added(&devRunner{srcDir: t.TempDir(), port: 3000, database: s})
	if len(got) != 1 || got["DRIFT_SQL_URL"] != s.URL() {
		t.Errorf("with --sql the function is told %v, want DRIFT_SQL_URL=%s alone", got, s.URL())
	}
}

func TestStoppingTheFunctionRollsBackItsTransactions(t *testing.T) {
	s := startedSQL(t)
	token := strings.TrimSuffix(strings.TrimPrefix(post(t, s, "/sql/begin", `{"db":"ledger"}`), `{"tx":"`), `"}`)

	(&devRunner{database: s, procLock: &sync.Mutex{}}).stopProcess()

	if got := post(t, s, "/sql/commit", `{"tx":"`+token+`"}`); !strings.Contains(got, "unknown transaction token") {
		t.Errorf("the transaction outlived its function: commit answered %q", got)
	}
}

func TestSQLNeedsADeclaredDatabase(t *testing.T) {
	_, err := startSQL(t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), "declares none") {
		t.Errorf("got %v", err)
	}
}

func TestHelpDescribesTheSQLOption(t *testing.T) {
	cmd := Run(nil)
	flag := cmd.Flags().Lookup("sql")
	if flag == nil || flag.DefValue != "false" {
		t.Fatalf("--sql is not an option that is off until asked for: %+v", flag)
	}
	for _, want := range []string{"SQLite files on this computer", "schema, migrations and seed", "removed when you stop it", "needs a slice"} {
		if !strings.Contains(cmd.Long, want) {
			t.Errorf("the help does not say %q", want)
		}
	}
}

// useRealSchema gives the compile the platform's schema, from the copy the
// repository holds.
func useRealSchema(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "testdata", "driftfile.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".drift"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".drift", "driftfile.schema.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The command reads the Driftfile's databases, and a migration that fails stops
// it, naming the file, before anything is built.
func TestAFailingMigrationStopsTheRun(t *testing.T) {
	root := t.TempDir()
	for path, text := range map[string]string{
		"atomic/main.py":               "def ledger(req):\n    return {}\n",
		"migrations/0001_accounts.sql": "CREATE TABLE accounts (id INTEGER);",
		"migrations/0002_broken.sql":   "CREATE TABEL entries (id INTEGER);",
		"Driftfile": "slice \"demo\" {}\natomic {\n  backend \"default\" {\n    function \"GET /ledger\" {\n" +
			"      handler = \"ledger\"\n      memory = \"64MiB\"\n    }\n  }\n}\n" +
			"backbone {\n  sql \"ledger\" {\n    size = \"10MiB\"\n    migrations = \"./migrations\"\n  }\n}\n",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	useRealSchema(t)
	t.Cleanup(func() { localsql.Declare(nil) })

	cmd := Run(project.FunctionSpecsInDir)
	cmd.SetArgs([]string{filepath.Join(root, "atomic"), "--sql", "--quiet"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "migrations", "0002_broken.sql")) {
		t.Errorf("the run answered %v, want it to stop on 0002_broken.sql", err)
	}
}
