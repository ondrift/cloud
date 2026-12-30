# The Drift SDK

The SDK is what user-written code imports to talk to [Drift](https://ondrift.eu). It exists in six languages — **Go, Python, Node.js, Ruby, PHP, and Rust** — and every one exposes the same API surface, follows the same wire protocol, and provides the same local-development experience. This repository (`github.com/ondrift/cloud/sdk`) is the single authoritative source for all six; one tag per release versions them together.

## Contents

- [Install](#install)
- [Writing a function](#writing-a-function)
- [How a deployed function is served](#how-a-deployed-function-is-served)
- [API Reference](#api-reference)
  - [Go](#go)
  - [Python](#python)
  - [Node.js](#nodejs)
  - [Ruby](#ruby)
  - [PHP](#php)
  - [Rust](#rust)
- [License](#license)

---

## Install

No version is pinned anywhere: name the SDK without one and every build takes the newest release. Go reads it from the release tags; the others take the repository's default branch, which stands at the newest SDK release.

```bash
# Go: name the module itself, not a path inside it
go get github.com/ondrift/cloud/sdk@latest      # then: import drift "github.com/ondrift/cloud/sdk/go"
```
```text
# Python (requirements.txt)
drift-sdk @ git+https://github.com/ondrift/cloud.git#subdirectory=sdk/python
```
```bash
# Node.js
npm i "github:ondrift/cloud"
```
```ruby
# Ruby (Gemfile): glob locates the gemspec
gem "drift-sdk", git: "https://github.com/ondrift/cloud", glob: "sdk/ruby/*.gemspec"
```
```bash
# PHP: @dev, because composer finds the SDK as a branch
composer config repositories.drift vcs https://github.com/ondrift/cloud
composer require "ondrift/sdk:*@dev"
```
```toml
# Rust (Cargo.toml)
drift-sdk = { git = "https://github.com/ondrift/cloud" }
```

---

## Writing a function

A Drift Atomic function is a **named handler your project's Driftfile declares**. Nothing in the source marks it — the CLI reads the manifest and generates the program's entry point, so you don't write `main()` or call `run()` yourself. That holds in all six languages, Ruby included: the generated wrapper requires your file and then calls `run()` itself, so a `run()` in your own file is executed at import time and reads the request before the wrapper can.

- **Declaration** — a `function` block in one of the Driftfile's backends, labelled with its method and route (`function "POST /items"`, or `function "QUEUE orders"` for a queue consumer), naming the `handler` that serves it and the `memory` it books. Path params use `:name`, and a route starts with a fixed word.
- **Arguments** — `(req)` for a request with no body (GET); `(body, req)` when there's a request body or queue payload.
- **Return** — `(status, message, payload)`: a tuple in Go/Python/Rust, an array in Node/Ruby/PHP. An optional 4th `headers` map rides with it in every language except Rust, whose tuple is fixed at three so that a fourth value cannot stop existing handlers compiling; there, call `drift_sdk::set_response_header(name, value)` and the return stays three.
- **Request** — read path params from `req.params`, query from `req.query`, headers from `req.headers`, raw body from `req.body`. On a slice, `req.path` is what follows `/api/`, with no leading slash (`items/42`); under `drift atomic run` it is the local request's path, with its slash.
- **Response format** — a function's `response` is `envelope` (the default: `{status, message, payload}`), `json` (the payload is the whole body) or `raw` (the payload is base64, written as bytes). `drift atomic run` writes replies the same way.
- **Streaming** — set `stream = "sse"` or `stream = "ws"` on the function. The function writes its stream to standard output; the generated entry point passes the handler no extra `emit` or `conn` argument.

```hcl
atomic {
  backend "api" {
    function "POST /reviewer/decision/:id" {
      handler = "PostReviewerDecisionId"
      memory  = "32MiB"
    }
  }
}
```

Everything stateful lives under the **Backbone** namespace — the *B* of the sacred A·B·C triad and the **sole entrypoint** for state. Nothing stateful sits at the top level. Backbone groups secrets, key/value cache, NoSQL documents, queues, blobs, locks, relational `sql(name)`, and realtime channels — all shown per-language below. Identity lives under a separate **Deed** namespace instead — a peer pillar, not a Backbone primitive, reached at its own `DEED_URL` — grouping passwordless **KeyAuth** (Ed25519 device-key auth), general-purpose **JWT** sign/verify, the zero-knowledge **Vault** (recovery store), **Link** (multi-device attestation/enrollment/revocation), and **Pocket** (E2EE per-identity app data). Cross-slice calling lives under **Edge**: `edge.slice(name)` calls another slice of the same owner that this slice links to under `edge.links` in the Driftfile. The old top-level `slice(name)` is a deprecated alias that returns the same client, and `callerSlice(req)` stays at the top level. Edge is inter-slice networking — not Backbone, and not the same thing as Deed's `Link` (which enrolls a device for one identity, not a slice-to-slice call).

```hcl
edge {
  links = ["billing", "docs"]
}
```

A call to a slice that is not linked fails before any network I/O with `drift: slice "billing" is not linked: declare it under edge.links in the Driftfile`. The call carries this slice's identity in `X-Drift-Slice` only when the runtime supplies one, and a caller's own `X-Drift-Slice` never overrides it. `callerSlice(req)` reads that header, which any caller can write, so it is a label for logging and routing and authorises nothing.

---

## How a deployed function is served

A deployed function is a process the slice starts and talks to over stdin and stdout, and the slice sets `DRIFT_RUNTIME` in its environment: a process that finds it set serves calls and does not start the local development server. In Go, Rust, Ruby and PHP the generated wrapper hands the handler to the SDK's run entry (`genmain.Serve`, `drift_sdk::run`, `Drift.run`, `\Drift\run`), and this section is that entry's contract. Python and Node are served by the slice's language server, which imports the function and calls its handler, so the SDK's run entry is not on their path and this section does not apply to them.

- **The envelope.** One JSON object on one line. `path`, `headers`, `query` and `body` are the request, and `params` and `route_pattern` are there when the route has them. Three members carry the call's own state, and each is left out when the slice has nothing to put in it: `tmpdir`, `secrets` (name to current value) and `secrets_previous` (name to the value a rotation replaced, while its grace window is open).
- **The one line out.** Exactly one line per envelope: `status`, `message` and `payload`, plus `headers` when the handler set response headers and, on Linux, `rss_bytes`, a positive count of the process's peak resident bytes. The line ends with a newline.
- **One process, many calls.** A warm worker reads an envelope, answers it and waits for the next one. The slice sends the next envelope only after it has read the reply, and it retires a worker after a bounded number of calls or when it has been idle too long; that bound is the slice's. A call is whatever the process holds when the handler runs, so before each handler runs:
  - `TMPDIR` and `HOME` are the envelope's `tmpdir`, an absolute path the slice made for this call and removes after it;
  - `DRIFT_SECRET_<NAME>` (the secret's name in upper case) holds each carried secret's current value, and `DRIFT_SECRET_<NAME>_PREVIOUS` each carried previous value;
  - a variable the process set for an earlier call is removed when the envelope no longer carries its secret, or its previous value.
- **Where handler output goes.** Whatever a handler prints to stdout reaches stderr, which is the function's log. Standard output carries reply lines and nothing else: the slice retires a worker over any other line.
- **How it ends.** Closing stdin ends the process with status 0. A trigger's or a cron's spawn runs the same program and sends one envelope with no trailing newline, then closes stdin: it gets one reply and exit status 0. A handler that raises or panics ends the process with a non-zero status and writes nothing more, so the slice sees the pipe close, reports how the process ended from its exit status and stderr, and gives the next call a fresh worker.

The slice's side is `src/slice/src/atomic/warmpool.rs` and `protocol.rs` in `cloud/platform`. The test of this section is `sdk/conformance/expected.json`, under `"$loop"`: a controller (`sdk/conformance/loop_check.py`) starts a small program per language through its run entry and holds it to these cases, and `sdk/conformance/run.sh` runs them with the other conformance cases. PHP's entry loops: `\Drift\run` serves many calls from one process, and the SDK exposes `\Drift\LOOP_PROTOCOL` (`1`) for the CLI to find. PHP cannot move the response stream off the `STDOUT` constant, so a handler's `echo` and `print` are caught by an output buffer and written to stderr, and PHP's warnings, notices and an uncaught exception are sent to stderr by configuration; a handler that writes to the `STDOUT` constant itself puts a stray line on the response stream, which the slice reads as the reply, fails that call on and retires the worker over. `TMPDIR`, `HOME` and the `DRIFT_SECRET_` variables are set for each call in `getenv()`, `$_ENV` and `$_SERVER` together. PHP resolves its temporary directory once and keeps the answer, so `sys_get_temp_dir()`, `tempnam()` and `tmpfile()` use a directory the worker made for itself when it started, which is emptied after every call and removed when the worker ends: a file written there in one call is not readable by the next, while `TMPDIR` and `HOME` name the envelope's directory for the call. Rust's entry loops: `drift_sdk::run` serves many calls from one process, and the crate exposes `pub const LOOP_PROTOCOL: u32 = 1` for the CLI to find. A Rust handler's `println!` reaches stderr, because the response stream is a duplicate of fd 1 made before the first handler runs, and a handler must not leave a thread running that reads the environment, since the next envelope's `TMPDIR` and secrets replace the values under it. A language whose loop is not built yet is on that section's `pending` list. A pending language that fails is reported and does not fail the run; one that passes fails it until the entry is removed, so the list only ever names languages that still do not loop.

Ruby's entry loops: `Drift.run` serves many calls from one process, and the gem exposes `Drift::LOOP_PROTOCOL = 1` for the CLI to find. A Ruby handler's `puts`, `print` and `$stdout.write` reach stderr, because the response stream is a duplicate of fd 1 made before the first handler runs and fd 1 is then pointed at stderr, which also catches a native extension that writes the descriptor itself. The wrapper's top level (bundler, the require of the function's module) runs once per process, so module-level state in a function survives until the slice retires the worker: a function must not rely on it being fresh, and must not leave a thread running that reads `ENV`, since the next envelope's `TMPDIR`, `HOME` and secrets replace the values under it. The SDK's own test is `sdk/ruby/loop_test.rb`.

The start check. Before a deploy replaces the function that serves, the slice can start the new version once to learn that it starts: it sets `DRIFT_INVOKE=probe1`, gives the process a closed stdin and runs the function's entry point as a process of its own. The entry must write exactly one line, `{"hello":{"proto":"drift-probe","v":1}}` and a newline, to the stream it answers requests on, flush it and exit with status 0, before it reads stdin and without ever calling the handler, because a handler writes to databases and sends mail. That holds in all six languages, Python and Node included: the check starts the function's wrapper, which calls their `run`, even though the slice's language server serves their calls. The entries are `genmain.Serve`, `drift.Run`, `drift.RunSSE` and `drift.RunWS` in Go, and `run`, `run_sse` and `run_ws` in the others (`runSSE` and `runWS` in Node). Each SDK names the version it answers in a constant, `drift.ProbeProtocol` in Go, `PROBE_PROTOCOL` in Python, Node and Rust (`drift_sdk::PROBE_PROTOCOL`), `Drift::PROBE_PROTOCOL` in Ruby and `\Drift\PROBE_PROTOCOL` in PHP, all `1`: a deploy declares the check by that number and the slice checks only a function that declared one, so an older SDK is never mistaken for a broken function, and a later version is a new `DRIFT_INVOKE` value that this one never answers. The platform owns the definition (`src/slice/src/atomic/protocol.rs` in `cloud/platform`, "The start check"); the SDKs repeat its literals and each tests against its own copy, in `sdk/python/probe_test.py`, `sdk/node/probe_test.js`, `sdk/ruby/probe_test.rb`, `sdk/php/probe_test.php`, `sdk/go/probe_test.go` with `sdk/go/genmain/genmain_test.go`, and `sdk/rust/tests/probe.rs`. `sdk/conformance/expected.json`, under `"$probe"`, holds all six to the same cases (`sdk/conformance/probe_check.py`, run by `run.sh`), and a language with no probe program, or an SDK that does not answer, fails the run.

---

## API Reference

The Backbone and Deed primitives are each identical across languages; every section shows that language's idiomatic form. Reach state through `drift.Backbone` (Go), `drift.backbone` (Python/Node), `Drift::Backbone` (Ruby), `\Drift\Backbone\…` (PHP), `drift_sdk::backbone` (Rust); reach identity through the parallel `Deed` / `deed` / `Drift::Deed` / `\Drift\Deed\…` / `drift_sdk::deed` namespace — never the top level; reach a linked slice through `drift.Edge.Slice` (Go), `drift.edge.slice` (Python/Node), `Drift::Edge.slice` (Ruby), `\Drift\Edge\slice` (PHP), `drift_sdk::edge::slice` (Rust).

### Go

```go
import drift "github.com/ondrift/cloud/sdk/go"
```

```go
// Declared in the Driftfile as: name post:reviewer/decision/:id, handler PostReviewerDecisionId
func PostReviewerDecisionId(body RequestBody, req drift.Request) (int, string, any, map[string]string) {
    id := strings.TrimSpace(req.Params["id"])
    if id == "" {
        return 400, "Bad Request", map[string]string{"error": "id required"}, nil
    }
    return 200, "OK", map[string]any{"id": id, "action": body.Action}, nil
}
// GET handlers take just (req drift.Request).
```

**Backbone** — the sole entrypoint for state (`drift.Backbone.*`)
```go
drift.Backbone.Secret.Get("API_KEY")                           // .Set(k, v), .Delete(k)
c := drift.Backbone.NoSQL.Collection("orders")
c.Insert(doc); c.Get(id); c.Read(key); c.List(filter); c.Delete(key); c.Drop()
drift.Backbone.Cache.Set("k", v, 60); drift.Backbone.Cache.Get("k")        // ttl seconds
id, err := drift.Backbone.Queue("q").Push(m); drift.Backbone.Queue("q").Pop()   // .Peek(), .Len(); Pop/Peek return the pushed body, nil when empty
drift.Backbone.Blob.Put("k", data, "image/png"); drift.Backbone.Blob.Get("k")
drift.Backbone.Lock.Acquire("r", 30); drift.Backbone.Lock.Release("r", token)
drift.Backbone.SQL("clinic").Query("SELECT …", args)           // .Execute(…), .Begin() (transactions)
drift.Backbone.Realtime.Channel("events").Publish(msg)         // fan-out → WS subscribers at /realtime/events; .Presence()
```

**Deed** — identity, a peer pillar, not Backbone (`drift.Deed.*`)
```go
drift.Deed.KeyAuth.Challenge(pubkey); drift.Deed.KeyAuth.Verify(pubkey, sig, "my-app")  // passwordless Ed25519 → this slice's JWT
drift.Deed.JWT.Issue(drift.JWTClaims{Sub: "alice"}); drift.Deed.JWT.Verify(tok, drift.JWTVerifyOptions{})
drift.Deed.Vault.Put(uid, blob); drift.Deed.Vault.Get(uid)                 // zero-knowledge recovery store, dedicated routes
drift.Deed.Link.Begin(pubkey); drift.Deed.Link.Attest(identity, sid, attestingPubkey, sig)
drift.Deed.Link.Complete(sid); drift.Deed.Link.Revoke(identity, targetPubkey, revokingPubkey, sig)
drift.Deed.Pocket.Set(token, "k", blob); drift.Deed.Pocket.Get(token, "k")  // every call takes the bearer token explicitly
// Edge — calls to slices linked under edge.links (drift.Slice is the deprecated alias):
drift.Edge.Slice("c12").Post("/api/events", body); drift.Edge.Slice("c12").Get("/x")
// Top-level (NOT Backbone, NOT Deed) — utilities:
drift.CallerSlice(req)                                          // name of the linked slice that called you ("" if not via a link); a label, never authorisation
drift.Log("msg"); drift.HTTPRequest("GET", url, nil, nil)      // HTTPRequestWithTimeout to override 30s
```

### Python

```python
import drift   # requires Python 3.9+
```

```python
# Declared in the Driftfile as: name post:submit, handler post_submit
def post_submit(body, req):
    if not body.get("permit_type"):
        return 400, "Bad Request", {"error": "permit_type is required"}
    return 200, "OK", {"ok": True}
# GET handlers take just (req).
```

**Backbone** — the sole entrypoint for state (`drift.backbone.*`)
```python
drift.backbone.secret.get("API_KEY")                          # .set(k, v), .delete(k)
c = drift.backbone.nosql.collection("orders")
c.insert(doc); c.get(id); c.read(key); c.list(filter); c.delete(key); c.drop()
drift.backbone.cache.set("k", v, 60); drift.backbone.cache.get("k"); drift.backbone.cache.delete("k")
drift.backbone.queue("q").push(m); drift.backbone.queue("q").pop()    # push returns the id; .peek(), .len(); pop/peek return the pushed body, None when empty; a refusal raises drift.BackboneError (an HTTPError)
drift.backbone.blob.put("k", data); drift.backbone.blob.get("k")               # get returns bytes: .decode() text, json.loads() JSON
drift.backbone.lock.acquire("r", ttl=30); drift.backbone.lock.release("r", token)
db = drift.backbone.sql("clinic"); db.query("SELECT …", args)  # .execute(…), .begin()
drift.backbone.realtime.channel("events").publish(msg)        # fan-out → WS subscribers at /realtime/events; .presence()
```

**Deed** — identity, a peer pillar, not Backbone (`drift.deed.*`)
```python
drift.deed.keyauth.challenge(pubkey); drift.deed.keyauth.verify(pubkey, sig, "my-app")
drift.deed.jwt.issue({"sub": "alice"}); drift.deed.jwt.verify(tok)              # raises drift.JWTError
drift.deed.vault.put(uid, blob); drift.deed.vault.get(uid)                     # zero-knowledge recovery store, dedicated routes
drift.deed.link.begin(pubkey); drift.deed.link.attest(identity, sid, attesting_pubkey, sig)
drift.deed.link.complete(sid); drift.deed.link.revoke(identity, target_pubkey, revoking_pubkey, sig)
drift.deed.pocket.set(token, "k", blob); drift.deed.pocket.get(token, "k")     # every call takes the bearer token explicitly
# Edge — calls to slices linked under edge.links (drift.slice is the deprecated alias):
drift.edge.slice("c12").post("/api/events", body); drift.edge.slice("c12").get("/x")
# Top-level (NOT Backbone, NOT Deed) — utilities:
drift.caller_slice(req)
drift.log("msg"); drift.http_request("GET", url, timeout=30)
```

### Node.js

```js
const drift = require("@ondrift/sdk");   // requires Node.js 18+
```

```js
// Declared in the Driftfile as: name get:status/:token, handler getStatusToken
async function getStatusToken(req) {
  const token = (req.params && req.params.token) || "";
  if (!token) return [400, "Bad Request", { error: "token required" }];
  return [200, "OK", { token }];
}
module.exports = { getStatusToken };   // export the handler for the CLI wrapper
```

**Backbone** — the sole entrypoint for state (`drift.backbone.*`; calls are `async` — `await` them)
```js
await drift.backbone.secret.get("API_KEY");                   // .set(k, v), .delete(k)
const c = drift.backbone.nosql.collection("orders");
await c.insert(doc); await c.get(id); await c.read(key); await c.list(filter); await c.delete(key); await c.drop();
await drift.backbone.cache.set("k", v, 60); await drift.backbone.cache.get("k"); await drift.backbone.cache.delete("k");
await drift.backbone.queue("q").push(m); await drift.backbone.queue("q").pop();   // push resolves to the id; .peek(), .len(); pop/peek return the pushed body, null when empty
await drift.backbone.blob.put("k", data); await drift.backbone.blob.get("k");
await drift.backbone.lock.acquire("r", 30); await drift.backbone.lock.release("r", token);
const db = drift.backbone.sql("clinic"); await db.query("SELECT …", args);   // .execute(…), .begin()
await db.query("SELECT …", args, { timeoutMs: 3000, signal });   // a time limit and an AbortSignal, on every SQL call; ended this way, the statement may still have run
await drift.backbone.realtime.channel("events").publish(msg); // fan-out → WS subscribers at /realtime/events; .presence()
```

**Deed** — identity, a peer pillar, not Backbone (`drift.deed.*`; calls are `async` — `await` them)
```js
await drift.deed.keyauth.challenge(pubkey); await drift.deed.keyauth.verify(pubkey, sig, "my-app");
await drift.deed.jwt.issue({ sub: "alice" }); await drift.deed.jwt.verify(tok);   // throws drift.JWTError
await drift.deed.vault.put(uid, blob); await drift.deed.vault.get(uid);          // zero-knowledge recovery store, dedicated routes
await drift.deed.link.begin(pubkey); await drift.deed.link.attest(identity, sid, attestingPubkey, sig);
await drift.deed.link.complete(sid); await drift.deed.link.revoke(identity, targetPubkey, revokingPubkey, sig);
await drift.deed.pocket.set(token, "k", blob); await drift.deed.pocket.get(token, "k");  // every call takes the bearer token explicitly
// Edge — calls to slices linked under edge.links (drift.slice is the deprecated alias):
await drift.edge.slice("c12").post("/api/events", body); await drift.edge.slice("c12").get("/x");
// Top-level (NOT Backbone, NOT Deed) — utilities:
drift.callerSlice(req);
drift.log("msg"); await drift.httpRequest("GET", url);                  // { timeoutMs } 5th arg
```

### Ruby

```ruby
require "drift"   # requires Ruby 3.0+
```

```ruby
# Declared in the Driftfile as: name get:reviewer/queue, handler get_reviewer_queue
def get_reviewer_queue(req)
  rows = Drift::Backbone::Nosql.collection("submissions").list
  [200, "OK", { "count" => rows.length }]   # a 3-element ARRAY, not a hash
end
# No Drift.run here: the generated wrapper calls it.
```

**Backbone** — the sole entrypoint for state (`Drift::Backbone::*`)
```ruby
Drift::Backbone::Secret.get("API_KEY")                        # .set(k, v), .delete(k)
c = Drift::Backbone::Nosql.collection("orders")
c.insert(doc); c.get(id); c.list(filter)
Drift::Backbone::Cache.get("k"); Drift::Backbone::Cache.set("k", v, ttl: 60)
Drift::Backbone.queue("q").push(m); Drift::Backbone.queue("q").pop   # push returns the id; .peek, .len; pop/peek return the pushed body, nil when empty
Drift::Backbone::Blob.put("k", data, content_type: "image/png"); Drift::Backbone::Blob.get("k")
Drift::Backbone::Lock.acquire("r", ttl: 30); Drift::Backbone::Lock.release("r", token)
db = Drift::Backbone.sql("clinic"); db.query("SELECT …", args)   # .execute(…), .transaction { |tx| … }
Drift::Backbone::Realtime.channel("events").publish(msg)      # fan-out → WS subscribers at /realtime/events; .presence
```

**Deed** — identity, a peer pillar, not Backbone (`Drift::Deed::*`)
```ruby
Drift::Deed::KeyAuth.challenge(pubkey); Drift::Deed::KeyAuth.verify(pubkey, sig, "my-app")
Drift::Deed::JWT.issue(sub: "alice", exp: Time.now.to_i + 3600); Drift::Deed::JWT.verify(tok)   # raises Drift::DeedError
Drift::Deed::Vault.put(uid, blob); Drift::Deed::Vault.get(uid)                 # zero-knowledge recovery store, dedicated routes
Drift::Deed::Link.begin(pubkey); Drift::Deed::Link.attest(identity, sid, attesting_pubkey, sig)
Drift::Deed::Link.complete(sid); Drift::Deed::Link.revoke(identity, target_pubkey, revoking_pubkey, sig)
Drift::Deed::Pocket.set(token, "k", blob); Drift::Deed::Pocket.get(token, "k")  # every call takes the bearer token explicitly
# Edge — calls to slices linked under edge.links (Drift.slice is the deprecated alias):
Drift::Edge.slice("c12").post("/api/events", body); Drift::Edge.slice("c12").get("/x")
# Top-level (NOT Backbone, NOT Deed) — utilities:
Drift.caller_slice(req)
Drift.log("msg"); Drift.http_request("GET", url, timeout: 30)
```

> The local-dev server uses `webrick` (lazy-required; Ruby 3.0+ dropped it from stdlib). Add `gem "webrick"` to your Gemfile if needed.

### PHP

```php
// installed via Composer → \Drift\… is autoloaded (requires PHP 8.1+)
```

```php
<?php
// Declared in the Driftfile as: name queue:notify, handler queue_notifier
function queue_notifier($body, $req = null) {
    $id = is_array($body) ? ($body['submission_id'] ?? '') : '';
    if ($id === '') return [200, 'OK', ['ok' => false]];
    return [200, 'OK', ['ok' => true]];
}
// HTTP handlers take ($req) for GET, ($body, $req) when there's a body.
```

**Backbone** — the sole entrypoint for state (`\Drift\Backbone\…`)
```php
\Drift\Backbone\Secret::get('API_KEY');                       // ::set($k, $v), ::delete($k)
$c = \Drift\Backbone\Nosql::collection('orders');
$c->insert($doc); $c->get($id); $c->read($key); $c->list($filter); $c->delete($key); $c->drop();
\Drift\Backbone\Cache::set('k', $v, 60); \Drift\Backbone\Cache::get('k'); \Drift\Backbone\Cache::delete('k');
\Drift\Backbone\queue('q')->push($m); \Drift\Backbone\queue('q')->pop();   // push returns the id; ->peek(), ->len(); pop/peek return the pushed body, null when empty
\Drift\Backbone\Blob::put('k', $data); \Drift\Backbone\Blob::get('k');
\Drift\Backbone\Lock::acquire('r', 30); \Drift\Backbone\Lock::release('r', $token);
$db = \Drift\Backbone\sql('clinic'); $db->query('SELECT …', $args);   // ->execute(…), ->transaction(fn($tx)=>…)
\Drift\Backbone\Realtime::channel('events')->publish($msg);   // fan-out → WS subscribers at /realtime/events; ->presence()
```

**Deed** — identity, a peer pillar, not Backbone (`\Drift\Deed\…`)
```php
\Drift\Deed\KeyAuth::challenge($pubkey); \Drift\Deed\KeyAuth::verify($pubkey, $sig, 'my-app');
\Drift\Deed\JWT::issue(['sub' => 'alice']); \Drift\Deed\JWT::verify($tok);     // throws \Drift\JWTError
\Drift\Deed\Vault::put($uid, $blob); \Drift\Deed\Vault::get($uid);            // zero-knowledge recovery store, dedicated routes
\Drift\Deed\Link::begin($pubkey); \Drift\Deed\Link::attest($identity, $sid, $attestingPubkey, $sig);
\Drift\Deed\Link::complete($sid); \Drift\Deed\Link::revoke($identity, $targetPubkey, $revokingPubkey, $sig);
\Drift\Deed\Pocket::set($token, 'k', $blob); \Drift\Deed\Pocket::get($token, 'k');   // list_keys($token) — `list` is a PHP language construct
// Edge — calls to slices linked under edge.links (\Drift\slice is the deprecated alias):
\Drift\Edge\slice('c12')->post('/api/events', $body); \Drift\Edge\slice('c12')->get('/x');
// Top-level (NOT Backbone, NOT Deed) — utilities:
\Drift\caller_slice($req);
\Drift\log('msg'); \Drift\http_request('GET', $url);
```

### Rust

```toml
[dependencies]
drift-sdk  = { git = "https://github.com/ondrift/cloud" }
serde_json = "1"
```

```rust
use drift_sdk::{self as drift, Value};
use serde_json::json;

// Declared in the Driftfile as: name queue:validate, handler queue_validator
pub fn queue_validator(body: Value, _req: Value) -> (i64, &'static str, Value) {
    let id = body.get("submission_id").and_then(|v| v.as_str()).unwrap_or("");
    if id.is_empty() {
        return (200, "OK", json!({ "ok": false }));
    }
    (200, "OK", json!({ "ok": true }))
}
```

**Backbone** — the sole entrypoint for state (`drift_sdk::backbone::*`)
```rust
use drift_sdk::backbone::{secret, cache, nosql, queue, blob, lock, sql, realtime};
secret::get("API_KEY");                                       // panics when the function has none by that name; try_get -> Result; set(k, v), delete(k)
let c = nosql::collection("orders");
c.insert(doc); c.get(id); c.read(key); c.list(Some(filter)); c.delete(key); c.drop();
cache::set("k", v, 60); cache::get("k"); cache::delete("k");
queue("q").push(m); queue("q").pop();                         // push -> Option<id>; try_push, try_pop, peek, len -> Result; pop/peek give the pushed body
blob::put("k", &data, Some("image/png")); blob::get("k");
lock::acquire("r", 30); lock::release("r", &token);
let db = sql("clinic"); db.query("SELECT …", &args);         // .execute(…), .begin(); every SQL call -> Result, a transaction's commit() and rollback() too
realtime::channel("events").publish(msg);                    // fan-out → WS subscribers at /realtime/events; .presence()
```

**Deed** — identity, a peer pillar, not Backbone (`drift_sdk::deed::*`)
```rust
use drift_sdk::deed::{keyauth, jwt, vault, link, pocket};
keyauth::challenge(&pubkey); keyauth::verify(&pubkey, &sig, "my-app");
jwt::issue(claims); jwt::verify(&tok, None, None);                     // -> Result<Value, jwt::JWTError>
vault::put(uid, blob); vault::get(uid);                                // zero-knowledge recovery store, dedicated routes -> Result<_, deed::DeedError>
link::begin(&pubkey); link::attest(&identity, &sid, &attesting_pubkey, &sig);
link::complete(&sid); link::revoke(&identity, &target_pubkey, &revoking_pubkey, &sig);
pocket::set(&token, "k", blob); pocket::get(&token, "k");              // every call takes the bearer token explicitly
// Edge — calls to slices linked under edge.links (drift_sdk::slice is the deprecated alias):
drift_sdk::edge::slice("c12").post("/api/events", Some(body)); drift_sdk::edge::slice("c12").get("/x");
// Top-level (NOT Backbone, NOT Deed) — utilities:
drift_sdk::caller_slice(&req);
drift_sdk::log("msg"); drift_sdk::http_request("GET", url, None, None);
```

> `ureq v2` is the maintained line we use today; `ureq v3` (2025) isn't a drop-in upgrade — re-evaluate when its API stabilises.

> **Outbound HTTPS is opt-in.** By default the SDK is pure Rust (`http_request` does plain HTTP), so a Rust function cross-compiles to the runner with **just rustup — no C toolchain**. To call `https://` URLs, enable the `tls` feature:
> ```toml
> drift-sdk = { git = "https://github.com/ondrift/cloud", features = ["tls"] }
> ```
> That pulls `ring` (C/assembly), so deploying then needs a C cross-toolchain — install [`zig`](https://ziglang.org) and `cargo install cargo-zigbuild`, or a musl cross-gcc. Calling `https://` without the feature returns a clear error rather than failing silently.

---

## License

MIT — see [`LICENSE`](LICENSE).

---

*This is the single source of truth for all six SDKs. Any change to the public API surface of any language MUST update the matching section above in the same change. Last verified 2026-10-04 — all six languages namespaced under `Backbone` (sole entrypoint for state: Secret/NoSQL/Cache/Queue/Blob/Lock/SQL/Realtime), the parallel `Deed` (identity: KeyAuth/JWT/Vault/Link/Pocket — a peer pillar, not a Backbone primitive), and `Edge` (calls to slices linked under `edge.links`, with the top-level `slice` as a deprecated alias).*
