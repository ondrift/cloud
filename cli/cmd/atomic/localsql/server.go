// Package localsql is the SQL database of a local run: real SQLite files on
// this computer, answering the routes a slice answers, in its shapes. The other
// local stores live inside the SDK, in the function's own process; the SDK
// sends SQL here when DRIFT_SQL_URL names this server.
package localsql

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxStatementBytes is the longest statement a slice takes.
	maxStatementBytes = 64 * 1024
	// maxBodyBytes bounds a request: a statement and its arguments.
	maxBodyBytes = 32 << 20
	// idleTimeout is how long a slice keeps a transaction that runs nothing.
	idleTimeout = 30 * time.Second
)

// validName is the slice's rule for a database name. It admits no dot and no
// separator, so a name never leaves the folder.
var validName = regexp.MustCompile(`^[a-z0-9]([a-z0-9_-]{0,62}[a-z0-9])?$`)

// Server answers /sql/* for the declared databases.
type Server struct {
	url  string
	http *http.Server
	// dbs holds the one shared connection of each declared database. It is not
	// written after Start.
	dbs   map[string]*conn
	paths map[string]string
	stop  chan struct{}

	// mu guards txs and idle. It is never held while a statement runs.
	mu   sync.Mutex
	txs  map[string]*transaction
	idle time.Duration
}

// transaction is an open BEGIN on a connection of its own.
type transaction struct {
	conn    *conn // nil once committed or rolled back; guarded by busy
	db      string
	busy    sync.Mutex
	touched time.Time
}

// Start makes each database as dir/<name>.db, fills it, and serves them on a
// loopback port. A file that fails to apply is an error naming it.
func Start(dir string, databases []Database) (*Server, error) {
	s := &Server{
		dbs: map[string]*conn{}, paths: map[string]string{}, txs: map[string]*transaction{},
		stop: make(chan struct{}), idle: idleTimeout,
	}
	for _, db := range databases {
		if !validName.MatchString(db.Name) {
			s.Close()
			return nil, fmt.Errorf("invalid sql database name %q", db.Name)
		}
		s.paths[db.Name] = filepath.Join(dir, db.Name+".db")
		c, err := open(s.paths[db.Name])
		if err != nil {
			s.Close()
			return nil, err
		}
		s.dbs[db.Name] = c
		if err := load(c, db); err != nil {
			s.Close()
			return nil, fmt.Errorf("sql %q: %w", db.Name, err)
		}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Close()
		return nil, err
	}
	s.url = "http://" + listener.Addr().String()
	server := &http.Server{Handler: s.handler(listener.Addr().String()), ReadHeaderTimeout: 10 * time.Second}
	s.http = server
	// Not s.http: Close may run before this goroutine does.
	go func() { _ = server.Serve(listener) }()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
				s.sweep()
			}
		}
	}()
	return s, nil
}

// URL is what DRIFT_SQL_URL is set to.
func (s *Server) URL() string { return s.url }

// RollbackAll ends every open transaction, as a slice does when the process
// that began one is gone.
func (s *Server) RollbackAll() {
	s.mu.Lock()
	open := s.txs
	s.txs = map[string]*transaction{}
	s.mu.Unlock()
	for _, tx := range open {
		tx.busy.Lock()
		tx.end("ROLLBACK;")
		tx.busy.Unlock()
	}
}

// Close stops the server and closes every database.
func (s *Server) Close() {
	if s.http != nil {
		_ = s.http.Close()
		close(s.stop)
		s.http = nil
	}
	s.RollbackAll()
	for _, c := range s.dbs {
		c.mu.Lock()
		c.close()
		c.mu.Unlock()
	}
}

// end finishes the transaction with how and closes its connection. The caller
// holds busy.
func (t *transaction) end(how string) error {
	if t.conn == nil {
		return nil
	}
	err := t.conn.script(how)
	t.conn.close()
	t.conn = nil
	return err
}

// sweep rolls back every transaction idle past the timeout. One running a
// statement is not idle.
func (s *Server) sweep() {
	s.mu.Lock()
	var over []*transaction
	for token, tx := range s.txs {
		if !tx.busy.TryLock() {
			continue
		}
		if time.Since(tx.touched) > s.idle {
			delete(s.txs, token)
			over = append(over, tx)
			continue
		}
		tx.busy.Unlock()
	}
	s.mu.Unlock()
	for _, tx := range over {
		_ = tx.end("ROLLBACK;")
		tx.busy.Unlock()
	}
}

// ─── HTTP ───────────────────────────────────────────────────────────

type request struct {
	DB   string `json:"db"`
	SQL  string `json:"sql"`
	Args []any  `json:"args"`
	Tx   string `json:"tx"`
}

// answer is a status and a body; a nil body is a 204.
type answer struct {
	status int
	body   any
}

func ok(body any) answer { return answer{http.StatusOK, body} }

func refuse(status int, message string) answer {
	return answer{status, map[string]string{"error": message}}
}

func badRequest(err error) answer { return refuse(http.StatusBadRequest, err.Error()) }

var noContent = answer{status: http.StatusNoContent}

// handler answers only a request addressed to this server by its own address
// and carrying JSON, which a web page on this computer cannot send.
func (s *Server) handler(address string) http.Handler {
	routes := map[string]func(request) answer{
		"/sql/query":    s.query,
		"/sql/execute":  s.execute,
		"/sql/begin":    s.begin,
		"/sql/commit":   s.commit,
		"/sql/rollback": s.rollback,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, known := routes[r.URL.Path]
		var a answer
		switch {
		case r.Host != address || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
			a = refuse(http.StatusForbidden, "this database answers only the function of this run")
		case !known || r.Method != http.MethodPost:
			a = refuse(http.StatusNotFound, "not found")
		default:
			var req request
			decoder := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
			decoder.UseNumber()
			if err := decoder.Decode(&req); err != nil {
				a = refuse(http.StatusBadRequest, "invalid JSON")
			} else {
				a = route(req)
			}
		}
		if a.body == nil {
			w.WriteHeader(a.status)
			return
		}
		raw, err := json.Marshal(a.body)
		if err != nil {
			raw, a.status = []byte(`{"error":"the reply could not be written"}`), http.StatusInternalServerError
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = w.Write(raw)
	})
}

// check refuses what a slice refuses before it looks at the statement.
func check(req request) (answer, bool) {
	if !validName.MatchString(req.DB) {
		return refuse(http.StatusBadRequest, "invalid db name"), false
	}
	if len(req.SQL) > maxStatementBytes {
		return refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("an SQL statement can be at most %d KiB", maxStatementBytes/1024)), false
	}
	return answer{}, true
}

// tooMany is a slice's refusal of a database past the number it declares.
func (s *Server) tooMany() answer {
	noun := "SQL databases"
	if len(s.dbs) == 1 {
		noun = "SQL database"
	}
	return refuse(http.StatusTooManyRequests, fmt.Sprintf("this slice allows %d %s and holds %d", len(s.dbs), noun, len(s.dbs)))
}

// with runs f on the transaction req names.
func (s *Server) with(req request, f func(*conn) answer) answer {
	s.mu.Lock()
	tx := s.txs[req.Tx]
	s.mu.Unlock()
	if tx == nil {
		return refuse(http.StatusBadRequest, "unknown transaction token")
	}
	tx.busy.Lock()
	defer tx.busy.Unlock()
	if tx.db != req.DB {
		return refuse(http.StatusBadRequest, "transaction is bound to a different db")
	}
	if tx.conn == nil {
		return refuse(http.StatusBadRequest, "unknown transaction token")
	}
	defer func() { tx.touched = time.Now() }()
	return f(tx.conn)
}

func (s *Server) query(req request) answer {
	if a, fine := check(req); !fine {
		return a
	}
	args, err := bindable(req.Args)
	if err != nil {
		return badRequest(err)
	}
	run := func(c *conn) answer {
		columns, rows, err := c.query(req.SQL, args)
		if err != nil {
			return badRequest(err)
		}
		for _, row := range rows {
			for i := range row {
				row[i] = wire(row[i])
			}
		}
		return ok(map[string]any{"columns": columns, "rows": rows})
	}
	if req.Tx != "" {
		return s.with(req, run)
	}
	shared := s.dbs[req.DB]
	if shared == nil {
		return refuse(http.StatusNotFound, fmt.Sprintf("no such database %q", req.DB))
	}
	if shared.mu.TryLock() {
		defer shared.mu.Unlock()
		return run(shared)
	}
	// A write can hold the shared connection while it waits for the write lock,
	// and a read needs no lock.
	own, err := open(s.paths[req.DB])
	if err != nil {
		return badRequest(err)
	}
	defer own.close()
	return run(own)
}

func (s *Server) execute(req request) answer {
	if a, fine := check(req); !fine {
		return a
	}
	args, err := bindable(req.Args)
	if err != nil {
		return badRequest(err)
	}
	run := func(c *conn) answer {
		affected, lastID, err := c.execute(req.SQL, args)
		if err != nil {
			return badRequest(err)
		}
		return ok(map[string]int64{"rows_affected": affected, "last_insert_id": lastID})
	}
	if req.Tx != "" {
		return s.with(req, run)
	}
	shared := s.dbs[req.DB]
	if shared == nil {
		return s.tooMany()
	}
	shared.mu.Lock()
	defer shared.mu.Unlock()
	return run(shared)
}

func (s *Server) begin(req request) answer {
	if a, fine := check(req); !fine {
		return a
	}
	if s.dbs[req.DB] == nil {
		return s.tooMany()
	}
	c, err := open(s.paths[req.DB])
	if err != nil {
		return badRequest(err)
	}
	if err := c.script("BEGIN;"); err != nil {
		c.close()
		return badRequest(err)
	}
	var random [16]byte
	_, _ = rand.Read(random[:]) // never fails
	token := hex.EncodeToString(random[:])
	s.mu.Lock()
	s.txs[token] = &transaction{conn: c, db: req.DB, touched: time.Now()}
	s.mu.Unlock()
	return ok(map[string]string{"tx": token})
}

// finish takes the transaction out of the table and ends it, once the
// statement it is running has finished.
func (s *Server) finish(token, how string) (found bool, err error) {
	s.mu.Lock()
	tx := s.txs[token]
	delete(s.txs, token)
	s.mu.Unlock()
	if tx == nil {
		return false, nil
	}
	tx.busy.Lock()
	defer tx.busy.Unlock()
	return true, tx.end(how)
}

func (s *Server) commit(req request) answer {
	found, err := s.finish(req.Tx, "COMMIT;")
	switch {
	case !found:
		return refuse(http.StatusBadRequest, "sql: unknown transaction token")
	case err != nil:
		return badRequest(err)
	}
	return noContent
}

// rollback of a transaction that is gone is already what was asked for.
func (s *Server) rollback(req request) answer {
	if _, err := s.finish(req.Tx, "ROLLBACK;"); err != nil {
		return badRequest(err)
	}
	return noContent
}

// ─── values ─────────────────────────────────────────────────────────

// bytesTag is the one key of the object binary travels as, in both directions.
const bytesTag = "$bytes"

// bindable turns the arguments of a request into what SQLite binds: a boolean
// is 0 or 1, a {"$bytes": …} a blob, and any other object or array its JSON
// text.
func bindable(args []any) ([]any, error) {
	out := make([]any, len(args))
	for i, arg := range args {
		switch v := arg.(type) {
		case nil, string:
			out[i] = v
		case bool:
			out[i] = int64(0)
			if v {
				out[i] = int64(1)
			}
		case json.Number:
			if n, err := strconv.ParseInt(string(v), 10, 64); err == nil {
				out[i] = n
			} else if f, err := v.Float64(); err == nil {
				out[i] = f
			}
		default:
			if m, isMap := v.(map[string]any); isMap && len(m) == 1 {
				if tagged, is := m[bytesTag]; is {
					raw, fine := decodeBytes(tagged)
					if !fine {
						return nil, fmt.Errorf("args[%d] (bound to ?%d): a {%q: ...} value must be a "+
							"string of standard base64 with padding", i, i+1, bytesTag)
					}
					out[i] = raw
					continue
				}
			}
			var text bytes.Buffer
			encoder := json.NewEncoder(&text)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(v); err != nil {
				return nil, err
			}
			out[i] = strings.TrimSuffix(text.String(), "\n")
		}
	}
	return out, nil
}

// decodeBytes reads standard base64 with its padding and nothing else.
func decodeBytes(v any) ([]byte, bool) {
	s, ok := v.(string)
	if !ok || strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	return raw, err == nil
}

// wire is a column value as a slice writes it: a real keeps its decimal point,
// so it does not read back as an integer, and a blob is tagged.
func wire(v any) any {
	switch v := v.(type) {
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil
		}
		text := strconv.FormatFloat(v, 'g', -1, 64)
		if !strings.ContainsAny(text, ".e") {
			text += ".0"
		}
		return json.RawMessage(text)
	case []byte:
		return map[string]string{bytesTag: base64.StdEncoding.EncodeToString(v)}
	default:
		return v
	}
}
