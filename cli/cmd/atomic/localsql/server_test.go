package localsql

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// project writes files (path to text) into a fresh folder and returns it.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const ledgerSchema = `
CREATE TABLE accounts (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE entries (id INTEGER PRIMARY KEY, account INTEGER NOT NULL REFERENCES accounts(id), cents INTEGER);
CREATE TABLE things (i INTEGER, r REAL, t TEXT, b BLOB, n TEXT, d DATE, at DATETIME, ts TIMESTAMP, flag BOOLEAN);
`

func ledger(t *testing.T) *Server {
	t.Helper()
	dir := project(t, map[string]string{"schema.sql": ledgerSchema})
	s, err := Start(t.TempDir(), []Database{{Name: "ledger", Schema: filepath.Join(dir, "schema.sql")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// call posts body to route as an SDK does, and returns the status and the reply.
func call(t *testing.T, s *Server, route, body string) (int, string) {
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
	return resp.StatusCode, string(raw)
}

func expect(t *testing.T, s *Server, route, body string, status int, reply string) {
	t.Helper()
	gotStatus, got := call(t, s, route, body)
	if gotStatus != status || got != reply {
		t.Errorf("POST %s %s\n got %d %s\nwant %d %s", route, body, gotStatus, got, status, reply)
	}
}

func begin(t *testing.T, s *Server) string {
	t.Helper()
	status, reply := call(t, s, "/sql/begin", `{"db":"ledger"}`)
	token, found := strings.CutPrefix(reply, `{"tx":"`)
	if status != 200 || !found {
		t.Fatalf("begin: %d %s", status, reply)
	}
	return strings.TrimSuffix(token, `"}`)
}

const countAccounts = `{"db":"ledger","sql":"SELECT count(*) AS n FROM accounts","args":[]}`

func count(n string) string { return `{"columns":["n"],"rows":[[` + n + `]]}` }

func TestAQueryAndAnInsertAnswerInTheSlicesShapes(t *testing.T) {
	s := ledger(t)
	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"INSERT INTO accounts(name) VALUES (?)","args":["ana"]}`,
		200, `{"last_insert_id":1,"rows_affected":1}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT id, name FROM accounts","args":null}`,
		200, `{"columns":["id","name"],"rows":[[1,"ana"]]}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT id FROM accounts WHERE name = ?","args":["nobody"]}`,
		200, `{"columns":["id"],"rows":[]}`)
}

func TestATransactionCommitsAndRollsBack(t *testing.T) {
	s := ledger(t)
	insert := func(tx, name string) {
		t.Helper()
		status, reply := call(t, s, "/sql/execute",
			`{"db":"ledger","sql":"INSERT INTO accounts(name) VALUES (?)","args":["`+name+`"],"tx":"`+tx+`"}`)
		if status != 200 {
			t.Fatalf("insert: %d %s", status, reply)
		}
	}

	tx := begin(t, s)
	insert(tx, "ana")
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT count(*) AS n FROM accounts","args":[],"tx":"`+tx+`"}`, 200, count("1"))
	expect(t, s, "/sql/query", countAccounts, 200, count("0"))
	expect(t, s, "/sql/commit", `{"tx":"`+tx+`"}`, 204, "")
	expect(t, s, "/sql/query", countAccounts, 200, count("1"))
	expect(t, s, "/sql/commit", `{"tx":"`+tx+`"}`, 400, `{"error":"sql: unknown transaction token"}`)

	tx = begin(t, s)
	insert(tx, "bo")
	expect(t, s, "/sql/rollback", `{"tx":"`+tx+`"}`, 204, "")
	expect(t, s, "/sql/query", countAccounts, 200, count("1"))
	expect(t, s, "/sql/rollback", `{"tx":"`+tx+`"}`, 204, "")
	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"DELETE FROM accounts","args":[],"tx":"`+tx+`"}`,
		400, `{"error":"unknown transaction token"}`)
}

func TestAnAbandonedTransactionIsRolledBack(t *testing.T) {
	write := `{"db":"ledger","sql":"INSERT INTO accounts(name) VALUES ('ana')","args":[],"tx":"`

	for what, abandon := range map[string]func(*Server){
		"idle past the timeout": func(s *Server) {
			s.mu.Lock()
			s.idle = 0
			s.mu.Unlock()
			time.Sleep(time.Millisecond)
			s.sweep()
		},
		"its process is gone": func(s *Server) { s.RollbackAll() },
	} {
		s := ledger(t)
		tx := begin(t, s)
		if status, reply := call(t, s, "/sql/execute", write+tx+`"}`); status != 200 {
			t.Fatalf("%s: %d %s", what, status, reply)
		}
		abandon(s)
		expect(t, s, "/sql/commit", `{"tx":"`+tx+`"}`, 400, `{"error":"sql: unknown transaction token"}`)
		expect(t, s, "/sql/query", countAccounts, 200, count("0"))
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	s := ledger(t)
	orphan := `{"db":"ledger","sql":"INSERT INTO entries(account, cents) VALUES (99, 1)","args":[]`
	expect(t, s, "/sql/execute", orphan+`}`, 400, `{"error":"FOREIGN KEY constraint failed"}`)
	expect(t, s, "/sql/execute", orphan+`,"tx":"`+begin(t, s)+`"}`, 400, `{"error":"FOREIGN KEY constraint failed"}`)
}

// Every value comes back as SQLite stores it, whatever the column is declared
// as, and binary travels tagged in both directions.
func TestValueTypesComeBackAsASliceReturnsThem(t *testing.T) {
	s := ledger(t)
	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"INSERT INTO things VALUES (?,?,?,?,?,?,?,?,?)","args":`+
		`[9007199254740993, 2.0, "a\nb", {"$bytes":"AP8="}, null, "2026-01-02", "2026-01-02 03:04:05", 1700000000, true]}`,
		200, `{"last_insert_id":1,"rows_affected":1}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT * FROM things","args":[]}`, 200,
		`{"columns":["i","r","t","b","n","d","at","ts","flag"],"rows":[[9007199254740993,2.0,"a\nb",{"$bytes":"AP8="},null,`+
			`"2026-01-02","2026-01-02 03:04:05",1700000000,1]]}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT ? AS o, ? AS f, x'' AS e, 1.5 AS h","args":[{"b":"<x>","a":[1]}, 3.5]}`, 200,
		`{"columns":["o","f","e","h"],"rows":[["{\"a\":[1],\"b\":\"\u003cx\u003e\"}",3.5,{"$bytes":""},1.5]]}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT ?","args":[{"$bytes":"AP8"}]}`, 400,
		`{"error":"args[0] (bound to ?1): a {\"$bytes\": ...} value must be a string of standard base64 with padding"}`)
}

func TestWhatASliceRefusesIsRefused(t *testing.T) {
	s := ledger(t)
	several := `{"error":"` + errSeveralStatements.Error() + `"}`
	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"INSERT INTO accounts(name) VALUES ('a'); INSERT INTO accounts(name) VALUES ('b')","args":[]}`, 400, several)
	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"CREATE TABLE x(y); INSERT INTO x VALUES (1)","args":[]}`, 400, several)
	expect(t, s, "/sql/query", countAccounts, 200, count("0"))
	// A trailing semicolon and comment are no second statement, and neither is
	// the body of a trigger.
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT count(*) AS n FROM accounts; -- done","args":[]}`, 200, count("0"))
	if status, reply := call(t, s, "/sql/execute", `{"db":"ledger","sql":"CREATE TRIGGER tr AFTER INSERT ON accounts BEGIN DELETE FROM things; DELETE FROM entries; END;","args":[]}`); status != 200 {
		t.Errorf("a trigger is one statement: %d %s", status, reply)
	}

	expect(t, s, "/sql/execute", `{"db":"ledger","sql":"SELECT 1","args":[]}`, 400,
		`{"error":"Execute returned results - did you mean to call query?"}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT ?","args":[]}`, 400,
		`{"error":"Wrong number of parameters passed to query. Got 0, needed 1"}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT 1","args":[2]}`, 400,
		`{"error":"Wrong number of parameters passed to query. Got 1, needed 0"}`)
	expect(t, s, "/sql/query", `{"db":"other","sql":"SELECT 1","args":[]}`, 404, `{"error":"no such database \"other\""}`)
	tooMany := `{"error":"this slice allows 1 SQL database and holds 1"}`
	expect(t, s, "/sql/execute", `{"db":"other","sql":"DELETE FROM accounts","args":[]}`, 429, tooMany)
	expect(t, s, "/sql/begin", `{"db":"other"}`, 429, tooMany)
	expect(t, s, "/sql/query", `{"db":"../x","sql":"SELECT 1","args":[]}`, 400, `{"error":"invalid db name"}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"`+strings.Repeat(" ", maxStatementBytes+1)+`","args":[]}`, 413,
		`{"error":"an SQL statement can be at most 64 KiB"}`)
}

// A web page open on this computer can post to a loopback port only with a
// content type that is not JSON, or under a name that is not the address.
func TestOnlyTheFunctionIsAnswered(t *testing.T) {
	s := ledger(t)
	for what, change := range map[string]func(*http.Request){
		"a form post":  func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"another name": func(r *http.Request) { r.Host = "attacker.example" },
	} {
		req, err := http.NewRequest(http.MethodPost, s.URL()+"/sql/query", strings.NewReader(countAccounts))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		change(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s was answered %d", what, resp.StatusCode)
		}
	}
}

// Schema, then migrations in number order, each once, then a seed that runs
// only while the first table is empty.
func TestTheDriftfilesFilesAreAppliedInOrder(t *testing.T) {
	dir := project(t, map[string]string{
		"schema.sql":          "CREATE TABLE log (step TEXT);",
		"migrations/2_b.sql":  "INSERT INTO steps VALUES ('two');",
		"migrations/10_c.sql": "INSERT INTO steps VALUES ('ten');",
		"migrations/1_a.sql":  "CREATE TABLE steps (step TEXT); INSERT INTO steps VALUES ('one');",
		"migrations/note.txt": "not a migration",
		"seed.sql":            "INSERT INTO log VALUES ('seeded');",
	})
	s, err := Start(t.TempDir(), []Database{{
		Name: "ledger", Schema: filepath.Join(dir, "schema.sql"),
		Migrations: filepath.Join(dir, "migrations"), Seed: filepath.Join(dir, "seed.sql"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT step FROM steps","args":[]}`, 200,
		`{"columns":["step"],"rows":[["one"],["two"],["ten"]]}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT version, name FROM _drift_migrations ORDER BY rowid","args":[]}`, 200,
		`{"columns":["version","name"],"rows":[[1,"1_a.sql"],[2,"2_b.sql"],[10,"10_c.sql"]]}`)
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT step FROM log","args":[]}`, 200,
		`{"columns":["step"],"rows":[["seeded"]]}`)
}

func TestASeedIsLeftAloneWhenTheFirstTableHoldsData(t *testing.T) {
	dir := project(t, map[string]string{
		"schema.sql": "CREATE TABLE log (step TEXT); INSERT INTO log VALUES ('there');",
		"seed.sql":   "INSERT INTO log VALUES ('seeded');",
	})
	s, err := Start(t.TempDir(), []Database{{Name: "ledger", Schema: filepath.Join(dir, "schema.sql"), Seed: filepath.Join(dir, "seed.sql")}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect(t, s, "/sql/query", `{"db":"ledger","sql":"SELECT step FROM log","args":[]}`, 200,
		`{"columns":["step"],"rows":[["there"]]}`)
}

func TestAFailingFileStopsTheStartAndIsNamed(t *testing.T) {
	good := "CREATE TABLE a (x);"
	for what, c := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"a migration that fails": {
			map[string]string{"migrations/1_a.sql": good, "migrations/2_broken.sql": "CREATE TABEL b (x);"},
			[]string{"2_broken.sql failed and was rolled back", "syntax error"},
		},
		"a migration that ends its transaction": {
			map[string]string{"migrations/1_a.sql": good + " COMMIT;"},
			[]string{"1_a.sql ended its own transaction"},
		},
		"a file name without a number": {
			map[string]string{"migrations/users.sql": good},
			[]string{"users.sql", "<number>_<name>.sql"},
		},
		"two files with one number": {
			map[string]string{"migrations/1_a.sql": good, "migrations/01_b.sql": good},
			[]string{"1_a.sql", "01_b.sql", "share the number 1"},
		},
		"a schema that fails": {
			map[string]string{"schema.sql": "nonsense;", "migrations/1_a.sql": good},
			[]string{"schema.sql", "syntax error"},
		},
		"a seed that fails": {
			map[string]string{"seed.sql": "INSERT INTO nowhere VALUES (1);", "migrations/1_a.sql": good},
			[]string{"seed.sql", "no such table"},
		},
	} {
		dir := project(t, c.files)
		db := Database{Name: "ledger", Migrations: filepath.Join(dir, "migrations")}
		if _, found := c.files["schema.sql"]; found {
			db.Schema = filepath.Join(dir, "schema.sql")
		}
		if _, found := c.files["seed.sql"]; found {
			db.Seed = filepath.Join(dir, "seed.sql")
		}
		s, err := Start(t.TempDir(), []Database{db})
		if err == nil {
			s.Close()
			t.Errorf("%s: the database started", what)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q does not say %q", what, err, want)
			}
		}
	}
}

// Writers on separate connections wait for one another, as on a slice.
func TestConcurrentWritesAllLand(t *testing.T) {
	s := ledger(t)
	done := make(chan string, 40)
	for i := range 20 {
		go func() {
			_, reply := call(t, s, "/sql/execute", `{"db":"ledger","sql":"INSERT INTO accounts(name) VALUES (?)","args":["a`+string(rune('a'+i))+`"]}`)
			done <- reply
		}()
		go func() {
			_, reply := call(t, s, "/sql/query", countAccounts)
			done <- reply
		}()
	}
	for range 40 {
		if reply := <-done; strings.Contains(reply, "error") {
			t.Error(reply)
		}
	}
	expect(t, s, "/sql/query", countAccounts, 200, count("20"))
}
