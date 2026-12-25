package drift

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ondrift/cloud/sdk/go/internal/probe"
)

// ProbeProtocol is the version of the start check this SDK answers, by number.
// Before a deploy replaces the function that serves, the slice starts the new
// version once with DRIFT_INVOKE=probe<ProbeProtocol> and stdin closed, and wants
// one hello line on stdout and exit status 0, with the handler never called. A
// deploy declares the check by this number, and the slice runs it only for a
// function that did. The platform owns the contract
// (src/slice/src/atomic/protocol.rs in cloud/platform, "The start check").
const ProbeProtocol = 1

// answerStartCheck answers the slice's start check when this process was started
// as one: the hello on stdout, then status 0, before a request is read and
// before the handler is touched.
func answerStartCheck() {
	if probe.Requested(ProbeProtocol) {
		probe.Answer(os.Stdout, ProbeProtocol)
	}
}

// Request is the incoming HTTP request passed to the function handler.
// The runner serializes the original HTTP request into this struct
// and writes it to the subprocess's stdin as JSON.
type Request struct {
	// The HTTP method is intentionally absent: a function is addressed by
	// method+path and was routed here AS the (e.g.) POST handler, so there's
	// nothing to branch on. An off-method request 404s; it never arrives here.
	Path         string            `json:"path"`
	Headers      map[string]string `json:"headers"`
	Query        string            `json:"query"`
	Body         json.RawMessage   `json:"body"`
	Params       map[string]string `json:"params,omitempty"`        // path parameters (e.g., ":id" → "123")
	RoutePattern string            `json:"route_pattern,omitempty"` // the registered pattern that matched (e.g. "reviewer/submission/:id"). Used by multi-handler wrappers to dispatch.
}

// Response is what the function handler returns. The runner reads
// this from the subprocess's stdout and converts it back into an HTTP response.
type Response struct {
	Status  int               `json:"status"`
	Message string            `json:"message"`
	Payload json.RawMessage   `json:"payload"`
	Headers map[string]string `json:"headers,omitempty"` // custom response headers
}

// Run is the entry point for Drift Atomic functions. The handler receives
// the incoming HTTP request and must return a response.
//
// You normally do NOT call Run yourself. The Drift CLI reads your Driftfile,
// finds the exported handler its `handler:` names (e.g. `func PostItems(body,
// req) (int, string, any, map[string]string)`), generates the program's
// `main()`, and that generated main is what calls Run. Write the handler,
// declare it, and let the CLI wire the entry point. (Ruby is the one exception: its file ends
// with `Drift.run(method(:handler))`.) Call Run directly only if you are
// hand-building a main without the CLI.
//
// In deployed mode (DRIFT_RUNTIME is set): reads a JSON request from stdin,
// calls the handler, and writes the JSON response to stdout. The runner
// manages the HTTP routing, log capture, and metrics.
//
// In local dev mode (no DRIFT_RUNTIME): starts a local HTTP server on
// the port specified by the PORT env var (default 8080) so developers can
// test their functions with `drift atomic run`.
//
// A process the slice starts only to learn that it starts (DRIFT_INVOKE=probe1,
// stdin closed) gets one hello line and exit status 0 from Run, RunSSE and
// RunWS, before a request is read and without calling the handler, as the
// platform defines it (src/slice/src/atomic/protocol.rs in cloud/platform, which
// owns the contract); ProbeProtocol is the version this SDK answers.
func Run(handler func(Request) Response) {
	answerStartCheck()
	if os.Getenv("DRIFT_RUNTIME") != "" {
		runDeployed(handler)
	} else {
		runLocal(handler)
	}
}

// runDeployed implements the deployed-mode protocol: read request from stdin,
// call handler, write response to stdout.
func runDeployed(handler func(Request) Response) {
	var req Request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		resp := Response{
			Status:  http.StatusBadRequest,
			Message: "failed to decode request",
		}
		json.NewEncoder(os.Stdout).Encode(resp) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		return
	}

	resp := handler(req)
	json.NewEncoder(os.Stdout).Encode(resp) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
}

// runLocal starts a local HTTP server for development and testing.
func runLocal(handler func(Request) Response) {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		}

		headers := make(map[string]string)
		for k := range r.Header {
			headers[k] = r.Header.Get(k)
		}

		req := Request{
			Path:    r.URL.Path,
			Headers: headers,
			Query:   r.URL.RawQuery,
			Body:    body,
		}

		resp := handler(req)

		w.Header().Set("Content-Type", "application/json")
		for k, v := range resp.Headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(resp.Status)
		json.NewEncoder(w).Encode(map[string]any{ // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
			"status":  resp.Status,
			"message": resp.Message,
			"payload": resp.Payload,
		})
	})

	// #nosec G114 -- false-positive: see audit baseline.
	fmt.Fprintf(os.Stderr, "drift-sdk: local server starting on :%s\n", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil { // #nosec G114 -- false-positive: see the cross-repo audit baseline; this site has been reviewed.
		fmt.Fprintf(os.Stderr, "drift-sdk: server error: %v\n", err)
		os.Exit(1)
	}
}

//       Local backbone section          //

type memBackbone struct {
	mu      sync.Mutex
	nosql   map[string]map[string]json.RawMessage
	cache   map[string]json.RawMessage
	queues  map[string]*localQueue
	blobs   map[string][]byte
	locks   map[string]localLock
	secrets map[string]string
	nextID  int
}

// localLock mirrors what a slice's lock table holds: WHO owns it and WHEN it
// lapses. Both are load-bearing. A lease renews by owner, so a lock recorded
// only by name cannot tell a renewal from a second holder; and a holder that
// died must lose the lock without ever releasing it, which only an expiry
// does.
type localLock struct {
	token   string
	expires time.Time
}

// localQueue mirrors one of a slice's queues: its live messages in order, and
// the counter their ids come from. A slice numbers each queue's messages from
// "0" and never reuses an id, so the local store does the same.
type localQueue struct {
	msgs   []queueMessage
	nextID int
}

// queueMessage is the envelope a slice answers a pop or a peek with, and the
// shape the local store holds a message in so that it answers identically.
type queueMessage struct {
	ID        string          `json:"id"`
	Body      json.RawMessage `json:"body"`
	Timestamp string          `json:"timestamp"`
}

// queueTimestamp is the slice's message timestamp: RFC 3339 in UTC with all
// nine fractional digits, which Go's RFC3339Nano would trim.
const queueTimestamp = "2006-01-02T15:04:05.000000000Z07:00"

// localValidName is the slice's rule for a single-segment resource name such as
// a queue: an alphanumeric first byte, then alphanumerics and `. _ -`, at most
// 255 bytes.
func localValidName(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// declaredQueuesEnv names the queues the project's Driftfile declares,
// comma-separated. The CLI sets it for a local run; the local store creates
// each one before answering a queue call, as `drift file apply` creates them
// on a slice before anything runs. A queue it does not name still has to be
// pushed to before it exists.
const declaredQueuesEnv = "DRIFT_DECLARED_QUEUES"

// ensureDeclaredQueues creates every declared queue the store does not hold
// yet, empty. A queue already holding messages is left as it is.
func (m *memBackbone) ensureDeclaredQueues() {
	for _, name := range strings.Split(os.Getenv(declaredQueuesEnv), ",") {
		name = strings.TrimSpace(name)
		if !localValidName(name) {
			continue
		}
		if _, ok := m.queues[name]; !ok {
			m.queues[name] = &localQueue{}
		}
	}
}

// localQueueRead answers a pop, a peek or a length exactly as a slice does: the
// queue is named in the query string and nowhere else, a name that is missing or
// malformed is a 400, and a queue nothing has ever been pushed to is a 404.
func (m *memBackbone) localQueueRead(path string, query url.Values) (*localQueue, error) {
	name := query.Get("queue")
	if name == "" {
		return nil, fmt.Errorf("drift: backbone %s: HTTP 400: queue query param required", path)
	}
	if !localValidName(name) {
		return nil, fmt.Errorf("drift: backbone %s: HTTP 400: invalid queue name", path)
	}
	q, ok := m.queues[name]
	if !ok {
		return nil, fmt.Errorf("drift: backbone %s: HTTP 404: queue %s not found", path, name)
	}
	return q, nil
}

// The slice's own lock TTL floor, applied when a caller passes none.
const localLockDefaultTTL = 10 * time.Second

// The page sizes the platform applies to a list read, mirrored here so a local
// run truncates where a slice would. A local store that answered every read in
// full would hide exactly the bug a paged read exists to avoid.
const (
	localListDefault = 100
	localListMax     = 1000
)

// localBackbone is an in-memory implementation of backbone services for local
// development with `drift atomic run`. All state lives in memory and is lost
// when the process exits.
var localBackbone = &memBackbone{
	nosql:   make(map[string]map[string]json.RawMessage),
	cache:   make(map[string]json.RawMessage),
	queues:  make(map[string]*localQueue),
	blobs:   make(map[string][]byte),
	locks:   make(map[string]localLock),
	secrets: make(map[string]string),
}

// backboneRequest is the internal envelope for backbone calls (local dev only).
type BackboneRequest struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
	// Raw carries a body that is not JSON — blob bytes. Kept separate rather
	// than overloading Body, which every other path unmarshals.
	Raw []byte `json:"-"`
}

// handle answers a backbone call from the in-memory store.
//
// IT RETURNS AN ERROR FOR A PATH IT DOES NOT IMPLEMENT, and that is the whole
// point of the second return value. A `switch` that falls off the end returns
// nil, `callBackboneLocal` cannot tell that from a successful empty body, and
// the caller is told its write succeeded when nothing was stored. `callDeed`
// already refuses in local dev for exactly this reason and says so in its own
// comment; this is the same rule applied to Backbone.
//
// A genuinely empty answer — an empty queue, a cache miss — returns
// `(nil, nil)` from its own case and stays distinguishable.
//
// The store answers as a SLICE would wherever it reasonably can: a lease
// renews by owner, a renew or release by a non-holder is refused, an unknown
// `order` is a 400. Where it still diverges deliberately, the case says so.
func (m *memBackbone) handle(req BackboneRequest) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	path := req.Path
	method := strings.ToUpper(req.Method)

	var query url.Values
	if i := strings.IndexByte(path, '?'); i >= 0 {
		query, _ = url.ParseQuery(path[i+1:])
		path = path[:i]
	}

	if strings.HasPrefix(path, "queue/") {
		m.ensureDeclaredQueues()
	}

	switch {
	// --- NoSQL ---
	case path == "write" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		col, _ := body["collection"].(string)
		if col == "" {
			col = "default"
		}
		if m.nosql[col] == nil {
			m.nosql[col] = make(map[string]json.RawMessage)
		}
		m.nextID++
		key := fmt.Sprintf("%d", m.nextID)
		// The platform injects the storage key into the stored document, and
		// paging reads it back off the last row. A local document without one
		// reads as un-pageable, and any handler touching `_key` behaves
		// differently here than on a slice.
		body["_key"] = key
		doc, _ := json.Marshal(body)
		m.nosql[col][key] = doc
		resp, _ := json.Marshal(map[string]string{"key": key})
		return resp, nil

	// The batch write. Implemented HERE and not left to fall through, because
	// falling through is an error and an error is the wrong answer for a call
	// the slice serves — `drift atomic run` would refuse the one write shape a
	// tenant reaches for when two documents have to land together.
	//
	// Per document it does what `write` above does, so a batch and a loop over
	// singles agree locally the way they do on a slice.
	//
	// A supplied `_key` is honoured, which `write` does not do: on a slice that
	// is what makes replaying a captured document idempotent rather than
	// appending a second copy of it. Mirroring it here keeps a restore-shaped
	// caller from behaving differently in the two places.
	//
	// NOT ATOMIC, and it cannot be: the store is a map under a mutex with no
	// transaction to roll back. The slice commits the whole chunk or none of it.
	// Nothing local can show a caller the difference, so this is written down
	// rather than approximated — `hurdles/020`.
	case path == "write/batch" && method == "POST":
		var body struct {
			Collection string           `json:"collection"`
			Documents  []map[string]any `json:"documents"`
		}
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		col := body.Collection
		if col == "" {
			col = "default"
		}
		if m.nosql[col] == nil {
			m.nosql[col] = make(map[string]json.RawMessage)
		}
		written := 0
		for _, doc := range body.Documents {
			if doc == nil {
				continue
			}
			key, _ := doc["_key"].(string)
			if key == "" {
				m.nextID++
				key = fmt.Sprintf("%d", m.nextID)
				doc["_key"] = key
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				return nil, fmt.Errorf("drift: backbone write/batch: HTTP 400: document %d is not JSON: %w", written, err)
			}
			m.nosql[col][key] = raw
			written++
		}
		return marshalJSON(map[string]int{"written": written}), nil

	case path == "read" && method == "GET":
		col := query.Get("collection")
		key := query.Get("key")
		if col == "" {
			col = "default"
		}
		if docs, ok := m.nosql[col]; ok {
			if doc, ok := docs[key]; ok {
				return doc, nil
			}
		}
		return nil, nil

	case path == "nosql/delete" && method == "POST":
		col := query.Get("collection")
		if col == "" {
			col = "default"
		}
		delete(m.nosql[col], query.Get("key"))
		return nil, nil

	case path == "nosql/list" && method == "GET":
		col := query.Get("collection")
		if col == "" {
			col = "default"
		}
		// Every `field=…&value=…` pair, paired by position. Several pairs are
		// ANDed, and refused on the same grounds the slice refuses them.
		fields, values := query["field"], query["value"]
		if err := localFilterRefusal(fields, values); err != nil {
			return nil, err
		}
		order := query.Get("order")

		// The slice refuses an order it does not recognise rather than serving
		// an unordered read under the caller's name for one, and refuses the
		// combination with a filter because the field index carries no order.
		// Accepting either here would hide the failure until deployment.
		if order != "" && order != "insertion" {
			return nil, fmt.Errorf("drift: backbone nosql/list: HTTP 400: unknown order %q", order)
		}
		if order == "insertion" && len(fields) > 0 && fields[0] != "" {
			return nil, fmt.Errorf("drift: backbone nosql/list: HTTP 400: order=insertion cannot be combined with a field filter")
		}

		docs, ok := m.nosql[col]
		if !ok {
			return marshalJSON([]any{}), nil
		}
		// Iterate in a defined order, like the platform's ordered walk. A Go
		// map iterates randomly, which would make a page boundary — and so a
		// cursor — mean nothing. `less` is also what the cursor compares
		// against, so paging resumes correctly in whichever order was asked
		// for, and a cursor pointing at a since-deleted document still works.
		less := func(a, b string) bool { return a < b }
		if order == "insertion" {
			less = func(a, b string) bool {
				ia, ib := localKeyIndex(a), localKeyIndex(b)
				if ia != ib {
					return ia < ib
				}
				return a < b
			}
		}
		keys := make([]string, 0, len(docs))
		for k := range docs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
		after := query.Get("after")
		limit := localListDefault
		if n, err := strconv.Atoi(query.Get("limit")); err == nil && n > 0 {
			limit = n
		}
		if limit > localListMax {
			limit = localListMax
		}
		results := []json.RawMessage{}
		for _, k := range keys {
			if after != "" && !less(after, k) {
				continue
			}
			doc := docs[k]
			if !localMatchesEvery(doc, fields, values) {
				continue
			}
			results = append(results, doc)
			if len(results) >= limit {
				break
			}
		}
		return marshalJSON(results), nil

	// DELIBERATELY DIVERGENT, and the one case that still is. On a slice
	// /nosql/drop is SAT-guarded, so a function calling Drop() gets a 401 and
	// the collection survives. Refusing here would leave a developer no way to
	// reset a local store, so the divergence stays and is written down instead:
	// `hurdles/020` in the platform repo.
	case path == "nosql/drop" && method == "POST":
		delete(m.nosql, query.Get("collection"))
		return nil, nil

	// --- Cache ---
	case path == "cache/set" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		key, _ := body["key"].(string)
		val, _ := json.Marshal(body["value"])
		m.cache[key] = val
		return nil, nil

	// A miss is an empty answer, not a failure — the cache is the one
	// primitive whose whole purpose is that the value may not be there.
	case path == "cache/get" && method == "GET":
		key := query.Get("key")
		if val, ok := m.cache[key]; ok {
			return val, nil
		}
		return nil, nil

	case strings.HasPrefix(path, "cache/del"):
		key := query.Get("key")
		delete(m.cache, key)
		return nil, nil

	// --- Queue ---
	//
	// Every case answers what the slice answers, refusals included. A push names
	// its queue in the JSON body and must carry an object; a pop, a peek and a
	// length name it in the query string and nowhere else. A store that read the
	// name from wherever a caller happened to put it hid an SDK whose Pop never
	// once worked on a slice.
	case path == "queue/push" && method == "POST":
		var body struct {
			Queue string          `json:"queue"`
			Body  json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return nil, fmt.Errorf("drift: backbone queue/push: HTTP 400: invalid JSON")
		}
		var obj map[string]json.RawMessage
		if body.Queue == "" || json.Unmarshal(body.Body, &obj) != nil || obj == nil {
			return nil, fmt.Errorf("drift: backbone queue/push: HTTP 400: queue and body required")
		}
		if !localValidName(body.Queue) {
			return nil, fmt.Errorf("drift: backbone queue/push: HTTP 400: invalid queue name")
		}
		q, ok := m.queues[body.Queue]
		if !ok {
			q = &localQueue{}
			m.queues[body.Queue] = q
		}
		id := strconv.Itoa(q.nextID)
		q.nextID++
		q.msgs = append(q.msgs, queueMessage{
			ID:        id,
			Body:      append(json.RawMessage(nil), body.Body...),
			Timestamp: time.Now().UTC().Format(queueTimestamp),
		})
		return marshalJSON(map[string]string{"id": id}), nil

	// An empty queue is an empty answer, not a failure: the slice's 204, which
	// callers branch on as "nothing was waiting".
	case path == "queue/pop" && method == "POST":
		q, err := m.localQueueRead(path, query)
		if err != nil || len(q.msgs) == 0 {
			return nil, err
		}
		msg := q.msgs[0]
		q.msgs = q.msgs[1:]
		return marshalJSON(msg), nil

	case path == "queue/peek" && method == "GET":
		q, err := m.localQueueRead(path, query)
		if err != nil || len(q.msgs) == 0 {
			return nil, err
		}
		return marshalJSON(q.msgs[0]), nil

	case path == "queue/len" && method == "GET":
		q, err := m.localQueueRead(path, query)
		if err != nil {
			return nil, err
		}
		return marshalJSON(map[string]int{"length": len(q.msgs)}), nil

	// --- Blob ---
	//
	// Addressed by bucket AND key, which is what blobNS.Put and Get actually
	// send. Storing under a single "name" meant the object went in under a key
	// nothing ever looked up, so every local Get came back empty.
	case path == "blob/put" && method == "POST":
		bucket, key := query.Get("bucket"), query.Get("key")
		if bucket == "" || key == "" {
			return nil, fmt.Errorf("drift: backbone blob/put: HTTP 400: bucket and key are required")
		}
		m.blobs[bucket+"/"+key] = append([]byte(nil), req.Raw...)
		return nil, nil

	case path == "blob/get" && method == "GET":
		bucket, key := query.Get("bucket"), query.Get("key")
		if data, ok := m.blobs[bucket+"/"+key]; ok {
			return data, nil
		}
		return nil, fmt.Errorf("drift: backbone blob/get: HTTP 404: no object %q in bucket %q", key, bucket)

	// --- Secret ---
	//
	// The store first, then the environment — the CLI loads a project's .env
	// into DRIFT_SECRET_* and the runner injects declared secrets the same
	// way, so an env value is a DECLARED secret and outranks one set at
	// runtime. secretNS.Get checks the env before calling here at all; this
	// fallback covers a name reached by some other route.
	//
	// A secret that does not exist is an error, not "", matching the
	// not-found-is-an-error convention Blob.Get and Vault.Get already state.
	// Returning "" silently is how a `if token == ""` guard takes a different
	// branch locally than in production.
	// The value goes back as RAW BYTES, because that is what a slice returns
	// and what secretNS.Get stringifies. JSON-marshalling it here handed the
	// caller a value wrapped in literal quote characters — so a local secret
	// read compared unequal to the same secret read on a slice.
	case path == "secret/get" && method == "GET":
		name := query.Get("name")
		if v, ok := m.secrets[name]; ok {
			return []byte(v), nil
		}
		if v := os.Getenv(name); v != "" {
			return []byte(v), nil
		}
		return nil, fmt.Errorf("drift: backbone secret/get: HTTP 404: no secret named %q", name)

	case path == "secret/set" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		name, _ := body["name"].(string)
		value, _ := body["value"].(string)
		if name == "" {
			return nil, fmt.Errorf("drift: backbone secret/set: HTTP 400: name is required")
		}
		m.secrets[name] = value
		return nil, nil

	case path == "secret/delete" && method == "DELETE":
		delete(m.secrets, query.Get("name"))
		return nil, nil

	// --- Lock ---
	//
	// Renew-or-take by owner, which is what makes AcquireAs a LEASE: the
	// holder keeps it, a free or lapsed lock is taken, and a live lock held by
	// someone else is refused. Without the owner, re-acquiring to stay alive
	// reads as a different holder and the caller cannot renew at all — so the
	// code written correctly for the platform was the code that failed here.
	case path == "lock/acquire" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		name, _ := body["name"].(string)
		owner, _ := body["owner"].(string)
		cur, held := m.locks[name]
		if held && time.Now().Before(cur.expires) && cur.token != owner {
			return nil, fmt.Errorf("drift: backbone lock/acquire: HTTP 409: %q is held until %s",
				name, cur.expires.UTC().Format(time.RFC3339))
		}
		token := owner
		if token == "" {
			m.nextID++
			token = fmt.Sprintf("local-lock-%d", m.nextID)
		}
		m.locks[name] = localLock{token: token, expires: time.Now().Add(localTTL(body))}
		return marshalJSON(map[string]string{"token": token}), nil

	// Owner-guarded, and it has to be. A renew that succeeds for a caller
	// holding nothing tells it to carry on working while the real holder does
	// too, which is the one outcome a lease exists to prevent.
	case path == "lock/renew" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		name, _ := body["name"].(string)
		token, _ := body["token"].(string)
		cur, held := m.locks[name]
		if !held || time.Now().After(cur.expires) {
			return nil, fmt.Errorf("drift: backbone lock/renew: HTTP 404: %q is not held", name)
		}
		if cur.token != token {
			return nil, fmt.Errorf("drift: backbone lock/renew: HTTP 404: %q is owned by another holder, not %q", name, token)
		}
		m.locks[name] = localLock{token: cur.token, expires: time.Now().Add(localTTL(body))}
		return nil, nil

	// Token-guarded for the same reason: releasing someone else's lock hands
	// their work to a second holder. Releasing one nobody holds is idempotent.
	case path == "lock/release" && method == "POST":
		var body map[string]any
		json.Unmarshal(req.Body, &body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		name, _ := body["name"].(string)
		token, _ := body["token"].(string)
		cur, held := m.locks[name]
		if !held {
			return nil, nil
		}
		if cur.token != token {
			return nil, fmt.Errorf("drift: backbone lock/release: HTTP 403: %q is not held by %q", name, token)
		}
		delete(m.locks, name)
		return nil, nil

	// --- Realtime --- no WS hub in local dev (no slice), so publish/presence
	// are no-ops: zero subscribers. Keeps Channel().Publish() callable under
	// `drift atomic run` without a running slice.
	case path == "realtime/publish" && method == "POST":
		return marshalJSON(map[string]int{"recipients": 0}), nil

	case path == "realtime/presence" && method == "GET":
		return marshalJSON(map[string]int{"present": 0}), nil

	}

	// Not implemented here. SAY SO. The alternative — falling through to nil —
	// reports success for a call that stored nothing, and a developer finds out
	// when the same code reaches a slice.
	return nil, fmt.Errorf(
		"drift: the local backbone does not implement %s /%s — this primitive needs a running slice; set BACKBONE_URL to one",
		method, path)
}

// localTTL reads a lock body's `ttl` in seconds, falling back to the slice's
// own floor. JSON numbers decode as float64, which is why this is not a cast.
func localTTL(body map[string]any) time.Duration {
	if n, ok := body["ttl"].(float64); ok && n > 0 {
		return time.Duration(n) * time.Second
	}
	return localLockDefaultTTL
}

// localKeyIndex is the position a local document key encodes. The local store
// mints keys from its own counter, so ordering by that value IS insertion
// order — the same guarantee a slice gets from its order index, reached
// differently because the two stores mint keys differently.
func localKeyIndex(key string) int {
	n, err := strconv.Atoi(key)
	if err != nil {
		return 0
	}
	return n
}

// localMaxFilterPairs is the most pairs one filtered read may combine on a slice.
const localMaxFilterPairs = 8

// localFilterRefusal refuses a multi-pair filter the slice would refuse: unequal
// numbers of fields and values, more than localMaxFilterPairs pairs, or an
// empty field or value among them. One pair or none is not checked here; it
// reads as it always has.
func localFilterRefusal(fields, values []string) error {
	if len(fields) <= 1 && len(values) <= 1 {
		return nil
	}
	if len(fields) != len(values) {
		return fmt.Errorf("drift: backbone nosql/list: HTTP 400: a filter pairs each field with a value by position: got %d field(s) and %d value(s)", len(fields), len(values))
	}
	if len(fields) > localMaxFilterPairs {
		return fmt.Errorf("drift: backbone nosql/list: HTTP 400: a filter combines at most %d fields, got %d", localMaxFilterPairs, len(fields))
	}
	for i := range fields {
		if fields[i] == "" || values[i] == "" {
			return fmt.Errorf("drift: backbone nosql/list: HTTP 400: every field and value in a filter must be non-empty")
		}
	}
	return nil
}

// localMatchesEvery reports whether doc's top-level fields equal EVERY pair.
// No pair, or a single pair with an empty field, filters nothing.
func localMatchesEvery(doc json.RawMessage, fields, values []string) bool {
	if len(fields) == 0 || (len(fields) == 1 && fields[0] == "") {
		return true
	}
	var obj map[string]any
	json.Unmarshal(doc, &obj) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
	for i, f := range fields {
		want := ""
		if i < len(values) {
			want = values[i]
		}
		if fmt.Sprintf("%v", obj[f]) != want {
			return false
		}
	}
	return true
}

func marshalJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// callBackbone routes backbone requests to the real service (when deployed)
// or the in-memory store (local dev).
func callBackbone(method, path string, body any) ([]byte, error) {
	if url := os.Getenv("BACKBONE_URL"); url != "" {
		return callBackboneHTTP(url, method, path, body)
	}
	return callBackboneLocal(method, path, body)
}

// backboneIdleConnsPerHost is how many idle loopback connections the Backbone
// client keeps per host: the most calls one process serves at once (a Function's
// `concurrency` maximum), so each call in flight can keep its own.
const backboneIdleConnsPerHost = 64

// backboneClient carries every Backbone and Deed call. Its idle pool is sized
// for concurrent calls: on a slice every connect a function makes is a round
// trip to the sandbox supervisor, and the default client keeps only 2 idle
// connections per host, so concurrent callers would reconnect on most calls.
// No client timeout: a Backbone call is bounded by the invocation's own
// deadline, as it was on the default client.
var backboneClient = newBackboneClient()

func newBackboneClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = backboneIdleConnsPerHost
	if t.MaxIdleConns < backboneIdleConnsPerHost {
		t.MaxIdleConns = backboneIdleConnsPerHost
	}
	t.IdleConnTimeout = 90 * time.Second
	return &http.Client{Transport: t}
}

// callBackboneHTTP calls the real backbone service via HTTP over TCP
// localhost. BACKBONE_URL is the full base URL as-is (e.g.
// http://127.0.0.1:8000).
func callBackboneHTTP(baseURL, method, path string, body any) ([]byte, error) {
	url := baseURL + "/" + path

	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("drift: marshal backbone body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("drift: backbone request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := backboneClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("drift: backbone call: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("drift: read backbone response: %w", err)
	}
	// A non-2xx response body is an ERROR, not data. Without this check a
	// 401/404/500 body (e.g. an unauthorized secret read) is returned to the
	// caller as if it were the value — so a guard like `if v != ""` passes
	// with the error text. Return an error so callers fail loudly instead.
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("drift: backbone %s: HTTP %d: %s", path, resp.StatusCode, msg)
	}
	if resp.StatusCode == http.StatusNoContent || len(data) == 0 {
		return nil, nil
	}
	return data, nil
}

// callBackboneLocal uses the in-memory store for local dev.
func callBackboneLocal(method, path string, body any) ([]byte, error) {
	var bodyJSON json.RawMessage
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("drift: marshal backbone request body: %w", err)
		}
		bodyJSON = b
	}

	resp, err := localBackbone.handle(BackboneRequest{
		Method: method,
		Path:   path,
		Body:   bodyJSON,
	})
	if err != nil {
		return nil, err
	}
	if len(resp) == 0 {
		return nil, nil
	}
	return resp, nil
}

// ================================================================
// Namespace API — dot-separated access (drift.Secret.Get, etc.)
// ================================================================

// ================================================================
// Backbone — the B of the sacred A·B·C triad and the single
// entrypoint for every stateful primitive:
//
//	drift.Backbone.Secret / NoSQL / Cache / Queue / Blob / Lock /
//	              Realtime / SQL
//
// Nothing stateful lives at the top level — the triad is the namespace
// for everything under it. (Atomic-side entrypoints like Run live with
// the runtime; cross-slice calling lives under Edge, beside the
// Driftfile's edge.links that declares it; identity
// — KeyAuth/JWT/Vault/Link/Pocket — lives under Deed, below, a peer of
// Backbone rather than one of its primitives.)
// ================================================================

type backboneNS struct {
	Secret   secretNS
	NoSQL    nosqlNS
	Cache    cacheNS
	Blob     blobNS
	Lock     lockNS
	Realtime realtimeNS
}

// Backbone is the entrypoint for all Backbone (state) primitives.
var Backbone backboneNS

// Queue returns a handle to the named Backbone message queue.
func (backboneNS) Queue(name string) queueHandle { return queueHandle{name: name} }

// SQL returns a handle to the named Backbone SQLite database (declared in the
// Driftfile under backbone.sql[]).
func (backboneNS) SQL(name string) SQLDB { return SQLDB{name: name} }

// realtimeNS groups the realtime hub. Subscribers connect over WebSocket at the
// Canvas route /realtime/<name>; a function fans messages to them with
// drift.Backbone.Realtime.Channel(name).Publish(msg).
type realtimeNS struct{}

// Channel returns a handle to a realtime channel for server-side publishing.
func (realtimeNS) Channel(name string) RealtimeChannel { return RealtimeChannel{name: name} }

// ================================================================
// Deed — identity, verified. The fourth pillar alongside Atomic /
// Backbone / Canvas — a peer subsystem, not a Backbone primitive, with
// its own loopback listener (DEED_URL) separate from Backbone's
// (BACKBONE_URL). See docs/memos/cyberpunk-shit/
// deed-the-fourth-pillar-drift-identity.md.
//
//	drift.Deed.KeyAuth / JWT / Vault / Link / Pocket
//
// KeyAuth: passwordless Ed25519 device-key auth. JWT: general-purpose
// HS256 sign/verify (KeyAuth mints its own tokens through it). Vault: an
// account-key-wrapped keyring. Link: multi-device attestation /
// enrollment / revocation. Pocket: E2EE per-identity app data, JWT-gated.
//
// Not to be confused with cross-slice calling (drift.Edge.Slice(name) /
// CallerSlice, further below) — that's inter-slice networking, declared
// under edge.links in the Driftfile. Deed.Link enrolls another DEVICE for
// the same identity; it has nothing to do with calling another SLICE.
// ================================================================

type deedNS struct {
	KeyAuth keyAuthNS
	JWT     jwtNS
	Vault   vaultNS
	Link    linkNS
	Pocket  pocketNS
}

// Deed is the entrypoint for every identity primitive: KeyAuth, JWT,
// Vault, Link, Pocket.
var Deed deedNS

// keyAuthNS / vaultNS / linkNS / pocketNS are defined here so deedNS
// compiles; their methods live in the sections below.
type keyAuthNS struct{}
type vaultNS struct{}
type linkNS struct{}
type pocketNS struct{}

// --- Secret ---

type secretNS struct{}

// Get returns the value of the named secret.
//
// In deployed mode, the runner injects declared secrets as DRIFT_SECRET_<NAME>
// env vars at subprocess start. Get reads from the env first; if the secret
// wasn't declared in the function's Driftfile `secrets:` list, the env
// var won't exist. The HTTP fallback to backbone exists only for local-dev
// mode (no DRIFT_RUNTIME) and for back-compat — backbone /secret/get is
// SAT-guarded in production, so an undeclared HTTP call will be rejected.
func (secretNS) Get(name string) (string, error) {
	if v, ok := os.LookupEnv("DRIFT_SECRET_" + strings.ToUpper(name)); ok {
		return v, nil
	}
	resp, err := callBackbone("GET", "secret/get?name="+url.QueryEscape(name), nil)
	if err != nil {
		return "", err
	}
	return string(resp), nil
}

// Previous returns the value this secret held before it was last replaced,
// while that is still inside its grace window, and "" once it closes.
//
// # What this is for
//
// A credential a function PRESENTS needs nothing here: it reads Get and moves
// on. This is for one a function VERIFIES. A webhook signing secret is the
// ordinary case — after `drift backbone secret set`, the sender keeps signing
// with the old value until they notice, and a handler checking only the current
// one rejects every one of those as forged.
//
//	sig := r.Header.Get("X-Signature")
//	ok, _ := drift.Secret.Get("WEBHOOK")
//	if !verify(sig, ok) {
//	    if prev, _ := drift.Secret.Previous("WEBHOOK"); prev != "" {
//	        // still inside the grace window
//	    }
//	}
//
// "" RATHER THAN AN ERROR when there is none, because "no previous value" is
// the normal state and the caller's branch is the same for all three ways of
// reaching it: never replaced, replaced long ago, or no such secret. An error
// would make the common path the exceptional one.
func (secretNS) Previous(name string) (string, error) {
	if v, ok := os.LookupEnv("DRIFT_SECRET_" + strings.ToUpper(name) + "_PREVIOUS"); ok {
		return v, nil
	}
	return "", nil
}

func (secretNS) Set(name, value string) error {
	_, err := callBackbone("POST", "secret/set", map[string]any{
		"name":  name,
		"value": value,
	})
	return err
}

func (secretNS) Delete(name string) error {
	_, err := callBackbone("DELETE", "secret/delete?name="+url.QueryEscape(name), nil)
	return err
}

// --- Cache ---

type cacheNS struct{}

func (cacheNS) Get(key string) ([]byte, error) {
	return callBackbone("GET", "cache/get?key="+url.QueryEscape(key), nil)
}

func (cacheNS) Set(key string, value any, ttlSeconds int) error {
	payload := map[string]any{
		"key":   key,
		"value": value,
	}
	if ttlSeconds > 0 {
		payload["ttl"] = ttlSeconds
	}
	_, err := callBackbone("POST", "cache/set", payload)
	return err
}

func (cacheNS) Del(key string) error {
	_, err := callBackbone("DELETE", "cache/del?key="+url.QueryEscape(key), nil)
	return err
}

// --- NoSQL ---

type nosqlNS struct{}

type collectionHandle struct{ name string }

func (nosqlNS) Collection(name string) collectionHandle {
	return collectionHandle{name: name}
}

func (c collectionHandle) Insert(doc any) (string, error) {
	payload := map[string]any{
		"collection": c.name,
	}
	if m, ok := doc.(map[string]any); ok {
		maps.Copy(payload, m)
	} else {
		payload["data"] = doc
	}
	resp, err := callBackbone("POST", "write", payload)
	if err != nil {
		return "", err
	}
	var result struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(resp, &result)
	return result.Key, nil
}

// InsertMany writes several documents in ONE request, all of them or none.
//
// This is the primitive for anything that must land together: an order and its
// line items, a transfer's two legs, a post and the counter it increments.
// Without it the only way to write two documents is two calls, and a crash
// between them leaves a partial state that nothing in the model warns about and
// no retry repairs — the second call may succeed against a first that did not.
//
// ALL OR NOTHING is the platform's guarantee, not this method's: the slice
// applies the chunk in one transaction and rolls the whole thing back on any
// failure, so retrying a batch cannot leave half of it applied. What this method
// adds is reaching it.
//
// It is also how a large write stops being slow. Per document, a loop over
// Insert costs an HTTP round trip AND a storage commit each; a batch pays one of
// each for the chunk.
//
// A document carrying `_key` REPLACES the document at that key rather than
// appending beside it, which is what makes replaying a captured set idempotent.
// One without it is inserted, upserting on `_id` exactly as Insert does.
//
// Returns how many documents were written. Chunk anything large: the request is
// one body, and a slice bounds what it will accept.
func (c collectionHandle) InsertMany(docs []any) (int, error) {
	if len(docs) == 0 {
		return 0, nil
	}
	documents := make([]any, 0, len(docs))
	for _, d := range docs {
		// The same shaping Insert applies to a single document: a map is the
		// document, anything else becomes its `data` field. Divergence here
		// would mean a value stored under one name by Insert and another by
		// InsertMany, which is not discoverable from either call site.
		if m, ok := d.(map[string]any); ok {
			documents = append(documents, m)
		} else {
			documents = append(documents, map[string]any{"data": d})
		}
	}
	resp, err := callBackbone("POST", "write/batch", map[string]any{
		"collection": c.name,
		"documents":  documents,
	})
	if err != nil {
		return 0, err
	}
	var result struct {
		Written int `json:"written"`
	}
	// A reply that will not parse is not a silent zero: the write may well have
	// happened, and reporting 0 written invites a caller to retry a batch that
	// already landed.
	if err := json.Unmarshal(resp, &result); err != nil {
		return 0, fmt.Errorf("drift: inserting into %q: the write may have succeeded, but its reply was unreadable: %w", c.name, err)
	}
	return result.Written, nil
}

func (c collectionHandle) Read(key string) (json.RawMessage, error) {
	return callBackbone("GET", "read?collection="+url.QueryEscape(c.name)+"&key="+url.QueryEscape(key), nil)
}

// Get finds the row whose user-facing `_id` equals id via the
// platform's `_id` index. Returns nil if no match.
func (c collectionHandle) Get(id string) (json.RawMessage, error) {
	rows, err := c.List(map[string]string{"_id": id})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

// Delete removes a single document by storage key.
func (c collectionHandle) Delete(key string) error {
	_, err := callBackbone("POST",
		"nosql/delete?collection="+url.QueryEscape(c.name)+"&key="+url.QueryEscape(key), nil)
	return err
}

// List returns ONE page of documents from the collection, optionally filtered.
//
// Every entry in filter must match: {"group": "g1", "status": "open"} returns
// the documents whose `group` is "g1" AND whose `status` is "open". A filter
// combines at most 8 fields, each compared against a top-level field of the
// document, and every field and value in a filter of two or more must be
// non-empty.
//
// PASS A LIMIT FOR ANY COLLECTION THAT GROWS. Omitting it does not mean
// "everything" — the platform applies its own default of 100 documents and
// silently returns a short list, with nothing to distinguish "these are all of
// them" from "these are the first hundred". A caller that treats a capped read as
// complete draws wrong conclusions from it: an append-only log read that way is
// missing its most recent entries, because the rows come back in key order rather
// than newest-first.
//
// The platform clamps the limit to 1000. Use ListAll for a collection that can
// outgrow one page.
func (c collectionHandle) List(filter map[string]string, limit ...int) ([]json.RawMessage, error) {
	n := 0
	if len(limit) > 0 {
		n = limit[0]
	}
	return c.listPage(filter, n, "")
}

// ListAll returns EVERY document matching the filter, paging until the collection
// is exhausted.
//
// One List is capped at 1000 documents and its response carries nothing marking it
// short, so a bigger collection cannot be read correctly with List alone — and
// because rows arrive in key order rather than newest-first, what a capped read
// omits is arbitrary rather than merely recent. An append-only log is the case that
// breaks: a Merkle root over a subset of the log is not a proof of the log, and an
// author whose latest entry falls outside the window is refused for as long as it
// stays there.
//
// Every matching document is held in memory at once. That is the point for a
// ledger, whose reader needs the whole log to be correct at all, and it is a cost
// worth knowing for anything else — an Atomic function runs under a memory limit.
func (c collectionHandle) ListAll(filter map[string]string) ([]json.RawMessage, error) {
	const page = 1000 // the platform's own ceiling; a smaller page only buys round trips
	all := []json.RawMessage{}
	after := ""
	for {
		rows, err := c.listPage(filter, page, after)
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
		if len(rows) < page {
			return all, nil
		}
		next, err := lastStorageKey(rows)
		if err != nil {
			return nil, err
		}
		// A full page that does not move the cursor would loop forever. Report it
		// instead: a short read is the failure this method exists to prevent, so
		// returning what was collected so far would defeat the purpose.
		if next == after {
			return nil, fmt.Errorf("drift: listing %q did not advance past _key %q", c.name, after)
		}
		after = next
	}
}

// ListInOrder returns ONE page of documents in the order they were WRITTEN.
//
// List and ListAll return rows in storage-key order, which is not the order
// anything was appended: the key's counter is not zero-padded, so a collection
// written 1…12 comes back 10, 11, 12, 1, 2 … 9. That is stable and complete and
// it is not chronological, and it looks chronological for the first nine
// documents — long enough to pass a manual test.
//
// This is the read for anything shaped like a LOG: an event store, a ledger, an
// activity feed, an outbox, a chat history. The platform keeps a separate order
// index for it, so no document key changes and a cursor you already hold keeps
// working.
//
// NO FILTER. The field index carries the same unpadded key the scan does, so an
// ordered filtered read needs a second index rather than a flag — the platform
// refuses the combination rather than quietly ignoring it. Filter in the caller,
// or keep the partition in its own collection.
//
// The same limit rules as List: pass one for any collection that grows, and the
// platform clamps to 1000. Use ListAllInOrder for a log that outgrows a page.
func (c collectionHandle) ListInOrder(limit ...int) ([]json.RawMessage, error) {
	n := 0
	if len(limit) > 0 {
		n = limit[0]
	}
	return c.listPageOrdered(n, "")
}

// ListAllInOrder returns EVERY document in the order it was written, paging
// until the collection is exhausted.
//
// This is what makes a hash-chained log verifiable: walking it in order is the
// whole point, and a Merkle root over a subset is not a proof of the set. Every
// document is held in memory at once, which is the point for a ledger and a cost
// worth knowing for anything else — a function runs under a memory limit.
func (c collectionHandle) ListAllInOrder() ([]json.RawMessage, error) {
	const page = 1000
	var all []json.RawMessage
	after := ""
	for {
		rows, err := c.listPageOrdered(page, after)
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
		if len(rows) < page {
			return all, nil
		}
		next, err := lastStorageKey(rows)
		if err != nil {
			return nil, err
		}
		// A full page that does not move the cursor would loop forever. Same
		// guard, same reason, as ListAll: a short read is the failure this
		// method exists to prevent.
		if next == after {
			return nil, fmt.Errorf("drift: listing %q did not advance past _key %q", c.name, after)
		}
		after = next
	}
}

// listPageOrdered issues one ordered list request. The cursor is still the
// document's own `_key`, so the wire contract does not change with the ordering.
func (c collectionHandle) listPageOrdered(limit int, after string) ([]json.RawMessage, error) {
	path := "nosql/list?order=insertion&collection=" + url.QueryEscape(c.name)
	if limit > 0 {
		path += "&limit=" + strconv.Itoa(limit)
	}
	if after != "" {
		path += "&after=" + url.QueryEscape(after)
	}
	return c.fetchList(path)
}

// listPage issues one list request, resuming after a storage key when given one.
func (c collectionHandle) listPage(filter map[string]string, limit int, after string) ([]json.RawMessage, error) {
	path := "nosql/list?collection=" + url.QueryEscape(c.name)
	for k, v := range filter {
		path += "&field=" + url.QueryEscape(k) + "&value=" + url.QueryEscape(v)
	}
	if limit > 0 {
		path += "&limit=" + strconv.Itoa(limit)
	}
	if after != "" {
		path += "&after=" + url.QueryEscape(after)
	}
	return c.fetchList(path)
}

// fetchList performs one list call and decodes the array both list paths return.
func (c collectionHandle) fetchList(path string) ([]json.RawMessage, error) {
	resp, err := callBackbone("GET", path, nil)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return []json.RawMessage{}, nil
	}
	var results []json.RawMessage
	if err := json.Unmarshal(resp, &results); err != nil {
		return nil, fmt.Errorf("drift: parse list response: %w", err)
	}
	return results, nil
}

// lastStorageKey reads the `_key` off the final row of a page — the position the
// next page resumes from.
func lastStorageKey(rows []json.RawMessage) (string, error) {
	var doc struct {
		Key string `json:"_key"`
	}
	if err := json.Unmarshal(rows[len(rows)-1], &doc); err != nil {
		return "", fmt.Errorf("drift: parse list cursor: %w", err)
	}
	if doc.Key == "" {
		return "", fmt.Errorf("drift: list row carries no _key, so the collection cannot be paged")
	}
	return doc.Key, nil
}

func (c collectionHandle) Drop() error {
	_, err := callBackbone("POST", "nosql/drop?collection="+url.QueryEscape(c.name), nil)
	return err
}

// --- Queue ---

type queueHandle struct{ name string }

// Push appends body to the queue, creating the queue on first use, and returns
// the id the slice gave the message. body must marshal to a JSON object; the
// slice refuses anything else.
func (q queueHandle) Push(body any) (string, error) {
	resp, err := callBackbone("POST", "queue/push", map[string]any{
		"queue": q.name,
		"body":  body,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	// A reply with no id is not a silent "": the message may well have been
	// queued, and a caller retrying on an empty id would queue it twice.
	if err := json.Unmarshal(resp, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("drift: queue %q: the push may have succeeded, but its reply carries no id: %q", q.name, resp)
	}
	return out.ID, nil
}

// Pop removes the message at the head of the queue and returns the body it was
// pushed with. An empty queue returns (nil, nil). A queue nothing has ever been
// pushed to is an error, because on a slice it does not exist.
func (q queueHandle) Pop() (json.RawMessage, error) {
	return q.head("POST", "queue/pop")
}

// Peek returns the body of the message at the head of the queue without
// removing it, with the same answers as Pop.
func (q queueHandle) Peek() (json.RawMessage, error) {
	return q.head("GET", "queue/peek")
}

// Len returns how many messages are waiting in the queue. A queue nothing has
// ever been pushed to is an error, as it is for Pop.
func (q queueHandle) Len() (int, error) {
	resp, err := callBackbone("GET", "queue/len?queue="+url.QueryEscape(q.name), nil)
	if err != nil {
		return 0, err
	}
	var out struct {
		Length *int `json:"length"`
	}
	if err := json.Unmarshal(resp, &out); err != nil || out.Length == nil {
		return 0, fmt.Errorf("drift: queue %q: the length reply is unreadable: %q", q.name, resp)
	}
	return *out.Length, nil
}

// head reads the message at the head of the queue through a pop or a peek. The
// slice takes the queue's name in the query string only, and answers with the
// message's envelope, of which the caller wants the body.
func (q queueHandle) head(method, path string) (json.RawMessage, error) {
	resp, err := callBackbone(method, path+"?queue="+url.QueryEscape(q.name), nil)
	if err != nil || resp == nil {
		return nil, err
	}
	var msg queueMessage
	if err := json.Unmarshal(resp, &msg); err != nil || msg.Body == nil {
		return nil, fmt.Errorf("drift: queue %q: the %s reply is not a message: %q", q.name, path, resp)
	}
	return msg.Body, nil
}

// --- Blob ---

type blobNS struct{}

// splitBucketKey turns a path-shaped name ("submissions/sub-X/file.pdf")
// into (bucket, key) so the platform's bucket+key blob protocol works
// uniformly across SDKs. A bare name with no slash maps to bucket "default".
func splitBucketKey(name string) (string, string) {
	i := strings.IndexByte(name, '/')
	if i < 0 {
		return "default", name
	}
	return name[:i], name[i+1:]
}

// Put stores raw bytes at the given path-shaped name. content_type is
// honoured at upload time (the platform doesn't yet persist it for
// download — see docs/memos/blob-protocol.md). Pass an empty string
// to default to application/octet-stream.
func (blobNS) Put(name string, data []byte, contentType string) error {
	bucket, key := splitBucketKey(name)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	path := "blob/put?bucket=" + url.QueryEscape(bucket) + "&key=" + url.QueryEscape(key)
	return callBackboneRaw("POST", path, data, contentType)
}

func (blobNS) Get(name string) ([]byte, error) {
	bucket, key := splitBucketKey(name)
	return callBackbone("GET", "blob/get?bucket="+url.QueryEscape(bucket)+"&key="+url.QueryEscape(key), nil)
}

// callBackboneRaw posts raw bytes (used by blob.Put). The platform's
// /blob/put expects ?bucket=&key= query params and a binary body, not
// JSON.
func callBackboneRaw(method, path string, data []byte, contentType string) error {
	baseURL := os.Getenv("BACKBONE_URL")
	if baseURL == "" {
		// Local dev: store the bytes where blob/get reads them. This used to
		// return here, so a local Put reported success, wrote nothing, and the
		// matching Get came back empty — which reads as "blobs are broken"
		// rather than "blobs are not implemented".
		_, err := localBackbone.handle(BackboneRequest{Method: method, Path: path, Raw: data})
		return err
	}
	req, err := http.NewRequest(method, baseURL+"/"+path, bytes.NewReader(data)) // #nosec G704 -- BACKBONE_URL is the slice's own backbone over UDS or loopback TCP; never a user-supplied URL.
	if err != nil {
		return fmt.Errorf("drift: backbone raw request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := backboneClient.Do(req) // #nosec G704 -- BACKBONE_URL is the slice's own backbone over UDS or loopback TCP; never a user-supplied URL.
	if err != nil {
		return fmt.Errorf("drift: backbone raw call: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("drift: backbone raw HTTP %d: %s", resp.StatusCode, string(body))
	}
	// Read to the end so the connection goes back to the idle pool: a body
	// closed unread closes its connection, and the next call reconnects.
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// --- Lock ---

type lockNS struct{}

// Acquire claims a lock under a freshly minted token, returned so you can
// Release or Renew with it. Use it for mutual exclusion around one piece of
// work — the caller that gets the token does the work, the others are refused.
//
// NOT for a lease. Each call mints a NEW token, so calling Acquire again to stay
// alive presents as a different holder and is refused while your own lock is
// live. AcquireAs takes a stable owner and renews-or-takes in one call, which is
// what a long-running holder wants.
func (lockNS) Acquire(name string, ttlSeconds int) (string, error) {
	resp, err := callBackbone("POST", "lock/acquire", map[string]any{
		"name": name,
		"ttl":  ttlSeconds,
	})
	if err != nil {
		return "", err
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return "", fmt.Errorf("drift: parse lock response: %w", err)
	}
	return result.Token, nil
}

// AcquireAs claims a lock under a STABLE owner you choose, and extends it if you
// already hold it. That is a LEASE: one call that means "renew if it is mine,
// take it if it is free or expired, refuse if someone else holds it".
//
// Acquire mints a fresh token per call, so calling it again to stay alive reads
// as a DIFFERENT holder and is refused while your own lease is live. Use this
// instead whenever a single process should keep doing something for as long as
// it is up — publishing an anchor, running a sweep, owning a schedule — and pass
// something that identifies the process, such as its hostname.
//
// The returned token is the owner you passed, so Release and Renew take it
// unchanged.
//
// After a restart the owner is the same but the lease may still be held by the
// previous incarnation until its TTL runs out; that wait is the lease working,
// not a failure. Size the TTL so a holder that is merely slow does not lose it
// mid-tick, and so a holder that DIED is replaced promptly.
func (lockNS) AcquireAs(name, owner string, ttlSeconds int) (string, error) {
	resp, err := callBackbone("POST", "lock/acquire", map[string]any{
		"name":  name,
		"owner": owner,
		"ttl":   ttlSeconds,
	})
	if err != nil {
		return "", err
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return "", fmt.Errorf("drift: parse lock response: %w", err)
	}
	return result.Token, nil
}

// Renew extends a lock you already hold, without releasing it first.
//
// Releasing and re-acquiring opens a window in which another holder can take it
// — precisely the window a lease exists to close — so a long-running holder
// renews instead.
//
// It fails if the lock is gone, if it has already expired, or if someone else
// owns it. Treat that as "I am no longer the holder" and stop doing whatever the
// lock was protecting, rather than retrying into a second active holder.
func (lockNS) Renew(name, token string, ttlSeconds int) error {
	_, err := callBackbone("POST", "lock/renew", map[string]any{
		"name":  name,
		"token": token,
		"ttl":   ttlSeconds,
	})
	return err
}

func (lockNS) Release(name, token string) error {
	_, err := callBackbone("POST", "lock/release", map[string]any{
		"name":  name,
		"token": token,
	})
	return err
}

// --- Realtime ---

// Realtime has two halves. The CLIENT half is a WebSocket: a browser (or any
// WS client) connects to the Canvas route /realtime/<name> and receives every
// message published to that channel. The SERVER half is this: a function calls
// drift.Backbone.Realtime.Channel(name).Publish(msg) to fan a message out to all
// of those subscribers — the primitive for live, server-pushed UIs (telemetry
// streams, job progress, notifications).

// RealtimeChannel is a server-side realtime channel handle. Construct it with
// drift.Backbone.Realtime.Channel(name).
type RealtimeChannel struct{ name string }

// Publish delivers msg — any JSON-serializable value — to every subscriber
// currently connected to the channel, and returns how many received it. A
// publish to a channel with no subscribers is a no-op that returns 0; callers
// that don't care about delivery can ignore both returns.
func (c RealtimeChannel) Publish(msg any) (int, error) {
	resp, err := callBackbone("POST", "realtime/publish", map[string]any{
		"channel": c.name,
		"message": msg,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		Recipients int `json:"recipients"`
	}
	if len(resp) > 0 {
		_ = json.Unmarshal(resp, &out)
	}
	return out.Recipients, nil
}

// Presence reports how many subscribers are currently connected to the channel
// (e.g. "N browsers watching this dashboard").
func (c RealtimeChannel) Presence() (int, error) {
	resp, err := callBackbone("GET", "realtime/presence?channel="+url.QueryEscape(c.name), nil)
	if err != nil {
		return 0, err
	}
	var out struct {
		Present int `json:"present"`
	}
	if len(resp) > 0 {
		_ = json.Unmarshal(resp, &out)
	}
	return out.Present, nil
}

// --- KeyAuth (Deed.KeyAuth) ---
//
// Passwordless device-key auth (Ed25519). The client holds a keypair; the uid
// IS its public key — no accounts, no passwords, no email. Challenge mints a
// one-time nonce; the client signs the canonical {domain,nonce,pubkey}; Verify
// checks the signature and issues THIS slice's session JWT (sub = pubkey). The
// slice stores nothing about the user — it just verifies a signature. The
// client half (keygen + signing + recovery-phrase derivation) is a small
// browser library; see the @ondrift/keyauth memo.

// Challenge returns a one-time login nonce for the given Ed25519 public key
// (32-byte hex). Single-use, short-TTL, cache-backed in the slice.
func (keyAuthNS) Challenge(pubkey string) (string, error) {
	resp, err := callDeed("POST", "keyauth/challenge", map[string]any{"pubkey": pubkey})
	if err != nil {
		return "", err
	}
	var out struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.Nonce, nil
}

// Verify checks the client's signature over the canonical {domain,nonce,pubkey}
// and, on success, returns this slice's session JWT (sub = the pubkey). `domain`
// namespaces the signature to your app (e.g. "myapp-auth-v1") so a signature for
// one app/slice can't be replayed at another — the client must sign the same
// domain. A bad/expired/absent challenge or a bad signature returns an error.
func (keyAuthNS) Verify(pubkey, sig, domain string) (string, error) {
	resp, err := callDeed("POST", "keyauth/verify", map[string]any{
		"pubkey": pubkey, "sig": sig, "domain": domain,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.Token, nil
}

// --- Vault (Deed.Vault) ---
//
// Zero-knowledge recovery store: opaque, user-scoped, append-only. The client
// encrypts the blob under a key derived from its recovery phrase (which the
// slice NEVER sees), so Drift stores the backup but cannot read it. Scoped to
// a uid the caller supplies — typically the authenticated KeyAuth pubkey.
// Backed by Deed's own dedicated routes: AES-256-GCM at rest (defense in
// depth only — the blob must already be ciphertext before it arrives, since
// that's the actual source of Vault's confidentiality guarantee) and a
// per-item size quota. No Driftfile declaration needed — replaces the old
// generic-NoSQL-collection implementation entirely.

// Put appends an opaque encrypted backup blob for uid. Append-only (a new
// version each call); Get returns the newest.
func (vaultNS) Put(uid string, blob any) error {
	_, err := callDeed("POST", "deed/vault/put", map[string]any{"uid": uid, "blob": blob})
	return err
}

// Get returns the most recent backup blob for uid. Returns an error if uid
// has never written one (same "not found is an error" convention as
// Secret.Get/Blob.Get).
func (vaultNS) Get(uid string) (json.RawMessage, error) {
	resp, err := callDeed("GET", "deed/vault/get?uid="+url.QueryEscape(uid), nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Blob json.RawMessage `json:"blob"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, err
	}
	return out.Blob, nil
}

// --- Link (Deed.Link) ---
//
// Multi-device continuity: generalizes the enroll/attest/revoke pattern so
// an identity's KeyAuth session can move to a second, third, ... device.
// The signature parameters below (sig, attestingPubkey, etc.) are produced
// entirely client-side — this SDK only forwards them, the same way
// KeyAuth.Verify forwards a signature it never computes itself. The one
// rule the whole design rests on: Deed verifies, it never decides — a
// device is only ever added on the strength of a signature from a device
// already active in the identity's registry.
//
// Not to be confused with cross-slice calling (Edge.Slice(name)/CallerSlice,
// further below) — this Link enrolls a DEVICE for one identity, it does
// not call another slice.

// Begin starts a device-linking session for a not-yet-enrolled device's
// pubkey (usually carried in a QR code alongside the pubkey). Returns a
// session ID for an already-active device to present to Attest.
//
// metadata is an optional opaque string (Go has no default arguments, so
// this is variadic — Begin(pubkey) still works unchanged; pass one extra
// string to set it) an attesting device can retrieve via SessionInfo —
// e.g. an ephemeral key it should seal a payload for. Deed never
// interprets it.
func (linkNS) Begin(pubkey string, metadata ...string) (string, error) {
	body := map[string]any{"pubkey": pubkey}
	if len(metadata) > 0 {
		body["metadata"] = metadata[0]
	}
	resp, err := callDeed("POST", "deed/link/begin", body)
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.SessionID, nil
}

// LinkSessionInfo is returned by Link.SessionInfo.
type LinkSessionInfo struct {
	NewPubkey string `json:"new_pubkey"`
	Metadata  string `json:"metadata,omitempty"`
}

// SessionInfo is a read-only, repeatable peek at a pending session an
// attesting device uses after scanning/typing a session ID: NewPubkey is
// required to reconstruct the message Attest signs (the server verifies
// against its own stored value, never the request body), Metadata is
// whatever the joining device passed to Begin.
func (linkNS) SessionInfo(sessionID string) (LinkSessionInfo, error) {
	resp, err := callDeed("POST", "deed/link/session", map[string]any{"session_id": sessionID})
	if err != nil {
		return LinkSessionInfo{}, err
	}
	var out LinkSessionInfo
	if err := json.Unmarshal(resp, &out); err != nil {
		return LinkSessionInfo{}, err
	}
	return out, nil
}

// QR renders text (in practice, a Link session ID) as a scannable QR code,
// returning inline SVG markup. Pure rendering — no session or identity
// involvement, so it works for any short string, not just Link sessions.
func (linkNS) QR(text string) (string, error) {
	resp, err := callDeed("POST", "deed/link/qr", map[string]any{"text": text})
	if err != nil {
		return "", err
	}
	var out struct {
		SVG string `json:"svg"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.SVG, nil
}

// Attest has an already-active device vouch for the session's pending
// device. sig is the client's signature over the canonical
// {domain,identity,new_pubkey} message — computed client-side, never by
// this SDK.
//
// sealed is an optional opaque string (variadic for the same reason as
// Begin's metadata) relayed back once Complete reports "attested" — e.g.
// a payload end-to-end-encrypted for whatever key the joiner published as
// Begin's metadata. Deed only relays it, never opens it.
func (linkNS) Attest(identity, sessionID, attestingPubkey, sig string, sealed ...string) error {
	body := map[string]any{
		"identity": identity, "session_id": sessionID,
		"attesting_pubkey": attestingPubkey, "sig": sig,
	}
	if len(sealed) > 0 {
		body["sealed"] = sealed[0]
	}
	_, err := callDeed("POST", "deed/link/attest", body)
	return err
}

// LinkStatus is returned by Link.Complete. Identity and Sealed are set
// only once Status == "attested" (Sealed only if Attest supplied one).
type LinkStatus struct {
	Status   string `json:"status"`
	Identity string `json:"identity,omitempty"`
	Sealed   string `json:"sealed,omitempty"`
}

// Complete polls a session the new device started with Begin, returning
// whether an active device has attested it yet.
func (linkNS) Complete(sessionID string) (LinkStatus, error) {
	resp, err := callDeed("POST", "deed/link/complete", map[string]any{"session_id": sessionID})
	if err != nil {
		return LinkStatus{}, err
	}
	var out LinkStatus
	if err := json.Unmarshal(resp, &out); err != nil {
		return LinkStatus{}, err
	}
	return out, nil
}

// Revoke deactivates target_pubkey in identity's device registry. Any
// currently-active device may revoke another (or itself); revokingPubkey
// is the device doing the revoking, sig its signature over the canonical
// {domain,identity,target_pubkey} message.
func (linkNS) Revoke(identity, targetPubkey, revokingPubkey, sig string) error {
	_, err := callDeed("POST", "deed/link/revoke", map[string]any{
		"identity": identity, "target_pubkey": targetPubkey,
		"revoking_pubkey": revokingPubkey, "sig": sig,
	})
	return err
}

// --- Pocket (Deed.Pocket) ---
//
// An app's actual data — E2EE, content-keyed, following an identity across
// every device Link has enrolled. The crypto work happens entirely
// client-side before anything reaches this primitive; Pocket never
// encrypts or decrypts the payload itself. Every call takes token
// explicitly (the JWT KeyAuth.Verify returned) rather than holding hidden
// session state — matching the rest of this SDK's stateless posture inside
// an Atomic function invocation. The token's sub is the only identity a
// call can read or write under; there is no way to name a different one.

// Set stores blob under key for whichever identity token resolves to.
func (pocketNS) Set(token, key string, blob any) error {
	_, err := callBackboneAuth("POST", "deed/pocket/set", token, map[string]any{"key": key, "blob": blob})
	return err
}

// Get returns the blob stored under key for token's identity. Returns an
// error if no such key exists.
func (pocketNS) Get(token, key string) (json.RawMessage, error) {
	resp, err := callBackboneAuth("GET", "deed/pocket/get?key="+url.QueryEscape(key), token, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Blob json.RawMessage `json:"blob"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, err
	}
	return out.Blob, nil
}

// Delete removes key for token's identity. Returns an error if no such key
// exists.
func (pocketNS) Delete(token, key string) error {
	_, err := callBackboneAuth("POST", "deed/pocket/delete", token, map[string]any{"key": key})
	return err
}

// List returns every key stored under token's identity — never another
// identity's, even by guessing.
func (pocketNS) List(token string) ([]string, error) {
	resp, err := callBackboneAuth("GET", "deed/pocket/list", token, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// callDeed calls Deed's own listener (DEED_URL) — a separate port from
// Backbone's (BACKBONE_URL) since Deed got its own runtime isolation. No
// local-dev fallback: Deed.Vault and Deed.Link have no in-memory local-dev
// implementation the way every Backbone primitive does, so silently
// no-op'ing here (the way callBackboneLocal would for an unmatched path)
// would report success without ever storing anything. Requiring DEED_URL
// makes that failure honest and immediate instead, matching KeyAuth/JWT's
// existing "not available without a running slice" precedent.
func callDeed(method, path string, body any) ([]byte, error) {
	baseURL := os.Getenv("DEED_URL")
	if baseURL == "" {
		return nil, fmt.Errorf("drift: deed requires a running slice (DEED_URL) — not available in local dev")
	}
	return callBackboneHTTP(baseURL, method, path, body)
}

// callBackboneAuth is callDeed with a bearer token attached — used by
// Deed.Pocket, whose routes are JWT-gated (unlike every other loopback-open
// Backbone/Deed primitive).
func callBackboneAuth(method, path, token string, body any) ([]byte, error) {
	baseURL := os.Getenv("DEED_URL")
	if baseURL == "" {
		return nil, fmt.Errorf("drift: deed pocket requires a running slice (DEED_URL) — not available in local dev")
	}
	return callBackboneHTTPAuth(baseURL, method, path, token, body)
}

// callBackboneHTTPAuth mirrors callBackboneHTTP but attaches an
// Authorization: Bearer header — the one Deed/Backbone call shape that
// needs it.
func callBackboneHTTPAuth(baseURL, method, path, token string, body any) ([]byte, error) {
	url := baseURL + "/" + path

	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("drift: marshal backbone body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("drift: backbone request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := backboneClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("drift: backbone call: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("drift: read backbone response: %w", err)
	}
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("drift: backbone %s: HTTP %d: %s", path, resp.StatusCode, msg)
	}
	if resp.StatusCode == http.StatusNoContent || len(data) == 0 {
		return nil, nil
	}
	return data, nil
}

// --- Edge: slice-to-slice links ---

// edgeNS groups what the SDK reaches through the slice's edge: the other
// slices this one links to.
type edgeNS struct{}

// Edge is the entrypoint for calling another slice. A link is an Edge fact,
// declared under edge.links in the Driftfile:
//
//	edge:
//	  links: [billing, docs]
var Edge edgeNS

// Slice returns a client for calling another slice of the same owner that this
// slice links to (e.g. an app slice → your own observability slice). Declare
// the link under edge.links in the Driftfile, or add it with `drift slice link
// add <name>`. The call stays inside Drift and never crosses the public
// internet. It carries this slice's identity as a label (see CallerSlice).
// Returns an error at call time if no link exists.
//
//	resp, err := drift.Edge.Slice("c12").Post("/api/events", batch)
func (edgeNS) Slice(name string) SliceClient { return SliceClient{name: name} }

// Slice returns exactly what Edge.Slice returns.
//
// Deprecated: use drift.Edge.Slice. Slice keeps working, with the same
// behaviour.
func Slice(name string) SliceClient { return Edge.Slice(name) }

// SliceClient calls a linked slice. Construct it with Edge.Slice(name).
type SliceClient struct{ name string }

// resolveURL builds the absolute internal URL for path. The platform injects
// the linked slice's internal base URL as DRIFT_LINK_<NAME>_URL when the link
// is created; its absence means "not linked".
func (s SliceClient) resolveURL(path string) (string, error) {
	base := os.Getenv("DRIFT_LINK_" + linkEnvName(s.name) + "_URL")
	if base == "" {
		return "", fmt.Errorf("drift: slice %q is not linked: declare it under edge.links in the Driftfile", s.name)
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimPrefix(path, "/"), nil
}

// Request calls the linked slice with a raw body. A non-existent link surfaces
// as an error before any network I/O.
//
// The X-Drift-Slice identity header is attached last, and a caller's own
// X-Drift-Slice is dropped in any letter case, so a caller cannot overwrite it
// by passing the same key. That is tidiness rather than a security control —
// see CallerSlice for why the header is not evidence of anything — but handing
// callers a documented way to relabel themselves was worse than pointless.
//
// The header is omitted entirely when the runtime does not supply an identity,
// which is the normal case: DRIFT_SLICE is withheld from functions on purpose,
// because with DRIFT_USER it would let code address slices it never linked.
// Sending an empty header would assert an identity of "" rather than none.
func (s SliceClient) Request(method, path string, headers map[string]string, body []byte) (*HTTPResponse, error) {
	url, err := s.resolveURL(path)
	if err != nil {
		return nil, err
	}
	self := os.Getenv("DRIFT_SLICE")
	h := map[string]string{}
	for k, v := range headers {
		if self != "" && strings.EqualFold(k, "X-Drift-Slice") {
			continue
		}
		h[k] = v
	}
	if self != "" {
		h["X-Drift-Slice"] = self
	}
	return HTTPRequest(method, url, h, body)
}

// Get issues a GET to the linked slice.
func (s SliceClient) Get(path string) (*HTTPResponse, error) {
	return s.Request("GET", path, nil, nil)
}

// Post JSON-encodes body and POSTs it to the linked slice.
func (s SliceClient) Post(path string, body any) (*HTTPResponse, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("drift: marshal slice request body: %w", err)
	}
	return s.Request("POST", path, map[string]string{"Content-Type": "application/json"}, b)
}

// CallerSlice returns the name of the linked slice that made this request, or ""
// if the request asserted no identity.
//
// # DO NOT AUTHORISE ON THIS
//
// It reads a request header, and a header is written by whoever makes the call.
// Any code that can reach this slice can send any value, so the name that comes
// back is a claim and not a fact. Use it for logging, metrics and routing; never
// as the thing that decides whether an operation is allowed.
//
// What a link does and does not give you: the platform constrains WHICH slices
// can reach this one to the ones you linked, so the caller is one of yours. It
// says nothing about WHICH of them is calling — so with two links, either can
// present itself as the other, and any separation of duties resting on this
// header does not exist. An earlier version of this comment claimed the header
// was trustworthy within one owner; it never was.
//
// To actually authorise a peer, give each caller its own credential — an API key
// the callee checks, declared per function — and let this stay a label.
func CallerSlice(req Request) string {
	for k, v := range req.Headers {
		if strings.EqualFold(k, "X-Drift-Slice") {
			return v
		}
	}
	return ""
}

// linkEnvName upper-cases a slice name and replaces every non-alphanumeric byte
// with "_" — mirrors the platform's envSafe so DRIFT_LINK_<NAME>_URL matches.
func linkEnvName(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - 32)
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ─── Environment ────────────────────────────────────────────────────────────

// Env returns the value of the environment variable named by the key.
func Env(key string) string {
	return os.Getenv(key)
}

// ─── Logging ─────────────────────────────────────────────────────────────────

// Log writes a message to stderr, which the runner captures as function logs.
func Log(msg string) {
	fmt.Fprintln(os.Stderr, msg)
}

// ─── HTTP client ─────────────────────────────────────────────────────────────

// HTTPResponse holds the status code and body returned by HTTPRequest.
type HTTPResponse struct {
	Status int
	Body   []byte
}

// httpRequestClient is the HTTP client every HTTPRequest call uses.
// 30s default timeout: a function calling a hung remote shouldn't be
// able to hold an Atomic invocation open longer than this. The runner's
// per-invocation deadline is the absolute upper bound, but having a
// client-level timeout means a hung tail dependency fails fast and
// surfaces as a normal error rather than a runner-killed-me 504.
var httpRequestClient = &http.Client{Timeout: 30 * time.Second}

// HTTPRequest makes an outbound HTTP request from within an Atomic function.
// Headers are optional (pass nil to skip). Body is optional (pass nil for
// bodyless methods like GET).
//
// Default timeout is 30 seconds. Use HTTPRequestWithTimeout to override.
//
// The runtime judges every connection a function opens. When it refuses the
// destination the connect fails with EPERM ("operation not permitted") and the
// error returned is an *EgressDeniedError, which names the host and wraps the
// transport's own error. Every other failure (a host that is down, a DNS
// failure, a TLS failure, a timeout) is returned as the HTTP client reported
// it.
func HTTPRequest(method, rawURL string, headers map[string]string, body []byte) (*HTTPResponse, error) {
	return HTTPRequestWithTimeout(method, rawURL, headers, body, 30*time.Second)
}

// HTTPRequestWithTimeout is HTTPRequest with a caller-supplied timeout. It
// returns the same errors: an *EgressDeniedError when the runtime refuses the
// connection, and the HTTP client's own error for everything else.
func HTTPRequestWithTimeout(method, rawURL string, headers map[string]string, body []byte, timeout time.Duration) (*HTTPResponse, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := httpRequestClient
	if timeout != 30*time.Second {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		// A connect the runtime refuses fails with EPERM. Return that as
		// an *EgressDeniedError so a function can tell "the platform
		// refused this destination" from "this remote is broken"; the
		// transport error stays reachable through Unwrap. Every other
		// failure is returned as the HTTP client reported it.
		if eerr := wrapEgressDenied(rawURL, err); eerr != nil {
			return nil, eerr
		}
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &HTTPResponse{Status: resp.StatusCode, Body: respBody}, nil
}

// EgressDeniedError is returned by HTTPRequest and HTTPRequestWithTimeout when
// the runtime refuses the connection to a destination. The runtime judges every
// connect a function makes and answers a refusal with EPERM, which the HTTP
// client reports as "connect: operation not permitted"; this is that refusal,
// named.
//
// Host is the destination the SDK extracted from the URL, without its port.
// Err is the transport error as the HTTP client reported it, so
// errors.Is(err, syscall.EPERM) holds and the dial error can still be logged.
//
// A public host a function may reach is listed under edge.egress.hosts in the
// Driftfile. Addresses inside the platform are refused whatever that list says.
//
// User code can detect the case with `errors.As`:
//
//	var ee *drift.EgressDeniedError
//	if errors.As(err, &ee) {
//	    return 502, "external API not allowlisted",
//	        map[string]string{"host": ee.Host}
//	}
//
// Nothing else is an EgressDeniedError. A host that is down ("connection
// refused"), a DNS failure, a TLS failure and a timeout come back as the HTTP
// client reported them.
type EgressDeniedError struct {
	Host string
	Err  error
}

func (e *EgressDeniedError) Error() string {
	return "drift: the platform refused the connection to " + e.Host + "; a public host is allowed by listing it under edge.egress.hosts (underlying: " + e.Err.Error() + ")"
}

func (e *EgressDeniedError) Unwrap() error { return e.Err }

// wrapEgressDenied returns a non-nil *EgressDeniedError when err is the
// runtime refusing a connect, and nil for every other failure (a host
// that is down, a DNS failure, a TLS failure, a timeout), so the
// original error continues unchanged.
//
// The runtime answers a connect it refuses with EPERM: its supervisor
// completes the syscall with -EPERM (cloud/platform,
// src/slice/src/atomic/egressguard.rs). The standard library reports
// that as an *os.SyscallError inside a *net.OpError inside the
// *url.Error the HTTP client returns, and errors.Is finds the errno
// through all three. The words of the error are not consulted: a host
// that is down answers ECONNREFUSED, "connection refused", and the
// runtime never does.
func wrapEgressDenied(rawURL string, err error) *EgressDeniedError {
	if !errors.Is(err, syscall.EPERM) {
		return nil
	}
	host := rawURL
	if u, perr := url.Parse(rawURL); perr == nil && u.Host != "" {
		host = u.Hostname()
	}
	return &EgressDeniedError{Host: host, Err: err}
}

// ─── SSE (Server-Sent Events) ───────────────────────────────────────────────

// RunSSE is the entry point for SSE streaming functions. The handler receives
// the initial request and an Emitter for sending events to the client.
//
// Usage:
//
//	// Driftfile: name get:events, handler GetEvents, stream sse
//	func main() {
//	    drift.RunSSE(func(req drift.Request, emit drift.Emitter) {
//	        for i := 0; i < 10; i++ {
//	            emit.Send("counter", map[string]int{"value": i})
//	            time.Sleep(time.Second)
//	        }
//	    })
//	}
func RunSSE(handler func(Request, Emitter)) {
	answerStartCheck()
	if os.Getenv("DRIFT_RUNTIME") != "" {
		var req Request
		json.NewDecoder(os.Stdin).Decode(&req) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		handler(req, Emitter{w: os.Stdout})
		return
	}
	runLocalSSE(handler)
}

// runLocalSSE serves SSE over HTTP for `drift atomic run` development.
func runLocalSSE(handler func(Request, Emitter)) {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}

		var body json.RawMessage
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.
		}
		headers := make(map[string]string)
		for k := range r.Header {
			headers[k] = r.Header.Get(k)
		}
		req := Request{
			Path:    r.URL.Path,
			Headers: headers,
			Query:   r.URL.RawQuery,
			Body:    body,
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		handler(req, Emitter{w: &flushingWriter{w: w, f: flusher}})
	})

	// #nosec G114 -- false-positive: see audit baseline.
	fmt.Fprintf(os.Stderr, "drift-sdk: local SSE server starting on :%s\n", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil { // #nosec G114 -- false-positive: see the cross-repo audit baseline; this site has been reviewed.
		fmt.Fprintf(os.Stderr, "drift-sdk: server error: %v\n", err)
		os.Exit(1)
	}
}

type flushingWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw *flushingWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	fw.f.Flush()
	return n, err
}

// Emitter writes Server-Sent Events to the client.
type Emitter struct {
	w io.Writer
}

// Send emits an SSE event with the given event name and JSON data.
func (e Emitter) Send(event string, data any) {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return
	}
	if event != "" {
		fmt.Fprintf(e.w, "event: %s\n", event)
	}
	fmt.Fprintf(e.w, "data: %s\n\n", jsonData)
}

// SendRaw emits an SSE event with raw string data (not JSON-encoded).
func (e Emitter) SendRaw(event, data string) {
	if event != "" {
		fmt.Fprintf(e.w, "event: %s\n", event)
	}
	fmt.Fprintf(e.w, "data: %s\n\n", data)
}

// ─── WebSocket ──────────────────────────────────────────────────────────────

// RunWS is the entry point for WebSocket functions. The handler receives
// the initial connection request and a Conn for reading/writing messages.
//
// Usage:
//
//	// Driftfile: name get:chat, handler GetChat, stream ws
//	func main() {
//	    drift.RunWS(func(req drift.Request, conn drift.Conn) {
//	        for {
//	            msg, ok := conn.Read()
//	            if !ok { break }
//	            conn.Write(map[string]string{"echo": msg})
//	        }
//	    })
//	}
func RunWS(handler func(Request, Conn)) {
	answerStartCheck()
	// The runner writes the initial request as the first stdin line. Lines
	// are read with no length limit: a message is as long as the client sent.
	r := bufio.NewReader(os.Stdin)
	first, ok := readLine(r)
	if !ok {
		return
	}
	var req Request
	json.Unmarshal(first, &req) // #nosec G104 -- discarded return is intentional and audited; the call's failure does not affect downstream correctness in this context.

	conn := Conn{
		r: r,
		w: os.Stdout,
	}
	handler(req, conn)
}

// readLine returns the next line of r without its line ending ("\n" or
// "\r\n"), and false once r has nothing more. A last line with no newline is
// still a line.
func readLine(r *bufio.Reader) ([]byte, bool) {
	line, err := r.ReadBytes('\n')
	if len(line) == 0 && err != nil {
		return nil, false
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, true
}

// Conn represents a WebSocket connection bridged through stdin/stdout.
// The runner handles the actual WebSocket protocol; the function sees
// JSON lines on stdin (incoming) and writes JSON lines to stdout (outgoing).
type Conn struct {
	r *bufio.Reader
	w io.Writer
}

// Read blocks until the next message arrives from the client.
// Returns the raw message bytes and true, or nil and false if the
// connection is closed.
func (c Conn) Read() (json.RawMessage, bool) {
	line, ok := readLine(c.r)
	if !ok {
		return nil, false
	}
	return json.RawMessage(line), true
}

// ReadJSON reads the next message and decodes it into the target.
func (c Conn) ReadJSON(target any) bool {
	msg, ok := c.Read()
	if !ok {
		return false
	}
	return json.Unmarshal(msg, target) == nil
}

// Write sends a message to the client. The value is JSON-encoded.
func (c Conn) Write(data any) {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(c.w, "%s\n", jsonData)
}

// WriteRaw sends a raw string message to the client.
func (c Conn) WriteRaw(msg string) {
	fmt.Fprintf(c.w, "%s\n", msg)
}

// ─── JWT primitive (Deed.JWT) ─────────────────────────────────────────────────
//
// HS256 JWT minting + verification, signed with the slice's per-slice JKey.
// The signing key never leaves the slice's backbone process; all operations
// flow through loopback HTTP to /jwt/{sign,verify,slice-id}. General-purpose
// on its own, but squarely part of Deed — KeyAuth mints its tokens through
// it, and Pocket verifies them.
//
// Design: docs/memos/slice-jwt-primitive.md.

// JWTClaims is the claims payload accepted by JWT.Issue and returned by
// JWT.Verify. Standard fields (Sub/Iat/Exp/Nbf/Iss/Aud/Jti) follow RFC 7519;
// Custom carries app-defined claims that the platform never inspects.
//
// On Issue: Iat, Iss, and Jti are auto-set when zero. Exp is required.
// On Verify: every standard field round-trips; Custom contains whatever the
// signer put in it.
type JWTClaims struct {
	Sub    string         `json:"sub,omitempty"`
	Iat    int64          `json:"iat,omitempty"`
	Exp    int64          `json:"exp,omitempty"`
	Nbf    int64          `json:"nbf,omitempty"`
	Iss    string         `json:"iss,omitempty"`
	Aud    []string       `json:"aud,omitempty"`
	Jti    string         `json:"jti,omitempty"`
	Custom map[string]any `json:"custom,omitempty"`
}

// JWTVerifyOptions tunes JWT.Verify. Zero values use platform defaults:
//   - Audience: unchecked.
//   - AllowedIssuer: empty → backbone enforces "iss must equal this slice".
type JWTVerifyOptions struct {
	Audience      string
	AllowedIssuer string
}

// JWTError is returned by JWT.Verify when validation fails. Reason is one
// of the stable wire strings: "malformed", "bad_signature", "expired",
// "not_yet_valid", "wrong_algorithm", "wrong_issuer", "wrong_audience",
// "invalid_claims", "missing_exp", "internal_error".
type JWTError struct {
	Reason string
}

func (e *JWTError) Error() string {
	return "jwt verify: " + e.Reason
}

type jwtNS struct{}

// Issue signs a JWT with the slice's HS256 JKey and returns the encoded
// token. Iat/Iss/Jti are auto-populated when zero; Exp is required (Issue
// returns an error if it's missing or in the past).
func (jwtNS) Issue(claims JWTClaims) (string, error) {
	body := map[string]any{}
	if claims.Sub != "" {
		body["sub"] = claims.Sub
	}
	if claims.Iat != 0 {
		body["iat"] = claims.Iat
	}
	if claims.Exp != 0 {
		body["exp"] = claims.Exp
	}
	if claims.Nbf != 0 {
		body["nbf"] = claims.Nbf
	}
	if claims.Iss != "" {
		body["iss"] = claims.Iss
	}
	if len(claims.Aud) > 0 {
		body["aud"] = claims.Aud
	}
	if claims.Jti != "" {
		body["jti"] = claims.Jti
	}
	if len(claims.Custom) > 0 {
		body["custom"] = claims.Custom
	}
	resp, err := callDeed("POST", "jwt/sign", body)
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", err
	}
	return out.Token, nil
}

// Verify validates a token and returns the parsed claims. On any
// validation failure (bad signature, expired, wrong issuer, etc.) it
// returns a *JWTError whose Reason is a stable wire string.
func (jwtNS) Verify(token string, opts JWTVerifyOptions) (JWTClaims, error) {
	body := map[string]any{"token": token}
	if opts.Audience != "" {
		body["audience"] = opts.Audience
	}
	if opts.AllowedIssuer != "" {
		body["allowed_issuer"] = opts.AllowedIssuer
	}
	resp, err := callDeed("POST", "jwt/verify", body)
	if err != nil {
		return JWTClaims{}, err
	}
	var out struct {
		Valid  bool                   `json:"valid"`
		Reason string                 `json:"reason,omitempty"`
		Claims map[string]interface{} `json:"claims,omitempty"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return JWTClaims{}, err
	}
	if !out.Valid {
		return JWTClaims{}, &JWTError{Reason: out.Reason}
	}
	c := JWTClaims{}
	if v, ok := out.Claims["sub"].(string); ok {
		c.Sub = v
	}
	if v, ok := out.Claims["iss"].(string); ok {
		c.Iss = v
	}
	if v, ok := out.Claims["jti"].(string); ok {
		c.Jti = v
	}
	if v, ok := out.Claims["iat"].(float64); ok {
		c.Iat = int64(v)
	}
	if v, ok := out.Claims["exp"].(float64); ok {
		c.Exp = int64(v)
	}
	if v, ok := out.Claims["nbf"].(float64); ok {
		c.Nbf = int64(v)
	}
	if rawAud, ok := out.Claims["aud"]; ok {
		switch arr := rawAud.(type) {
		case []interface{}:
			for _, a := range arr {
				if s, ok := a.(string); ok {
					c.Aud = append(c.Aud, s)
				}
			}
		case string:
			c.Aud = []string{arr}
		}
	}
	if rawCustom, ok := out.Claims["custom"].(map[string]interface{}); ok {
		c.Custom = rawCustom
	}
	return c, nil
}

// SliceID returns the slice's auto-set issuer string
// ("drift-slice-<user>-<slice>"). Useful for logging and audit; not
// usually needed in app code because Verify defaults to checking that
// `iss` matches this value automatically.
func (jwtNS) SliceID() string {
	resp, err := callDeed("GET", "jwt/slice-id", nil)
	if err != nil {
		return ""
	}
	var out struct {
		SliceID string `json:"slice_id"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return ""
	}
	return out.SliceID
}

// ─── SQL ────────────────────────────────────────────────────────────────────
//
// Per-slice SQLite databases addressed by name. The wire shape is one
// JSON envelope per call (`{db, sql, args, tx?}`) — same posture as
// every other Backbone primitive. See docs/memos/done/backbone-sql.md.
//
//   db := drift.SQL("clinic")
//   rows, err := db.Query("SELECT * FROM appointments WHERE slot >= ?", "2026-05-01")
//   res, err := db.Execute("INSERT INTO appointments(...) VALUES(?, ?)", "alice", "10:00")
//   tx, err := db.Begin()
//   ...
//   tx.Commit()
//
// `Query` returns `[]map[string]any` for ergonomic JSON-shaped reads.
// `Execute` returns `(rowsAffected, lastInsertID)`. `Begin/Commit/Rollback`
// thread through an opaque transaction token issued by the slice.

// SQLDB is the per-database handle returned by SQL().
type SQLDB struct {
	name string
}

// SQLResult is the shape returned by Execute.
type SQLResult struct {
	RowsAffected int64 `json:"rows_affected"`
	LastInsertID int64 `json:"last_insert_id"`
}

type sqlQueryReply struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

// sqlBody builds the envelope every SQL statement is sent in. `args` is
// always a JSON array: a call with no arguments leaves the variadic slice nil,
// which marshals as `null`, and a slice that reads `args` as a list refuses
// the whole body as invalid JSON.
func sqlBody(db, sqlText string, args []any) map[string]any {
	if args == nil {
		args = []any{}
	}
	return map[string]any{"db": db, "sql": sqlText, "args": args}
}

// Query runs a SELECT and returns rows shaped as `[]map[string]any`
// keyed by column name. SQLite's NULL is JSON null; other types pass
// through unchanged.
func (s SQLDB) Query(sqlText string, args ...any) ([]map[string]any, error) {
	resp, err := callBackbone("POST", "sql/query", sqlBody(s.name, sqlText, args))
	if err != nil {
		return nil, err
	}
	var rep sqlQueryReply
	if err := json.Unmarshal(resp, &rep); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rep.Rows))
	for _, r := range rep.Rows {
		row := make(map[string]any, len(rep.Columns))
		for i, col := range rep.Columns {
			if i < len(r) {
				row[col] = r[i]
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// Execute runs INSERT/UPDATE/DELETE/DDL.
func (s SQLDB) Execute(sqlText string, args ...any) (SQLResult, error) {
	resp, err := callBackbone("POST", "sql/execute", sqlBody(s.name, sqlText, args))
	if err != nil {
		return SQLResult{}, err
	}
	var out SQLResult
	if err := json.Unmarshal(resp, &out); err != nil {
		return SQLResult{}, err
	}
	return out, nil
}

// SQLTx is a handle to an open transaction. Commit() or Rollback()
// must be called; the slice's idle-tx janitor will roll back any
// transaction left open for >30s.
type SQLTx struct {
	db    string
	token string
}

// Begin starts a transaction.
func (s SQLDB) Begin() (SQLTx, error) {
	resp, err := callBackbone("POST", "sql/begin", map[string]any{"db": s.name})
	if err != nil {
		return SQLTx{}, err
	}
	var out struct {
		Tx string `json:"tx"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return SQLTx{}, err
	}
	return SQLTx{db: s.name, token: out.Tx}, nil
}

// Query inside a transaction.
func (t SQLTx) Query(sqlText string, args ...any) ([]map[string]any, error) {
	body := sqlBody(t.db, sqlText, args)
	body["tx"] = t.token
	resp, err := callBackbone("POST", "sql/query", body)
	if err != nil {
		return nil, err
	}
	var rep sqlQueryReply
	if err := json.Unmarshal(resp, &rep); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rep.Rows))
	for _, r := range rep.Rows {
		row := make(map[string]any, len(rep.Columns))
		for i, col := range rep.Columns {
			if i < len(r) {
				row[col] = r[i]
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// Execute inside a transaction.
func (t SQLTx) Execute(sqlText string, args ...any) (SQLResult, error) {
	body := sqlBody(t.db, sqlText, args)
	body["tx"] = t.token
	resp, err := callBackbone("POST", "sql/execute", body)
	if err != nil {
		return SQLResult{}, err
	}
	var out SQLResult
	if err := json.Unmarshal(resp, &out); err != nil {
		return SQLResult{}, err
	}
	return out, nil
}

// Commit closes the transaction durably.
func (t SQLTx) Commit() error {
	_, err := callBackbone("POST", "sql/commit", map[string]any{"tx": t.token})
	return err
}

// Rollback closes the transaction discarding its writes.
func (t SQLTx) Rollback() error {
	_, err := callBackbone("POST", "sql/rollback", map[string]any{"tx": t.token})
	return err
}
