package localsql

// SQLite is driven through its C interface and not through database/sql,
// because a slice hands back every value as SQLite stores it: a database/sql
// driver turns a DATE column into a time, and runs every statement of a text
// that holds several.

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// errSeveralStatements is what a query or execute carrying more than one
// statement is told, in the slice's words.
var errSeveralStatements = errors.New("this request holds more than one SQL statement, and a query or execute runs exactly one, " +
	"so none of it ran. Send each statement as its own request, inside begin and commit to apply " +
	"them together. A schema or seed file goes in the Driftfile's schema: or seed:, which run " +
	"every statement in it")

// pragmas are the settings a slice opens every database with.
const pragmas = "PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON;"

// conn is one SQLite connection. Every method but close and the constructor is
// called with mu held.
type conn struct {
	mu  sync.Mutex
	tls *libc.TLS
	db  uintptr
}

func open(path string) (*conn, error) {
	c := &conn{tls: libc.NewTLS()}
	name, err := libc.CString(path)
	if err != nil {
		c.tls.Close()
		return nil, err
	}
	defer libc.Xfree(c.tls, name)

	out := c.tls.Alloc(16)
	defer c.tls.Free(16)
	rc := sqlite3.Xsqlite3_open_v2(c.tls, name, out,
		sqlite3.SQLITE_OPEN_READWRITE|sqlite3.SQLITE_OPEN_CREATE|sqlite3.SQLITE_OPEN_FULLMUTEX, 0)
	c.db = pointerAt(out)
	if rc != sqlite3.SQLITE_OK {
		err := fmt.Errorf("open %s: %w", path, c.lastError())
		c.close()
		return nil, err
	}
	if err := c.script(pragmas); err != nil {
		c.close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return c, nil
}

func (c *conn) close() {
	if c.db != 0 {
		sqlite3.Xsqlite3_close_v2(c.tls, c.db)
		c.db = 0
		c.tls.Close()
	}
}

func (c *conn) lastError() error {
	return errors.New(libc.GoString(sqlite3.Xsqlite3_errmsg(c.tls, c.db)))
}

// script runs every statement of text: a schema, a seed, a migration.
func (c *conn) script(text string) error {
	z, err := libc.CString(text)
	if err != nil {
		return err
	}
	defer libc.Xfree(c.tls, z)
	if rc := sqlite3.Xsqlite3_exec(c.tls, c.db, z, 0, 0, 0); rc != sqlite3.SQLITE_OK {
		return c.lastError()
	}
	return nil
}

// inTransaction reports whether a BEGIN is still open.
func (c *conn) inTransaction() bool {
	return sqlite3.Xsqlite3_get_autocommit(c.tls, c.db) == 0
}

// statement is one compiled statement and the memory bound to it. stmt is 0 for
// a text that holds only comments.
type statement struct {
	c    *conn
	stmt uintptr
	mem  []uintptr
}

// compile compiles the first statement of the NUL-terminated text at z, and
// returns where the rest of it starts.
func (c *conn) compile(z uintptr) (stmt, rest uintptr, err error) {
	out := c.tls.Alloc(32)
	defer c.tls.Free(32)
	rc := sqlite3.Xsqlite3_prepare_v2(c.tls, c.db, z, -1, out, out+16)
	if rc != sqlite3.SQLITE_OK {
		return 0, 0, c.lastError()
	}
	return pointerAt(out), pointerAt(out + 16), nil
}

// pointerAt reads the pointer SQLite wrote at p, in memory Go's collector does
// not manage.
func pointerAt(p uintptr) uintptr {
	return **(**uintptr)(unsafe.Pointer(&p)) // #nosec G103 -- reading an out parameter
}

// prepare compiles the one statement text holds and binds args to it, refusing
// a text that holds a second one before any of it runs.
func (c *conn) prepare(text string, args []any) (*statement, error) {
	// A request still running when the server closed finds no connection.
	if c.db == 0 {
		return nil, errors.New("the database is closed")
	}
	z, err := libc.CString(text)
	if err != nil {
		return nil, err
	}
	defer libc.Xfree(c.tls, z)

	stmt, rest, err := c.compile(z)
	if err != nil {
		return nil, err
	}
	s := &statement{c: c, stmt: stmt}
	if stmt == 0 {
		return s, nil
	}
	// A second statement that does not compile (it names a table the first
	// would create) is still a second statement.
	second, _, err := c.compile(rest)
	if second != 0 {
		sqlite3.Xsqlite3_finalize(c.tls, second)
	}
	if err != nil || second != 0 {
		s.close()
		return nil, errSeveralStatements
	}
	if err := s.bind(args); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// bind binds args, which are nil, int64, float64, string or []byte.
func (s *statement) bind(args []any) error {
	tls := s.c.tls
	if need := int(sqlite3.Xsqlite3_bind_parameter_count(tls, s.stmt)); need != len(args) {
		return fmt.Errorf("Wrong number of parameters passed to query. Got %d, needed %d", len(args), need)
	}
	for i, arg := range args {
		n := int32(i + 1) // #nosec G115 -- SQLite caps the number of parameters far below this
		var rc int32
		switch v := arg.(type) {
		case nil:
			rc = sqlite3.Xsqlite3_bind_null(tls, s.stmt, n)
		case int64:
			rc = sqlite3.Xsqlite3_bind_int64(tls, s.stmt, n, v)
		case float64:
			rc = sqlite3.Xsqlite3_bind_double(tls, s.stmt, n, v)
		case string:
			p, length, err := s.copy(v)
			if err != nil {
				return err
			}
			rc = sqlite3.Xsqlite3_bind_text(tls, s.stmt, n, p, length, 0)
		case []byte:
			p, length, err := s.copy(string(v))
			if err != nil {
				return err
			}
			rc = sqlite3.Xsqlite3_bind_blob(tls, s.stmt, n, p, length, 0)
		default:
			return fmt.Errorf("cannot bind a %T", arg)
		}
		if rc != sqlite3.SQLITE_OK {
			return s.c.lastError()
		}
	}
	return nil
}

// copy puts v where SQLite reads it, until the statement is closed.
func (s *statement) copy(v string) (uintptr, int32, error) {
	if len(v) > math.MaxInt32 {
		return 0, 0, errors.New("string or blob too big")
	}
	p, err := libc.CString(v)
	if err != nil {
		return 0, 0, err
	}
	s.mem = append(s.mem, p)
	return p, int32(len(v)), nil // #nosec G115 -- checked above
}

func (s *statement) close() {
	if s.stmt != 0 {
		sqlite3.Xsqlite3_finalize(s.c.tls, s.stmt)
		s.stmt = 0
	}
	for _, p := range s.mem {
		libc.Xfree(s.c.tls, p)
	}
	s.mem = nil
}

// step moves to the next row, and reports whether there is one.
func (s *statement) step() (bool, error) {
	if s.stmt == 0 {
		return false, nil
	}
	switch sqlite3.Xsqlite3_step(s.c.tls, s.stmt) {
	case sqlite3.SQLITE_ROW:
		return true, nil
	case sqlite3.SQLITE_DONE:
		return false, nil
	default:
		return false, s.c.lastError()
	}
}

// columns are the names of the result's columns.
func (s *statement) columns() []string {
	names := []string{}
	if s.stmt == 0 {
		return names
	}
	for i := range sqlite3.Xsqlite3_column_count(s.c.tls, s.stmt) {
		names = append(names, libc.GoString(sqlite3.Xsqlite3_column_name(s.c.tls, s.stmt, i)))
	}
	return names
}

// value is column i of the current row, as SQLite stores it.
func (s *statement) value(i int32) any {
	tls := s.c.tls
	bytes := func(p uintptr) []byte {
		n := int(sqlite3.Xsqlite3_column_bytes(tls, s.stmt, i))
		out := make([]byte, n)
		if p != 0 && n > 0 {
			copy(out, libc.GoBytes(p, n))
		}
		return out
	}
	switch sqlite3.Xsqlite3_column_type(tls, s.stmt, i) {
	case sqlite3.SQLITE_INTEGER:
		return sqlite3.Xsqlite3_column_int64(tls, s.stmt, i)
	case sqlite3.SQLITE_FLOAT:
		return sqlite3.Xsqlite3_column_double(tls, s.stmt, i)
	case sqlite3.SQLITE_TEXT:
		return string(bytes(sqlite3.Xsqlite3_column_text(tls, s.stmt, i)))
	case sqlite3.SQLITE_BLOB:
		return bytes(sqlite3.Xsqlite3_column_blob(tls, s.stmt, i))
	default:
		return nil
	}
}

// query runs the statement and returns its columns and every row.
func (c *conn) query(text string, args []any) ([]string, [][]any, error) {
	s, err := c.prepare(text, args)
	if err != nil {
		return nil, nil, err
	}
	defer s.close()
	columns, rows := s.columns(), [][]any{}
	for {
		more, err := s.step()
		if err != nil {
			return nil, nil, err
		}
		if !more {
			return columns, rows, nil
		}
		row := make([]any, len(columns))
		for i := range row {
			row[i] = s.value(int32(i)) // #nosec G115 -- a column index
		}
		rows = append(rows, row)
	}
}

// execute runs a statement that returns no rows, and returns SQLite's count of
// changed rows and the last inserted rowid of this connection.
func (c *conn) execute(text string, args []any) (affected, lastID int64, err error) {
	s, err := c.prepare(text, args)
	if err != nil {
		return 0, 0, err
	}
	defer s.close()
	more, err := s.step()
	if err != nil {
		return 0, 0, err
	}
	if more {
		return 0, 0, errors.New("Execute returned results - did you mean to call query?")
	}
	return int64(sqlite3.Xsqlite3_changes(c.tls, c.db)), sqlite3.Xsqlite3_last_insert_rowid(c.tls, c.db), nil
}
