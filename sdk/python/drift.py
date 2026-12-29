"""
Drift SDK for Python Atomic functions.

This single-file SDK provides:
  - Backbone helpers: secret, cache, nosql, queue, blob, lock, sql, realtime.
  - Deed helpers: keyauth, jwt, vault, link, pocket.
  - Edge: edge.slice(name) calls a slice linked under edge.links in the
    Driftfile.
  - log(msg): Writes to stderr (captured by the runner as function logs).
  - http_request(): Outbound HTTP from within a function.
  - run(handler): the entry point the CLI's generated wrapper calls. You do NOT
    call this yourself -- see the contract below.
  - A start check: a process the slice starts only to learn that it starts
    (DRIFT_INVOKE=probe1, stdin closed) gets one hello line and exit status 0
    from run, run_sse and run_ws, before a request is read and without calling
    the handler, as the platform defines it (src/slice/src/atomic/protocol.rs in
    cloud/platform, which owns the contract); PROBE_PROTOCOL is the version this
    SDK answers.

All backbone helpers use only stdlib (urllib.request) -- zero external dependencies.

-- HOW A DEPLOYED FUNCTION IS CALLED ---------------------------------------

`drift atomic deploy` generates a wrapper that imports your module and calls
your function BY NAME (`from <your_module> import <your_func>`). So a deployed
function must:

  1. be a top-level `def`. A lambda, or a def nested inside another def,
     cannot be imported by name, and the deploy says so rather than shipping
     a function that never binds.
  2. return the 3-tuple `(status, message, payload)`.

The signature differs by method, because the wrapper unwraps the body for you
on writes:

    GET                        def my_handler(req)
    POST/PUT/DELETE/PATCH      def my_handler(body, req)
    queue trigger              def my_handler(body, req)

A complete GET function:

    import drift

    # Driftfile: name get:expenses, handler get_expenses
    def get_expenses(req):
        rows = drift.backbone.sql("ledger").query("SELECT * FROM expenses")
        return 200, "OK", {"count": len(rows), "expenses": rows}

And a POST, which receives the decoded body first:

    # Driftfile: name post:expense, handler post_expense
    def post_expense(body, req):
        if not body.get("payer"):
            return 400, "Bad Request", {"error": "payer is required"}
        return 200, "OK", {"ok": True}

`drift atomic new` scaffolds exactly this shape -- start from it rather than
from memory.
"""

import base64
import http.client
import io
import json
import os
import re
import sys
import threading
import time
import urllib.parse
import urllib.request  # outbound user HTTP only — backbone uses http.client below
import urllib.error
from http.server import HTTPServer, BaseHTTPRequestHandler

# ---------------------------------------------------------------------------
# Entry point
# ---------------------------------------------------------------------------

# The version of the start check this SDK answers, by number. Before a deploy
# replaces the function that serves, the slice starts the new version once with
# DRIFT_INVOKE=probe<PROBE_PROTOCOL> and stdin closed, and wants one hello line
# on stdout and exit status 0, with the handler never called. A deploy declares
# the check by this number, and the slice runs it only for a function that did.
# The platform owns the contract (src/slice/src/atomic/protocol.rs in
# cloud/platform, "The start check").
PROBE_PROTOCOL = 1


def _answer_start_check():
    """Answer the slice's start check when this process was started as one.

    Started to learn only that it starts, the process says hello on stdout and
    leaves with status 0, before a request is read and before the handler is
    touched. It leaves through os._exit, so nothing the function registered to run
    at exit, and no thread of its own, runs or holds the check.
    """
    if os.environ.get("DRIFT_INVOKE") != "probe%d" % PROBE_PROTOCOL:
        return
    sys.stdout.write('{"hello":{"proto":"drift-probe","v":%d}}\n' % PROBE_PROTOCOL)
    sys.stdout.flush()
    os._exit(0)


def run(handler):
    """Entry point for Drift Atomic functions.

    In deployed mode (DRIFT_RUNTIME is set): reads JSON from stdin,
    calls handler, writes JSON to stdout.

    In local dev mode: starts an HTTP server on PORT (default 8080).
    """
    _answer_start_check()
    if os.environ.get("DRIFT_RUNTIME"):
        _run_deployed(handler)
    else:
        _run_local(handler)


def _run_deployed(handler):
    req = json.loads(sys.stdin.read())
    if isinstance(req, dict) and isinstance(req.get("query"), str):
        parsed = {}
        for pair in req["query"].split("&"):
            if not pair:
                continue
            if "=" in pair:
                k, v = pair.split("=", 1)
            else:
                k, v = pair, ""
            parsed[urllib.parse.unquote_plus(k)] = urllib.parse.unquote_plus(v)
        req["query"] = parsed
    resp = handler(req)
    sys.stdout.write(json.dumps(resp))
    sys.stdout.flush()


def _render_response(resp):
    """Turn a wrapper's response dict into the status, bytes and headers to write.

    Applies the same rule the slice applies to a deployed function
    (``Atomic::build_func_response``). DRIFT_RESPONSE carries the response
    format the Driftfile declares, set by ``drift atomic run``: "json" writes
    ``payload`` as the whole body, "raw" writes it as the bytes its base64 holds
    (anything else is answered 500), and unset means a Content-Type that is not
    JSON writes it raw and anything else gets the {status, message, payload}
    envelope.

    It exists so ``drift atomic run`` and a deployed function disagree about
    nothing. A local server that always enveloped would let someone build a
    webhook or an OAuth endpoint locally, watch it work, and find the envelope
    back the first time it ran on a slice.
    """
    headers = dict(resp.get("headers") or {})
    status = resp.get("status") or 200
    mode = os.environ.get("DRIFT_RESPONSE", "")

    if mode == "json":
        if not any(k.lower() == "content-type" for k in headers):
            headers["Content-Type"] = "application/json"
        return status, json.dumps(resp.get("payload")).encode("utf-8"), headers
    if mode == "raw":
        payload = resp.get("payload")
        if isinstance(payload, str):
            try:
                text = payload.replace("\r", "").replace("\n", "").split("=")[0]
                return status, base64.b64decode(text + "=" * (-len(text) % 4), validate=True), headers
            except ValueError:
                pass
        error = {"error": "this function answers raw, so its payload must be a base64 string"}
        return 500, json.dumps(error).encode("utf-8"), {"Content-Type": "application/json"}

    ct = headers.get("Content-Type") or headers.get("content-type") or ""
    is_json = ct == "" or ct == "application/json" or ct.startswith("application/json;")

    if not is_json:
        # The payload travels as base64 for the same reason it does on the
        # wire: it may be bytes that are not text at all.
        return status, base64.b64decode(str(resp.get("payload", ""))), headers

    headers["Content-Type"] = "application/json"
    body = {
        "status": resp.get("status"),
        "message": resp.get("message"),
        "payload": resp.get("payload"),
    }
    return status, json.dumps(body).encode("utf-8"), headers


def _run_local(handler):
    port = int(os.environ.get("PORT", "8080"))

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            self._handle()

        def do_POST(self):
            self._handle()

        def do_PUT(self):
            self._handle()

        def do_DELETE(self):
            self._handle()

        def _handle(self):
            content_length = int(self.headers.get("Content-Length", 0))
            body = None
            if content_length > 0:
                raw = self.rfile.read(content_length)
                try:
                    body = json.loads(raw)
                except json.JSONDecodeError:
                    body = raw.decode("utf-8", errors="replace")

            parsed = urllib.parse.urlparse(self.path)
            headers = {k: self.headers[k] for k in self.headers}

            req = {
                "path":parsed.path,
                "headers": headers,
                "query": parsed.query,
                "body": body,
            }

            resp = handler(req)
            status, out, out_headers = _render_response(resp)

            self.send_response(status)
            for k, v in out_headers.items():
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(out)

        def log_message(self, fmt, *args):
            sys.stderr.write(f"drift-sdk: {fmt % args}\n")

    server = HTTPServer(("", port), Handler)
    sys.stderr.write(f"drift-sdk: local server starting on :{port}\n")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


# ---------------------------------------------------------------------------
# Backbone transport
# ---------------------------------------------------------------------------

_backbone_url = None


def _get_backbone_url():
    global _backbone_url
    if _backbone_url is None:
        _backbone_url = os.environ.get("BACKBONE_URL", "")
    return _backbone_url


_deed_url = None


def _get_deed_url():
    global _deed_url
    if _deed_url is None:
        _deed_url = os.environ.get("DEED_URL", "")
    return _deed_url


# Persistent HTTP connection to the backbone.
#
# Why this exists: the previous implementation opened a fresh TCP
# connection for every backbone call (urllib.request.urlopen does not
# pool). On a localhost loopback that is ~0.2ms of avoidable handshake
# per call, which adds up on a hot read-heavy function. Reusing one
# http.client.HTTPConnection across calls halves the per-call
# overhead.
#
# Concurrency: the Python language server is single-threaded
# (slice/atomic/lang_server.go uses HTTPServer, not Threading*), so
# backbone calls inside a single Python process are serialised. The
# lock is paranoia-only against future changes to the lang-server
# threading model.
_conn = None
_conn_target = None  # tuple (host, port) — re-created if BACKBONE_URL changes
_conn_lock = threading.Lock()


def _ensure_conn(base_url):
    """Create or reuse a persistent backbone connection. Returns
    (connection, path_prefix). path_prefix is the URL path component
    of BACKBONE_URL (usually empty).

    BACKBONE_URL is an http://host:port TCP URL.
    """
    global _conn, _conn_target
    parsed = urllib.parse.urlparse(base_url)
    host = parsed.hostname or "localhost"
    port = parsed.port or 80
    target = (host, port)
    if _conn is None or _conn_target != target:
        if _conn is not None:
            try:
                _conn.close()
            except Exception:
                pass
        _conn = http.client.HTTPConnection(host, port, timeout=30)
        _conn_target = target
    return _conn, parsed.path or ""


# Deed gets its own persistent connection, separate from Backbone's — it
# lives on its own port (DEED_URL) now, and sharing one connection between
# the two would thrash _ensure_conn's target check on every call that
# alternates between them (e.g. a handler that reads a Secret then calls
# Deed.Vault.Get).
_deed_conn = None
_deed_conn_target = None
_deed_conn_lock = threading.Lock()


def _ensure_deed_conn(base_url):
    """Create or reuse a persistent Deed connection — same pattern as
    _ensure_conn, kept separate since Deed and Backbone are different ports."""
    global _deed_conn, _deed_conn_target
    parsed = urllib.parse.urlparse(base_url)
    host = parsed.hostname or "localhost"
    port = parsed.port or 80
    target = (host, port)
    if _deed_conn is None or _deed_conn_target != target:
        if _deed_conn is not None:
            try:
                _deed_conn.close()
            except Exception:
                pass
        _deed_conn = http.client.HTTPConnection(host, port, timeout=30)
        _deed_conn_target = target
    return _deed_conn, parsed.path or ""


class BackboneError(urllib.error.HTTPError):
    """A Backbone call the slice refused, carrying the slice's own words.

    It is an HTTPError, so a caller catching that keeps working, and its
    message reads as every other SDK's does:
    `drift: backbone <path>: HTTP <status>: <the slice's reply>`. The reply is
    also readable through .read(), as an HTTPError's body is.
    """

    def __init__(self, url, path, code, reason, headers, body):
        super().__init__(url, code, reason, headers, io.BytesIO(body or b""))
        self.path = path.split("?", 1)[0]
        self.text = (body or b"").decode("utf-8", errors="replace").strip()

    def __str__(self):
        detail = self.text or self.reason or ""
        return f"drift: backbone {self.path}: HTTP {self.code}" + (f": {detail}" if detail else "")


def _call(method, path, body=None):
    """Call backbone via HTTP (deployed) or return None (local dev fallback).

    Uses a persistent HTTP connection — see _ensure_conn for rationale.
    On connection-reset / remote-disconnected the call retries once
    against a fresh connection before propagating the error.
    """
    global _conn
    base = _get_backbone_url()
    # `drift atomic run --sql` sets DRIFT_SQL_URL: a local database that takes
    # the SQL calls.
    if path.startswith("sql/"):
        base = os.environ.get("DRIFT_SQL_URL") or base
    if not base:
        return _call_local(method, path, body)

    data = None
    headers = {}
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"

    with _conn_lock:
        for attempt in range(2):
            conn, prefix = _ensure_conn(base)
            try:
                conn.request(method, f"{prefix}/{path}", body=data, headers=headers)
                resp = conn.getresponse()
                raw = resp.read()
                if 200 <= resp.status < 300:
                    if not raw:
                        return None
                    try:
                        return json.loads(raw)
                    except (json.JSONDecodeError, ValueError):
                        return raw.decode("utf-8", errors="replace")
                # Non-2xx: a BackboneError, which IS an HTTPError so callers
                # that catch HTTPError keep working, and which carries the
                # slice's own words in its message and in .read().
                raise BackboneError(
                    f"{base}/{path}", path, resp.status, resp.reason or "", resp.getheaders(), raw
                )
            except (http.client.RemoteDisconnected, ConnectionResetError, BrokenPipeError):
                # The persistent connection died — close + retry once
                # with a fresh connection. After the retry, propagate.
                try:
                    conn.close()
                except Exception:
                    pass
                _conn = None
                if attempt == 0:
                    continue
                raise


# The page sizes the platform applies to a list read. Mirrored by the local store
# so a local run truncates where a slice would, and used as the page size list_all
# walks with.
_LIST_DEFAULT = 100
_LIST_MAX = 1000

# In-memory backbone for local dev (matches Go SDK behavior).
_local_store = {
    "nosql": {},
    "cache": {},
    "queues": {},
    "blobs": {},
    "locks": {},
    "next_id": 0,
}


def _local_key_index(key):
    """The position a local document key encodes.

    The local store mints keys from its own counter, so ordering by that value IS
    insertion order — the same guarantee a slice gets from its order index,
    reached differently because the two stores mint keys differently. A key that
    is not a number sorts as 0 and falls back to the string compare beside it.
    """
    try:
        return int(key)
    except (TypeError, ValueError):
        return 0


# The most `field=…&value=…` pairs one filtered read may combine on a slice.
_MAX_FILTER_PAIRS = 8


def _local_filter_pairs(path):
    """Every field and value a list path carries, in order, refused where the
    slice refuses them: unequal numbers of each, more than _MAX_FILTER_PAIRS
    pairs, or an empty field or value among several. One pair or none is not
    checked, and reads as it always has."""
    qs = path.split("?", 1)[1] if "?" in path else ""
    pairs = urllib.parse.parse_qsl(qs, keep_blank_values=True)
    fields = [v for k, v in pairs if k == "field"]
    values = [v for k, v in pairs if k == "value"]
    if len(fields) <= 1 and len(values) <= 1:
        return fields, values
    if len(fields) != len(values):
        raise RuntimeError(
            "drift: backbone nosql/list: HTTP 400: a filter pairs each field with a value "
            f"by position: got {len(fields)} field(s) and {len(values)} value(s)"
        )
    if len(fields) > _MAX_FILTER_PAIRS:
        raise RuntimeError(
            f"drift: backbone nosql/list: HTTP 400: a filter combines at most "
            f"{_MAX_FILTER_PAIRS} fields, got {len(fields)}"
        )
    if any(not s for s in fields + values):
        raise RuntimeError(
            "drift: backbone nosql/list: HTTP 400: every field and value in a filter must be non-empty"
        )
    return fields, values


def _local_matches_every(doc, fields, values):
    """Whether doc's top-level fields equal EVERY pair. No pair, or a single pair
    with an empty field, filters nothing."""
    if not fields or (len(fields) == 1 and not fields[0]):
        return True
    for i, f in enumerate(fields):
        want = values[i] if i < len(values) else ""
        if str(doc.get(f)) != want:
            return False
    return True


def _blob_address(bucket, key):
    """The ONE address a blob has in the local store.

    put and get must derive it the same way or they address different things
    while both reporting success — precisely the defect this replaced, where the
    put wrote under the full request path and the get read a `name` query
    parameter the bucket/key wire format never sends.
    """
    return f"{bucket or ''}/{key or ''}"


def _local_valid_name(s):
    """The slice's rule for a single-segment resource name such as a queue: an
    alphanumeric first byte, then alphanumerics and `. _ -`, at most 255 bytes."""
    return (
        0 < len(s.encode("utf-8")) <= 255
        and s.isascii()
        and s[0].isalnum()
        and all(c.isalnum() or c in "._-" for c in s)
    )


def _ensure_declared_queues():
    """Create, empty, every queue DRIFT_DECLARED_QUEUES names that the local
    store does not hold yet.

    The CLI sets it for a local run from the Driftfile's declared queues, as
    `drift file apply` creates them on a slice before anything runs. A queue it
    does not name still has to be pushed to before it exists.
    """
    for name in os.environ.get("DRIFT_DECLARED_QUEUES", "").split(","):
        name = name.strip()
        if name and _local_valid_name(name) and name not in _local_store["queues"]:
            _local_store["queues"][name] = {"msgs": [], "next_id": 0}


def _queue_timestamp():
    """The slice's message timestamp: RFC 3339 in UTC with nine fractional digits."""
    ns = time.time_ns()
    secs, frac = divmod(ns, 1_000_000_000)
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(secs)) + f".{frac:09d}Z"


def _call_local(method, path, body=None):
    """In-memory backbone for local development."""
    s = _local_store
    base_path = path.split("?")[0]
    query = {}
    if "?" in path:
        query = dict(urllib.parse.parse_qsl(path.split("?", 1)[1]))

    # NoSQL
    if base_path == "write" and method == "POST":
        col = (body or {}).get("collection", "default")
        if col not in s["nosql"]:
            s["nosql"][col] = {}
        s["next_id"] += 1
        key = str(s["next_id"])
        # The platform injects the storage key into the stored document, and
        # paging reads it back off the last row. A local document without one
        # reads as un-pageable.
        body = dict(body or {})
        body["_key"] = key
        s["nosql"][col][key] = body
        return {"key": key}

    if base_path == "read" and method == "GET":
        col = query.get("collection", "default")
        key = query.get("key", "")
        return s["nosql"].get(col, {}).get(key)

    if base_path == "nosql/list" and method == "GET":
        col = query.get("collection", "default")
        # Every `field=…&value=…` pair, paired by position. Several are ANDed,
        # and refused on the same grounds the slice refuses them.
        fields, values = _local_filter_pairs(path)
        field = fields[0] if fields else None
        order = query.get("order") or ""

        # The slice refuses an order it does not recognise rather than serving an
        # unordered read under the caller's name for one, and refuses the
        # combination with a filter because the field index carries no order.
        # Accepting either here would hide the failure until deployment.
        if order and order != "insertion":
            raise RuntimeError(f"drift: backbone nosql/list: HTTP 400: unknown order {order!r}")
        if order == "insertion" and field:
            raise RuntimeError(
                "drift: backbone nosql/list: HTTP 400: order=insertion cannot be "
                "combined with a field filter"
            )

        docs = s["nosql"].get(col, {})
        # Walk in a DEFINED order, like the platform's ordered walk, and apply the
        # same page cap — a local store answering every read in full would hide
        # the truncation a paged read exists to avoid. The sort key is also what
        # the cursor compares against, so paging resumes in whichever order was
        # asked for.
        sort_key = (lambda k: (_local_key_index(k), k)) if order == "insertion" else (lambda k: k)
        after = query.get("after") or ""
        try:
            limit = int(query.get("limit") or _LIST_DEFAULT)
        except (TypeError, ValueError):
            limit = _LIST_DEFAULT
        if limit <= 0:
            limit = _LIST_DEFAULT
        limit = min(limit, _LIST_MAX)
        results = []
        for key in sorted(docs, key=sort_key):
            if after and sort_key(key) <= sort_key(after):
                continue
            doc = docs[key]
            if not _local_matches_every(doc, fields, values):
                continue
            results.append(doc)
            if len(results) >= limit:
                break
        return results

    if base_path == "nosql/drop" and method == "POST":
        col = query.get("collection", "default")
        s["nosql"].pop(col, None)
        return None

    # Cache
    if base_path == "cache/set" and method == "POST":
        s["cache"][(body or {}).get("key", "")] = (body or {}).get("value")
        return None

    if base_path == "cache/get" and method == "GET":
        return s["cache"].get(query.get("key", ""))

    if base_path == "cache/del":
        s["cache"].pop(query.get("key", ""), None)
        return None

    # Queue
    #
    # Answered as a slice answers, refusals included: a push names its queue in
    # the body and must carry an object; a pop, a peek and a length name it in
    # the query string and nowhere else; a queue nothing was ever pushed to is a
    # 404.
    if base_path.startswith("queue/"):
        _ensure_declared_queues()
    if base_path == "queue/push" and method == "POST":
        name = (body or {}).get("queue", "")
        if not isinstance(name, str):
            raise RuntimeError("drift: backbone queue/push: HTTP 400: invalid JSON")
        msg = (body or {}).get("body")
        if not name or not isinstance(msg, dict):
            raise RuntimeError("drift: backbone queue/push: HTTP 400: queue and body required")
        if not _local_valid_name(name):
            raise RuntimeError("drift: backbone queue/push: HTTP 400: invalid queue name")
        q = s["queues"].setdefault(name, {"msgs": [], "next_id": 0})
        msg_id = str(q["next_id"])
        q["next_id"] += 1
        q["msgs"].append({"id": msg_id, "body": json.loads(json.dumps(msg)), "timestamp": _queue_timestamp()})
        return {"id": msg_id}

    if (method, base_path) in (("POST", "queue/pop"), ("GET", "queue/peek"), ("GET", "queue/len")):
        name = query.get("queue", "")
        if not name:
            raise RuntimeError(f"drift: backbone {base_path}: HTTP 400: queue query param required")
        if not _local_valid_name(name):
            raise RuntimeError(f"drift: backbone {base_path}: HTTP 400: invalid queue name")
        q = s["queues"].get(name)
        if q is None:
            raise RuntimeError(f"drift: backbone {base_path}: HTTP 404: queue {name} not found")
        if base_path == "queue/len":
            return {"length": len(q["msgs"])}
        if not q["msgs"]:
            return None
        return q["msgs"].pop(0) if base_path == "queue/pop" else q["msgs"][0]

    # Blob
    #
    # Addressed by BUCKET AND KEY, which is what the wire format sends. These arms
    # used to read a `name` — the shape from before the bucket/key split — and
    # _call_raw never reached them at all: it wrote the bytes into the store under
    # the full request path `blob/put?bucket=…&key=…`. Two code paths that were
    # supposed to agree on a key format and did not, so every local put reported
    # success and every local get returned None, indistinguishable from "the key
    # never existed".
    if base_path == "blob/put" and method == "POST":
        bucket, key = query.get("bucket", ""), query.get("key", "")
        if not bucket or not key:
            raise RuntimeError("drift: backbone blob/put: HTTP 400: bucket and key are required")
        s["blobs"][_blob_address(bucket, key)] = body
        return None

    if base_path == "blob/get" and method == "GET":
        bucket, key = query.get("bucket", ""), query.get("key", "")
        addr = _blob_address(bucket, key)
        # ABSENT IS AN ERROR, matching the slice's 404 and Go's SDK. Returning
        # None would make "never stored" and "stored an empty value" the same
        # answer, which is the defect this whole path is being fixed for.
        if addr not in s["blobs"]:
            raise RuntimeError(
                f"drift: backbone blob/get: HTTP 404: no object {key!r} in bucket {bucket!r}"
            )
        return s["blobs"][addr]

    # Secret — in local dev, read from environment variables (loaded from .env by the CLI)
    if base_path == "secret/get" and method == "GET":
        name = query.get("name", "")
        return os.environ.get(name)

    # Lock
    if base_path == "lock/acquire" and method == "POST":
        name = (body or {}).get("name", "")
        if name in s["locks"]:
            return None
        s["next_id"] += 1
        token = f"local-lock-{s['next_id']}"
        s["locks"][name] = token
        return {"token": token}

    if base_path == "lock/release" and method == "POST":
        s["locks"].pop((body or {}).get("name", ""), None)
        return None

    return None


# ---------------------------------------------------------------------------
# Secret
# ---------------------------------------------------------------------------

class _SecretNS:
    def get(self, name):
        # The runner injects declared secrets as DRIFT_SECRET_<NAME> env vars
        # at subprocess start. Read from env first; the HTTP fallback exists
        # only for local dev — backbone /secret/get is SAT-guarded in
        # production, so undeclared HTTP calls fail.
        env_val = os.environ.get("DRIFT_SECRET_" + name.upper())
        if env_val is not None:
            return env_val
        resp = _call("GET", f"secret/get?name={urllib.parse.quote(name)}")
        return resp if isinstance(resp, str) else (json.dumps(resp) if resp else "")

    def previous(self, name):
        # The value this secret held before it was last replaced, while that is
        # still inside its grace window; "" once it closes.
        #
        # For a credential the handler VERIFIES rather than presents — a webhook
        # signing secret whose sender is still using the old value while they
        # catch up. The language server injects it per call, the same way it
        # injects the current one.
        #
        # "" rather than raising when there is none: that is the normal state,
        # and the caller's branch is the same whether the secret was never
        # replaced, was replaced long ago, or does not exist.
        return os.environ.get("DRIFT_SECRET_" + name.upper() + "_PREVIOUS", "")

    def set(self, name, value):
        _call("POST", "secret/set", {"name": name, "value": value})

    def delete(self, name):
        _call("DELETE", f"secret/delete?name={urllib.parse.quote(name)}")

secret = _SecretNS()


# ---------------------------------------------------------------------------
# Cache
# ---------------------------------------------------------------------------

class _CacheNS:
    def get(self, key):
        return _call("GET", f"cache/get?key={urllib.parse.quote(key)}")

    def set(self, key, value, ttl):
        payload = {"key": key, "value": value}
        if ttl > 0:
            payload["ttl"] = ttl
        _call("POST", "cache/set", payload)

    def delete(self, key):
        _call("DELETE", f"cache/del?key={urllib.parse.quote(key)}")

cache = _CacheNS()


# ---------------------------------------------------------------------------
# NoSQL
# ---------------------------------------------------------------------------

class _NoSQLNS:
    def collection(self, name):
        return _CollectionHandle(name)

class _CollectionHandle:
    def __init__(self, name):
        self.name = name

    def insert(self, doc):
        payload = {"collection": self.name}
        if isinstance(doc, dict):
            payload.update(doc)
        else:
            payload["data"] = doc
        resp = _call("POST", "write", payload)
        if isinstance(resp, dict):
            return resp.get("key", "")
        return ""

    def read(self, key):
        return _call("GET", f"read?collection={urllib.parse.quote(self.name)}&key={urllib.parse.quote(key)}")

    def get(self, id):
        """Find the row whose user-facing `_id` matches via the platform's
        indexed lookup."""
        path = (f"nosql/list?collection={urllib.parse.quote(self.name)}"
                f"&field=_id&value={urllib.parse.quote(id)}")
        rows = _call("GET", path)
        rows = rows if isinstance(rows, list) else []
        return rows[0] if rows else None

    def delete(self, key):
        return _call("POST", f"nosql/delete?collection={urllib.parse.quote(self.name)}&key={urllib.parse.quote(key)}")

    def list(self, filter=None, limit=None, after=None):
        """Return ONE page of documents, optionally filtered.

        Every entry in `filter` must match: {"group": "g1", "status": "open"}
        returns the documents whose `group` is "g1" AND whose `status` is "open".
        A filter combines at most 8 fields, each compared against a top-level
        field of the document, and every field and value in a filter of two or
        more must be non-empty.

        Pass a limit for any collection that grows. Omitting it does not mean
        "everything" — the platform applies its own default of 100 documents and
        returns a short list with nothing marking it truncated, so a caller cannot
        tell "all of them" from "the first hundred". Rows come back in key order
        rather than newest-first, so a capped read of an append-only log is missing
        its most recent entries. The platform clamps the limit to 1000.

        `after` resumes from a document's `_key`. Use list_all for a collection
        that can outgrow one page.
        """
        path = f"nosql/list?collection={urllib.parse.quote(self.name)}"
        if filter:
            for k, v in filter.items():
                path += f"&field={urllib.parse.quote(k)}&value={urllib.parse.quote(v)}"
        if limit:
            path += f"&limit={int(limit)}"
        if after:
            path += f"&after={urllib.parse.quote(str(after))}"
        resp = _call("GET", path)
        return resp if isinstance(resp, list) else []

    def list_all(self, filter=None):
        """Return EVERY document matching the filter, paging until exhausted.

        One page is capped at 1000 and its response carries nothing marking it
        short, so a bigger collection cannot be read correctly with list() alone —
        and because rows arrive in key order rather than newest-first, what a capped
        read omits is arbitrary rather than merely recent. An append-only log is the
        case that breaks: a Merkle root over a subset of the log is not a proof of
        the log.

        Every matching document is held in memory at once — the point for a ledger,
        and a cost worth knowing elsewhere, since a function runs under a limit.
        """
        page = _LIST_MAX
        out = []
        after = None
        while True:
            rows = self.list(filter, limit=page, after=after)
            out.extend(rows)
            if len(rows) < page:
                return out
            nxt = rows[-1].get("_key") if isinstance(rows[-1], dict) else None
            if not nxt:
                raise RuntimeError("drift: list row carries no _key, so the collection cannot be paged")
            # A full page that does not move the cursor would loop forever. Report
            # it rather than returning a short read, which is the failure this
            # method exists to prevent.
            if nxt == after:
                raise RuntimeError(f"drift: listing {self.name!r} did not advance past _key {after!r}")
            after = nxt

    def list_in_order(self, limit=None, after=None):
        """Return ONE page of documents in the order they were WRITTEN.

        list() and list_all() return rows in storage-key order, which is not the
        order anything was appended: the key's counter is not zero-padded, so a
        collection written 1…12 comes back 10, 11, 12, 1, 2 … 9. That is stable
        and complete and it is not chronological, and it LOOKS chronological for
        the first nine documents — long enough to pass a manual test.

        This is the read for anything shaped like a LOG: an event store, a
        ledger, an activity feed, an outbox, a chat history. The platform keeps a
        separate order index for it, so no document key changes and a cursor you
        already hold keeps working.

        NO FILTER. The field index carries the same unpadded key the scan does, so
        an ordered filtered read needs a second index rather than a flag — the
        platform refuses the combination rather than quietly ignoring it. Filter
        in the caller, or keep the partition in its own collection.

        Same limit rules as list(): pass one for any collection that grows, and
        the platform clamps to 1000. Use list_all_in_order for a log past a page.
        """
        path = f"nosql/list?order=insertion&collection={urllib.parse.quote(self.name)}"
        if limit:
            path += f"&limit={int(limit)}"
        if after:
            path += f"&after={urllib.parse.quote(str(after))}"
        resp = _call("GET", path)
        return resp if isinstance(resp, list) else []

    def list_all_in_order(self):
        """Return EVERY document in the order it was written, paging until the
        collection is exhausted.

        This is what makes a hash-chained log verifiable: walking it in order is
        the whole point, and a Merkle root over a subset is not a proof of the
        set. Every document is held in memory at once — the point for a ledger,
        and a cost worth knowing elsewhere, since a function runs under a limit.
        """
        page = _LIST_MAX
        out = []
        after = None
        while True:
            rows = self.list_in_order(limit=page, after=after)
            out.extend(rows)
            if len(rows) < page:
                return out
            nxt = rows[-1].get("_key") if isinstance(rows[-1], dict) else None
            if not nxt:
                raise RuntimeError("drift: list row carries no _key, so the collection cannot be paged")
            # A full page that does not move the cursor would loop forever. Same
            # guard, same reason, as list_all: a short read is the failure this
            # method exists to prevent.
            if nxt == after:
                raise RuntimeError(f"drift: listing {self.name!r} did not advance past _key {after!r}")
            after = nxt

    def drop(self):
        _call("POST", f"nosql/drop?collection={urllib.parse.quote(self.name)}")

nosql = _NoSQLNS()


# ---------------------------------------------------------------------------
# Queue
# ---------------------------------------------------------------------------

class _QueueHandle:
    """A Backbone queue.

    The slice takes a push's queue name in the JSON body, and a pop's, a peek's
    and a length's in the query string and nowhere else. A pop or a peek answers
    with the message's envelope ({id, body, timestamp}); the caller gets the body
    it pushed, or None when the queue is empty. A queue nothing was ever pushed
    to does not exist, and every read of it raises.
    """

    def __init__(self, name):
        self.name = name

    def push(self, body):
        """Append body, which must be a dict; the slice refuses anything else.
        Returns the id the slice gave the message."""
        reply = _call("POST", "queue/push", {"queue": self.name, "body": body})
        if not isinstance(reply, dict) or not isinstance(reply.get("id"), str) or not reply["id"]:
            raise RuntimeError(
                f"drift: queue {self.name}: the push may have succeeded, but its reply carries no id: {reply!r}"
            )
        return reply["id"]

    def pop(self):
        """Remove the message at the head of the queue and return its body."""
        return self._head("POST", "queue/pop")

    def peek(self):
        """Return the body of the message at the head without removing it."""
        return self._head("GET", "queue/peek")

    def len(self):
        """How many messages are waiting."""
        reply = _call("GET", self._at("queue/len"))
        if not isinstance(reply, dict) or not isinstance(reply.get("length"), int):
            raise RuntimeError(f"drift: queue {self.name}: the length reply is unreadable: {reply!r}")
        return reply["length"]

    def _at(self, path):
        return f"{path}?queue={urllib.parse.quote(self.name, safe='')}"

    def _head(self, method, path):
        msg = _call(method, self._at(path))
        if msg is None:
            return None
        if not isinstance(msg, dict) or "body" not in msg:
            raise RuntimeError(f"drift: queue {self.name}: the {path} reply is not a message: {msg!r}")
        return msg["body"]

def queue(name):
    return _QueueHandle(name)


# ---------------------------------------------------------------------------
# Blob
# ---------------------------------------------------------------------------

class _BlobNS:
    def put(self, name, data, content_type=None):
        if "/" in name:
            bucket, key = name.split("/", 1)
        else:
            bucket, key = "default", name
        path = f"blob/put?bucket={urllib.parse.quote(bucket)}&key={urllib.parse.quote(key)}"
        _call_raw("POST", path, data if isinstance(data, (bytes, bytearray)) else str(data).encode("utf-8"),
                  content_type=content_type or "application/octet-stream")

    def get(self, name):
        if "/" in name:
            bucket, key = name.split("/", 1)
        else:
            bucket, key = "default", name
        return _call_raw("GET", f"blob/get?bucket={urllib.parse.quote(bucket)}&key={urllib.parse.quote(key)}")


def _call_raw(method, path, data_bytes=None, content_type="application/octet-stream"):
    """Backbone call with raw byte body / response — used by Blob.put / Blob.get.

    Same connection-reuse + one-shot retry shape as _call. The body is
    bytes (no JSON envelope), the response is bytes (no JSON parse).
    """
    global _conn
    base = _get_backbone_url()
    # Local dev goes through the SAME dispatch every other primitive uses, so a
    # blob has one local address rather than two.
    if not base:
        return _call_local(method, path, data_bytes)

    headers = {} if data_bytes is None else {"Content-Type": content_type}
    with _conn_lock:
        for attempt in range(2):
            conn, prefix = _ensure_conn(base)
            try:
                conn.request(method, f"{prefix}/{path}", body=data_bytes, headers=headers)
                resp = conn.getresponse()
                raw = resp.read()
                if 200 <= resp.status < 300:
                    return raw
                raise BackboneError(
                    f"{base}/{path}", path, resp.status, resp.reason or "", resp.getheaders(), raw
                )
            except (http.client.RemoteDisconnected, ConnectionResetError, BrokenPipeError):
                try:
                    conn.close()
                except Exception:
                    pass
                _conn = None
                if attempt == 0:
                    continue
                raise

blob = _BlobNS()


# ---------------------------------------------------------------------------
# Lock
# ---------------------------------------------------------------------------

class _LockNS:
    def acquire(self, name, ttl):
        resp = _call("POST", "lock/acquire", {"name": name, "ttl": ttl})
        return (resp or {}).get("token", "")

    def release(self, name, token):
        _call("POST", "lock/release", {"name": name, "token": token})

lock = _LockNS()


# ---------------------------------------------------------------------------
# Logging
# ---------------------------------------------------------------------------

def log(msg):
    """Write a log message to stderr (captured by the runner)."""
    sys.stderr.write(str(msg) + "\n")
    sys.stderr.flush()


# ---------------------------------------------------------------------------
# HTTP client
# ---------------------------------------------------------------------------

def http_request(method, url, headers=None, body=None, timeout=30):
    """Make an outbound HTTP request. Returns (status, body_bytes).

    Default timeout is 30 seconds. A function calling a hung remote
    shouldn't hold an Atomic invocation open longer than this; the
    runner's per-invocation deadline is the absolute ceiling.
    """
    data = body if isinstance(body, bytes) else (body.encode("utf-8") if body else None)
    req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()

# ─── SSE (Server-Sent Events) ────────────────────────────────────────────────

def run_sse(handler):
    """Entry point for SSE streaming functions.

    Usage:
        # Driftfile: name get:events, handler get_events, stream sse
        import drift

        def get_events(req, emit):
            for i in range(10):
                emit("counter", {"value": i})
                time.sleep(1)

        drift.run_sse(get_events)
    """
    _answer_start_check()
    if os.environ.get("DRIFT_RUNTIME"):
        req = json.loads(sys.stdin.read())
        def emit(event, data):
            if event:
                sys.stdout.write(f"event: {event}\n")
            sys.stdout.write(f"data: {json.dumps(data)}\n\n")
            sys.stdout.flush()
        handler(req, emit)
        return

    # Local dev: serve SSE over HTTP for `drift atomic run`.
    port = int(os.environ.get("PORT", "8080"))

    class _SSEHandler(BaseHTTPRequestHandler):
        def do_GET(self):  self._handle()
        def do_POST(self): self._handle()

        def _handle(self):
            content_length = int(self.headers.get("Content-Length", 0))
            body = None
            if content_length > 0:
                raw = self.rfile.read(content_length)
                try:
                    body = json.loads(raw)
                except json.JSONDecodeError:
                    body = raw.decode("utf-8", errors="replace")
            parsed = urllib.parse.urlparse(self.path)
            req = {
                "path":parsed.path,
                "headers": {k: self.headers[k] for k in self.headers},
                "query": parsed.query,
                "body": body,
            }

            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-cache")
            self.send_header("Connection", "keep-alive")
            self.end_headers()

            def emit(event, data):
                if event:
                    self.wfile.write(f"event: {event}\n".encode("utf-8"))
                self.wfile.write(f"data: {json.dumps(data)}\n\n".encode("utf-8"))
                self.wfile.flush()

            handler(req, emit)

        def log_message(self, fmt, *args):
            sys.stderr.write(f"drift-sdk: {fmt % args}\n")

    server = HTTPServer(("", port), _SSEHandler)
    sys.stderr.write(f"drift-sdk: local SSE server starting on :{port}\n")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


# ─── WebSocket ───────────────────────────────────────────────────────────────

class WsConn:
    """WebSocket connection bridged through stdin/stdout."""

    def read(self):
        """Read the next message from the client. Returns None on disconnect."""
        line = sys.stdin.readline()
        if not line:
            return None
        line = line.strip()
        if not line:
            return None
        try:
            return json.loads(line)
        except json.JSONDecodeError:
            return line

    def write(self, data):
        """Send a message to the client (JSON-encoded)."""
        sys.stdout.write(json.dumps(data) + "\n")
        sys.stdout.flush()

    def write_raw(self, msg):
        """Send a raw string message to the client."""
        sys.stdout.write(msg + "\n")
        sys.stdout.flush()


def run_ws(handler):
    """Entry point for WebSocket functions.

    Usage:
        # Driftfile: name get:chat, handler get_chat, stream ws
        import drift

        def get_chat(req, conn):
            while True:
                msg = conn.read()
                if msg is None:
                    break
                conn.write({"echo": msg})

        drift.run_ws(get_chat)
    """
    _answer_start_check()
    if os.environ.get("DRIFT_RUNTIME"):
        # First stdin line is the initial request.
        first_line = sys.stdin.readline()
        req = json.loads(first_line) if first_line else {}
        conn = WsConn()
        handler(req, conn)
    else:
        _run_local(lambda req: handler(req, WsConn()))


# ─── SQL ──────────────────────────────────────────────────────────────────────
#
# Per-slice SQLite databases addressed by name. Wire shape: one JSON envelope
# per call ({db, sql, args, tx?}). See docs/memos/backbone-sql.md.
#
#   db = drift.sql("clinic")
#   rows = db.query("SELECT * FROM appointments WHERE slot >= ?", ["2026-05-01"])
#   res = db.execute("INSERT INTO appointments(...) VALUES(?, ?)", ["alice", "10:00"])
#   with db.transaction() as tx:
#       tx.execute("UPDATE appointments SET status=? WHERE id=?", ["confirmed", 7])
#

class _SQLDB:
    def __init__(self, name):
        self._name = name

    def query(self, sql, args=None):
        body = {"db": self._name, "sql": sql, "args": list(args or [])}
        resp = _call("POST", "sql/query", body) or {}
        cols = resp.get("columns") or []
        rows = resp.get("rows") or []
        return [dict(zip(cols, r)) for r in rows]

    def execute(self, sql, args=None):
        body = {"db": self._name, "sql": sql, "args": list(args or [])}
        return _call("POST", "sql/execute", body) or {}

    def begin(self):
        resp = _call("POST", "sql/begin", {"db": self._name}) or {}
        return _SQLTx(self._name, resp.get("tx", ""))

    def transaction(self):
        return _SQLTxCtx(self)


class _SQLTx:
    def __init__(self, db, token):
        self._db = db
        self._token = token

    def query(self, sql, args=None):
        body = {"db": self._db, "sql": sql, "args": list(args or []), "tx": self._token}
        resp = _call("POST", "sql/query", body) or {}
        cols = resp.get("columns") or []
        rows = resp.get("rows") or []
        return [dict(zip(cols, r)) for r in rows]

    def execute(self, sql, args=None):
        body = {"db": self._db, "sql": sql, "args": list(args or []), "tx": self._token}
        return _call("POST", "sql/execute", body) or {}

    def commit(self):
        _call("POST", "sql/commit", {"tx": self._token})

    def rollback(self):
        _call("POST", "sql/rollback", {"tx": self._token})


class _SQLTxCtx:
    """Context manager: begins a tx, commits on success, rolls back on
    exception. Use with `with db.transaction() as tx:`."""

    def __init__(self, db):
        self._db = db
        self._tx = None

    def __enter__(self):
        self._tx = self._db.begin()
        return self._tx

    def __exit__(self, exc_type, exc, tb):
        if self._tx is None:
            return False
        if exc_type is None:
            self._tx.commit()
        else:
            try:
                self._tx.rollback()
            except Exception:
                pass
        return False


def sql(name):
    """Return a handle to the named SQLite database. The name must
    already be declared in the Driftfile under `slice.backbone.sql[]`."""
    return _SQLDB(name)


# Capitalised alias for parity with other Drift SDKs that expose
# `drift.SQL("name")` as the canonical entry point.
SQL = sql


# ---------------------------------------------------------------------------
# Realtime — backbone primitive (parity with the Go SDK)
# ---------------------------------------------------------------------------

class _RealtimeChannel:
    """A realtime channel handle. Subscribers connect over WebSocket at the
    Canvas route /realtime/<name>; publish() fans a message out to all of them."""

    def __init__(self, name):
        self.name = name

    def publish(self, msg):
        resp = _call("POST", "realtime/publish", {"channel": self.name, "message": msg})
        return resp.get("recipients", 0) if isinstance(resp, dict) else 0

    def presence(self):
        resp = _call("GET", f"realtime/presence?channel={urllib.parse.quote(self.name)}")
        return resp.get("present", 0) if isinstance(resp, dict) else 0


class _RealtimeNS:
    def channel(self, name):
        return _RealtimeChannel(name)


# ---------------------------------------------------------------------------
# Backbone — the B of the sacred A·B·C triad; sole entrypoint for state.
#   drift.backbone.{secret,cache,nosql,queue,blob,lock,sql,realtime}
# ---------------------------------------------------------------------------

class _Backbone:
    def __init__(self):
        self.secret = _SecretNS()
        self.cache = _CacheNS()
        self.nosql = _NoSQLNS()
        self.blob = _BlobNS()
        self.lock = _LockNS()
        self.realtime = _RealtimeNS()

    def queue(self, name):
        return _QueueHandle(name)

    def sql(self, name):
        return _SQLDB(name)


backbone = _Backbone()


# ---------------------------------------------------------------------------
# Deed — identity, verified. The fourth pillar alongside Atomic / Backbone /
# Canvas — a peer subsystem, not a Backbone primitive, with its own loopback
# listener (DEED_URL) separate from Backbone's (BACKBONE_URL). See
# docs/memos/cyberpunk-shit/deed-the-fourth-pillar-drift-identity.md.
#
#   drift.deed.{keyauth,jwt,vault,link,pocket}
#
# keyauth: passwordless Ed25519 device-key auth. jwt: general-purpose HS256
# sign/verify (keyauth mints its own tokens through it). vault: an
# account-key-wrapped keyring. link: multi-device attestation / enrollment /
# revocation. pocket: E2EE per-identity app data, JWT-gated.
#
# Not to be confused with cross-slice calling (drift.edge.slice(name) /
# caller_slice, further below) — that's inter-slice networking, declared under
# edge.links in the Driftfile. deed.link enrolls another DEVICE for the same
# identity; it has nothing to do with calling another SLICE.
# ---------------------------------------------------------------------------


class _KeyAuthNS:
    """Passwordless Ed25519 device-key auth (Deed.KeyAuth). uid = the public
    key — no accounts, no passwords, no email. challenge mints a one-time
    nonce; the client signs the canonical {domain,nonce,pubkey,slice}; verify
    checks the signature and issues this slice's session JWT (sub = pubkey).
    The client half (keygen + signing + recovery-phrase derivation) is a
    small browser library; see the @ondrift/keyauth memo."""

    def challenge(self, pubkey):
        """Return a one-time login nonce for the given Ed25519 public key
        (32-byte hex). Single-use, short-TTL, cache-backed in the slice."""
        resp = _call_deed("POST", "keyauth/challenge", {"pubkey": pubkey})
        return resp.get("nonce", "") if isinstance(resp, dict) else ""

    def verify(self, pubkey, sig, domain):
        """Check the client's signature over the canonical
        {domain,nonce,pubkey,slice} and, on success, return this slice's session
        JWT (sub = the pubkey). ``domain`` namespaces the signature to your
        app (e.g. "myapp-auth-v1") so a signature for one app/slice can't be
        replayed at another — the client must sign the same domain."""
        resp = _call_deed("POST", "keyauth/verify", {"pubkey": pubkey, "sig": sig, "domain": domain})
        return resp.get("token", "") if isinstance(resp, dict) else ""


class JWTError(Exception):
    """Raised by deed.jwt.verify on validation failure. ``reason`` is one of
    the stable wire strings: ``malformed``, ``bad_signature``, ``expired``,
    ``not_yet_valid``, ``wrong_algorithm``, ``wrong_issuer``,
    ``wrong_audience``, ``invalid_claims``, ``missing_exp``,
    ``internal_error``.
    """

    def __init__(self, reason):
        super().__init__(f"jwt verify: {reason}")
        self.reason = reason


class _JWTNS:
    """HS256 JWT minting + verification (Deed.JWT), signed with the slice's
    per-slice JKey. The signing key never leaves the slice's backbone
    process; all operations flow through loopback HTTP to
    backbone /jwt/{sign,verify,slice-id}. General-purpose on its own, but
    squarely part of Deed — keyauth mints its tokens through it, and pocket
    verifies them.

    Design: internal/todo/slice-jwt-primitive.md.
    """

    def issue(
        self,
        sub=None,
        exp=None,
        iat=None,
        nbf=None,
        iss=None,
        aud=None,
        jti=None,
        custom=None,
    ):
        """Sign a JWT with the slice's HS256 JKey.

        ``exp`` is required. ``iat``, ``iss``, and ``jti`` are auto-set when
        unset. ``custom`` is a dict of app-specific claims that the platform
        never inspects.
        """
        body = {}
        if sub is not None:
            body["sub"] = sub
        if exp is not None:
            body["exp"] = exp
        if iat is not None:
            body["iat"] = iat
        if nbf is not None:
            body["nbf"] = nbf
        if iss is not None:
            body["iss"] = iss
        if aud is not None:
            body["aud"] = aud
        if jti is not None:
            body["jti"] = jti
        if custom is not None:
            body["custom"] = custom
        resp = _call_deed("POST", "jwt/sign", body)
        return resp.get("token") if isinstance(resp, dict) else None

    def verify(self, token, audience=None, allowed_issuer=None):
        """Validate ``token``. Returns the parsed claims dict on success;
        raises ``JWTError`` on any validation failure.
        """
        body = {"token": token}
        if audience:
            body["audience"] = audience
        if allowed_issuer:
            body["allowed_issuer"] = allowed_issuer
        resp = _call_deed("POST", "jwt/verify", body)
        if not isinstance(resp, dict):
            raise JWTError("internal_error")
        if not resp.get("valid"):
            raise JWTError(resp.get("reason") or "internal_error")
        return resp.get("claims") or {}

    def slice_id(self):
        """Return the slice's auto-set issuer string."""
        resp = _call_deed("GET", "jwt/slice-id")
        if isinstance(resp, dict):
            return resp.get("slice_id", "")
        return ""


class _VaultNS:
    """Zero-knowledge recovery store (Deed.Vault): opaque, user-scoped,
    append-only. The client encrypts the blob under a key derived from its
    recovery phrase (which the slice NEVER sees), so Drift stores the
    backup but cannot read it. Scoped to a uid the caller supplies —
    typically the authenticated keyauth pubkey. Backed by Deed's own
    dedicated routes: AES-256-GCM at rest (defense in depth only — the blob
    must already be ciphertext before it arrives, since that's the actual
    source of Vault's confidentiality guarantee) and a per-item size quota.
    No Driftfile declaration needed."""

    def put(self, uid, blob):
        """Append an opaque encrypted backup blob for uid. Append-only (a
        new version each call); get returns the newest."""
        _call_deed("POST", "deed/vault/put", {"uid": uid, "blob": blob})

    def get(self, uid):
        """Return the most recent backup blob for uid. Propagates as an
        error if uid has never written one (same "not found is an error"
        convention as secret.get/blob.get)."""
        resp = _call_deed("GET", f"deed/vault/get?uid={urllib.parse.quote(uid)}")
        return resp.get("blob") if isinstance(resp, dict) else None


class _LinkNS:
    """Multi-device continuity (Deed.Link): generalizes the
    enroll/attest/revoke pattern so an identity's KeyAuth session can move
    to a second, third, ... device. The signature parameters below (sig,
    attesting_pubkey, etc.) are produced entirely client-side — this SDK
    only forwards them, the same way keyauth.verify forwards a signature it
    never computes itself. The one rule the whole design rests on: Deed
    verifies, it never decides — a device is only ever added on the
    strength of a signature from a device already active in the identity's
    registry.

    Not to be confused with cross-slice calling (drift.edge.slice(name) /
    caller_slice, further below) — this Link enrolls a DEVICE for one
    identity, it does not call another slice."""

    def begin(self, pubkey, metadata=None):
        """Start a device-linking session for a not-yet-enrolled device's
        pubkey (usually carried in a QR code alongside the pubkey). Returns
        a session id for an already-active device to present to attest.

        ``metadata`` is an optional opaque string an attesting device can
        read back via ``session_info`` — e.g. an ephemeral key it should
        seal a payload for. Deed never interprets it."""
        body = {"pubkey": pubkey}
        if metadata is not None:
            body["metadata"] = metadata
        resp = _call_deed("POST", "deed/link/begin", body)
        return resp.get("session_id", "") if isinstance(resp, dict) else ""

    def session_info(self, session_id):
        """A read-only, repeatable peek at a pending session — what an
        attesting device (which only ever learns ``session_id``, from a
        scanned/typed code) uses to learn ``new_pubkey`` (``attest``'s
        message is verified server-side against the session's own stored
        value, never the request body, so the attester has to reconstruct
        it exactly) and whatever opaque metadata the joining device passed
        to ``begin``. Returns {"new_pubkey": ..., "metadata": ...}."""
        resp = _call_deed("POST", "deed/link/session", {"session_id": session_id})
        return resp if isinstance(resp, dict) else {}

    def qr(self, text):
        """Render ``text`` (in practice, a Link session id) as a scannable
        QR code, returning inline SVG markup. Pure rendering — no session
        or identity involvement, so it works for any short string."""
        resp = _call_deed("POST", "deed/link/qr", {"text": text})
        return resp.get("svg", "") if isinstance(resp, dict) else ""

    def attest(self, identity, session_id, attesting_pubkey, sig, sealed=None):
        """Have an already-active device vouch for the session's pending
        device. ``sig`` is the client's signature over the canonical
        {domain,identity,new_pubkey,slice} message — computed client-side, never
        by this SDK.

        ``sealed`` is an optional opaque string relayed back once
        ``complete`` reports "attested" — e.g. a payload end-to-end-
        encrypted for whatever key the joiner published as ``begin``'s
        metadata. Deed only relays it, never opens it."""
        body = {
            "identity": identity,
            "session_id": session_id,
            "attesting_pubkey": attesting_pubkey,
            "sig": sig,
        }
        if sealed is not None:
            body["sealed"] = sealed
        _call_deed("POST", "deed/link/attest", body)

    def complete(self, session_id):
        """Poll a session the new device started with begin, returning
        whether an active device has attested it yet: {"status": ...,
        "identity": ..., "sealed": ...}. ``identity``/``sealed`` are only
        present once ``status`` == "attested" (``sealed`` only if
        ``attest`` supplied one)."""
        resp = _call_deed("POST", "deed/link/complete", {"session_id": session_id})
        return resp if isinstance(resp, dict) else {}

    def revoke(self, identity, target_pubkey, revoking_pubkey, sig):
        """Deactivate ``target_pubkey`` in ``identity``'s device registry.
        Any currently-active device may revoke another (or itself);
        ``revoking_pubkey`` is the device doing the revoking, ``sig`` its
        signature over the canonical {domain,identity,slice,target_pubkey}
        message."""
        _call_deed("POST", "deed/link/revoke", {
            "identity": identity,
            "target_pubkey": target_pubkey,
            "revoking_pubkey": revoking_pubkey,
            "sig": sig,
        })


def _call_deed(method, path, body=None):
    """Like _call but hits Deed's own listener (DEED_URL) and has no
    local-dev fallback. deed.vault and deed.link have no in-memory
    local-dev implementation the way every Backbone primitive does
    (_call_local has no "deed/..." case), so routing them through plain
    _call would silently no-op a void-returning call like vault.put or
    link.attest in local dev — it would report success without ever
    storing anything, since _call_local returns None for an unmatched
    path. Requiring DEED_URL here makes that failure honest and
    immediate instead, matching keyauth/jwt's existing "not available
    without a running slice" precedent.

    Same connection-reuse + one-shot retry shape as _call, but against
    Deed's own persistent connection (_ensure_deed_conn) — a separate
    port from Backbone's.
    """
    global _deed_conn
    base = _get_deed_url()
    if not base:
        raise RuntimeError(
            "drift: deed requires a running slice (DEED_URL) — not available in local dev"
        )

    data = None
    headers = {}
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"

    with _deed_conn_lock:
        for attempt in range(2):
            conn, prefix = _ensure_deed_conn(base)
            try:
                conn.request(method, f"{prefix}/{path}", body=data, headers=headers)
                resp = conn.getresponse()
                raw = resp.read()
                if 200 <= resp.status < 300:
                    if not raw:
                        return None
                    try:
                        return json.loads(raw)
                    except (json.JSONDecodeError, ValueError):
                        return raw.decode("utf-8", errors="replace")
                raise urllib.error.HTTPError(
                    f"{base}/{path}", resp.status, resp.reason or "", resp.getheaders(), None
                )
            except (http.client.RemoteDisconnected, ConnectionResetError, BrokenPipeError):
                try:
                    conn.close()
                except Exception:
                    pass
                _deed_conn = None
                if attempt == 0:
                    continue
                raise


def _call_auth(method, path, token, body=None):
    """Like _call_deed but attaches an Authorization: Bearer header — used
    by deed.pocket, whose routes are JWT-gated (unlike every other
    loopback-open Backbone/Deed primitive). Local dev (no DEED_URL) has
    no JWT verification to check a token against, so — same as
    keyauth/jwt already — this call isn't available without a running
    slice.

    Same connection-reuse + one-shot retry shape as _call, against
    Deed's own persistent connection.
    """
    global _deed_conn
    base = _get_deed_url()
    if not base:
        raise RuntimeError(
            "drift: deed pocket requires a running slice (DEED_URL) — not available in local dev"
        )

    data = None
    headers = {"Authorization": f"Bearer {token}"}
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"

    with _deed_conn_lock:
        for attempt in range(2):
            conn, prefix = _ensure_deed_conn(base)
            try:
                conn.request(method, f"{prefix}/{path}", body=data, headers=headers)
                resp = conn.getresponse()
                raw = resp.read()
                if 200 <= resp.status < 300:
                    if not raw:
                        return None
                    try:
                        return json.loads(raw)
                    except (json.JSONDecodeError, ValueError):
                        return raw.decode("utf-8", errors="replace")
                raise urllib.error.HTTPError(
                    f"{base}/{path}", resp.status, resp.reason or "", resp.getheaders(), None
                )
            except (http.client.RemoteDisconnected, ConnectionResetError, BrokenPipeError):
                try:
                    conn.close()
                except Exception:
                    pass
                _deed_conn = None
                if attempt == 0:
                    continue
                raise


class _PocketNS:
    """An app's actual data (Deed.Pocket) — E2EE, content-keyed, following
    an identity across every device link has enrolled. The crypto work
    happens entirely client-side before anything reaches this primitive;
    Pocket never encrypts or decrypts the payload itself. Every call takes
    ``token`` explicitly (the JWT keyauth.verify returned) rather than
    holding hidden session state — matching the rest of this SDK's
    stateless posture inside an Atomic function invocation. The token's
    ``sub`` is the only identity a call can read or write under; there is
    no way to name a different one."""

    def set(self, token, key, blob):
        """Store blob under key for whichever identity token resolves to."""
        _call_auth("POST", "deed/pocket/set", token, {"key": key, "blob": blob})

    def get(self, token, key):
        """Return the blob stored under key for token's identity.
        Propagates as an error if no such key exists."""
        resp = _call_auth("GET", f"deed/pocket/get?key={urllib.parse.quote(key)}", token)
        return resp.get("blob") if isinstance(resp, dict) else None

    def delete(self, token, key):
        """Remove key for token's identity. Propagates as an error if no
        such key exists."""
        _call_auth("POST", "deed/pocket/delete", token, {"key": key})

    def list(self, token):
        """Return every key stored under token's identity — never another
        identity's, even by guessing."""
        resp = _call_auth("GET", "deed/pocket/list", token)
        return resp if isinstance(resp, list) else []


class _Deed:
    """Deed is the entrypoint for every identity primitive: keyauth, jwt,
    vault, link, pocket."""

    def __init__(self):
        self.keyauth = _KeyAuthNS()
        self.jwt = _JWTNS()
        self.vault = _VaultNS()
        self.link = _LinkNS()
        self.pocket = _PocketNS()


deed = _Deed()


# ---------------------------------------------------------------------------
# Edge: slice-to-slice links (inter-slice networking — unrelated to
# deed.link, which enrolls DEVICES for one identity rather than calling
# another slice). A link is an Edge fact, declared under edge.links in the
# Driftfile:
#
#   edge:
#     links: [billing, docs]
# ---------------------------------------------------------------------------

def _link_env_name(name):
    return "DRIFT_LINK_" + re.sub(r"[^A-Z0-9]", "_", name.upper()) + "_URL"


class _SliceClient:
    def __init__(self, name):
        self.name = name

    def _url(self, path):
        base = os.environ.get(_link_env_name(self.name))
        if not base:
            raise RuntimeError(
                f'drift: slice "{self.name}" is not linked: declare it under edge.links '
                "in the Driftfile"
            )
        return base.rstrip("/") + "/" + str(path).lstrip("/")

    def request(self, method, path, headers=None, body=None):
        """Call the linked slice. The X-Drift-Slice identity header is attached
        last, and a caller's own X-Drift-Slice is dropped in any letter case, so
        a caller cannot relabel the call. It is omitted when the runtime
        supplies no identity: an empty header would assert an identity of ""
        rather than none. See caller_slice for why the header is a label and
        never evidence."""
        url = self._url(path)
        own = os.environ.get("DRIFT_SLICE", "")
        h = {}
        for k, v in (headers or {}).items():
            if own and k.lower() == "x-drift-slice":
                continue
            h[k] = v
        if own:
            h["X-Drift-Slice"] = own
        return http_request(method, url, headers=h, body=body)

    def get(self, path):
        return self.request("GET", path)

    def post(self, path, body=None):
        return self.request(
            "POST", path,
            headers={"Content-Type": "application/json"},
            body=json.dumps(body) if body is not None else None,
        )


class _Edge:
    """Edge is the entrypoint for calling another slice of the same owner that
    this slice links to under edge.links in the Driftfile."""

    def slice(self, name):
        """A client for a slice linked under edge.links. The call stays
        inside Drift and carries this slice's identity (X-Drift-Slice) as a
        label when the runtime supplies one."""
        return _SliceClient(name)


edge = _Edge()


def slice(name):
    """Deprecated: use drift.edge.slice(name), which returns exactly the same
    client. This spelling keeps working, with the same behaviour."""
    return _SliceClient(name)


def caller_slice(req):
    """The linked slice that called this request, or "" if not via a link.

    It reads a header the caller writes, so it is a label for logging and
    routing and authorises nothing."""
    headers = (req or {}).get("headers") or {}
    for k, v in headers.items():
        if k.lower() == "x-drift-slice":
            return v
    return ""


def env(key):
    """An environment variable value ("" if unset)."""
    return os.environ.get(key, "")


# The sacred triad is the SOLE entrypoint for state primitives — remove the
# top-level names so everything stateful goes through drift.backbone.
del secret, cache, nosql, blob, lock, queue, sql, SQL
