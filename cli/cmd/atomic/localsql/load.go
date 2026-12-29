package localsql

// A database is filled the way `drift apply` fills it on a slice: the schema,
// then the migrations in number order, then the seed.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Database is one `sql` block of the Driftfile, its files as paths on this
// computer. Every path but Name may be empty.
type Database struct {
	Name       string
	Schema     string
	Migrations string
	Seed       string
}

// migrationsTable records every applied migration, under the slice's name and
// with its columns.
const migrationsTable = "_drift_migrations"

type migration struct {
	version uint64
	file    string
	text    string
}

// load applies db's schema, migrations and seed to c.
func load(c *conn, db Database) error {
	// The whole set is checked before anything runs.
	migrations, err := readMigrations(db.Migrations)
	if err != nil {
		return err
	}
	if db.Schema != "" {
		if err := runFile(c, db.Schema); err != nil {
			return fmt.Errorf("schema %s: %w", db.Schema, err)
		}
	}
	if db.Migrations != "" {
		if err := migrate(c, migrations); err != nil {
			return err
		}
	}
	if db.Seed == "" {
		return nil
	}
	seeded, err := holdsData(c)
	if err != nil || seeded {
		return err
	}
	if err := runFile(c, db.Seed); err != nil {
		return fmt.Errorf("seed %s: %w", db.Seed, err)
	}
	return nil
}

// runFile runs a file of statements, and closes a transaction the file opened
// and did not finish.
func runFile(c *conn, path string) error {
	raw, err := os.ReadFile(path) // #nosec G304 -- a file the user's own Driftfile names
	if err != nil {
		return err
	}
	if err := c.script(string(raw)); err != nil {
		if c.inTransaction() {
			_ = c.script("ROLLBACK;")
		}
		return err
	}
	return nil
}

// migrationVersion reads the number of `<digits>_<name>.sql`, the name being
// letters, digits, _ and -.
func migrationVersion(file string) (uint64, bool) {
	stem, ok := strings.CutSuffix(file, ".sql")
	if !ok {
		return 0, false
	}
	digits, name, ok := strings.Cut(stem, "_")
	if !ok || len(digits) > 18 || name == "" {
		return 0, false
	}
	for _, r := range name {
		if r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return 0, false
		}
	}
	version, err := strconv.ParseUint(digits, 10, 64)
	return version, err == nil
}

// readMigrations reads the .sql files of dir in number order. dir "" holds
// none.
func readMigrations(dir string) ([]migration, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("migrations folder %s does not exist", dir)
	}
	if err != nil {
		return nil, err
	}
	var out []migration
	byVersion := map[uint64]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		version, ok := migrationVersion(e.Name())
		if !ok {
			return nil, fmt.Errorf("migration file name %q must be <number>_<name>.sql, with a name of "+
				"letters, digits, _ and - (e.g. 0001_create_users.sql)", path)
		}
		if other, taken := byVersion[version]; taken {
			return nil, fmt.Errorf("migrations %s and %s share the number %d, so neither can be "+
				"ordered before the other; renumber one", other, path, version)
		}
		byVersion[version] = path
		raw, err := os.ReadFile(path) // #nosec G304 -- a file in the folder the user's own Driftfile names
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: version, file: path, text: string(raw)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// migrate applies each migration in its own transaction and records it. The
// first that fails is rolled back and ends the run.
func migrate(c *conn, set []migration) error {
	if err := c.script("CREATE TABLE IF NOT EXISTS " + migrationsTable +
		" (version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at TEXT NOT NULL)"); err != nil {
		return err
	}
	for _, m := range set {
		failed := func(why error) error {
			return fmt.Errorf("migration %s failed and was rolled back: %w", m.file, why)
		}
		if err := c.script("BEGIN IMMEDIATE;"); err != nil {
			return failed(err)
		}
		if err := c.script(m.text); err != nil {
			_ = c.script("ROLLBACK;")
			return failed(err)
		}
		if !c.inTransaction() {
			return fmt.Errorf("migration %s ended its own transaction (a COMMIT, END or ROLLBACK in the file), "+
				"so it could not be applied as one unit; remove the transaction statements", m.file)
		}
		sum := sha256.Sum256([]byte(strings.ReplaceAll(m.text, "\r\n", "\n")))
		_, _, err := c.execute("INSERT INTO "+migrationsTable+" (version, name, checksum, applied_at) "+
			"VALUES (?1, ?2, ?3, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))",
			[]any{int64(m.version), filepath.Base(m.file), hex.EncodeToString(sum[:])}) // #nosec G115 -- at most 18 digits
		if err == nil {
			err = c.script("COMMIT;")
		}
		if err != nil {
			_ = c.script("ROLLBACK;")
			return failed(err)
		}
	}
	return nil
}

// holdsData reports whether the first table, by name, has a row, which is when
// a slice leaves the seed alone.
func holdsData(c *conn) (bool, error) {
	_, tables, err := c.query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' "+
		"AND name <> ?1 ORDER BY name LIMIT 1", []any{migrationsTable})
	if err != nil || len(tables) == 0 {
		return false, err
	}
	name, _ := tables[0][0].(string)
	_, rows, err := c.query(`SELECT 1 FROM "`+strings.ReplaceAll(name, `"`, `""`)+`" LIMIT 1`, nil)
	return len(rows) > 0, err
}
