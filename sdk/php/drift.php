<?php
/**
 * Drift SDK for PHP Atomic functions.
 *
 * == HOW A DEPLOYED FUNCTION IS CALLED
 *
 * `drift atomic deploy` generates a wrapper that require_once's your file and
 * calls your function BY NAME. So a deployed function must:
 *
 *   1. be a top-level `function`, so the wrapper can call it by the name the
 *      Driftfile's `handler:` gives.
 *   2. return the 3-element array `[$status, $message, $payload]`.
 *
 * The signature differs by method, because the wrapper unwraps the body for
 * you on writes:
 *
 *   GET                      function my_handler($req)
 *   POST/PUT/DELETE/PATCH    function my_handler($body, $req)
 *
 *   // Driftfile: name get:expenses, handler get_expenses
 *   function get_expenses($req) {
 *       $rows = \Drift\Backbone\sql('ledger')->query('SELECT * FROM expenses');
 *       return [200, 'OK', ['count' => count($rows), 'expenses' => $rows]];
 *   }
 *
 * You do NOT call \Drift\run yourself — the generated wrapper does.
 * `drift atomic new` scaffolds exactly this shape.
 *
 * This single-file SDK provides:
 *   - \Drift\run($handler): the entry point the generated wrapper calls.
 *     Deployed (DRIFT_RUNTIME set) one process serves many calls: it reads
 *     newline-delimited envelopes until stdin closes and writes one reply line
 *     per envelope (\Drift\LOOP_PROTOCOL); otherwise it starts the local
 *     development server. For each call TMPDIR, HOME and the DRIFT_SECRET_
 *     variables are the envelope's, in getenv(), $_ENV and $_SERVER alike. What
 *     a handler echoes or prints, and PHP's own warnings and notices, go to
 *     stderr, the function's log; writing the STDOUT constant yourself puts a
 *     stray line on the reply stream and the slice fails that call. The
 *     directory sys_get_temp_dir(), tempnam() and tmpfile() use is the worker's
 *     own, emptied after every call, not the envelope's: PHP resolves it once
 *     and keeps it. A handler that throws ends the process.
 *   - A start check: a process the slice starts only to learn that it starts
 *     (DRIFT_INVOKE=probe1, stdin closed) gets one hello line and exit status 0
 *     from \Drift\run, \Drift\run_sse and \Drift\run_ws, before a request is
 *     read and without calling the handler, as the platform defines it
 *     (src/slice/src/atomic/protocol.rs in cloud/platform, which owns the
 *     contract); \Drift\PROBE_PROTOCOL is the version this SDK answers.
 *   - \Drift\Backbone\* — the B of the sacred A·B·C triad; the SOLE entrypoint
 *     for every STATE primitive: Secret, Cache, Nosql, queue, Blob, Lock,
 *     sql, Realtime. (There is no \Drift\Secret etc. — go through the
 *     \Drift\Backbone namespace.)
 *   - \Drift\Deed\* — the 4th pillar, identity, verified: KeyAuth, JWT,
 *     Vault, Link, Pocket. A peer of \Drift\Backbone, not one of its
 *     primitives.
 *   - \Drift\log($msg): Writes to stderr (captured by the runner as function logs).
 *   - \Drift\http_request(): Outbound HTTP from within a function.
 *   - \Drift\Edge\slice($name) / \Drift\caller_slice($req): slice-to-slice
 *     links, declared under edge.links in the Driftfile (unrelated to
 *     \Drift\Deed\Link, which enrolls a DEVICE for one identity — not the
 *     same thing as calling another SLICE). \Drift\slice($name) is the
 *     deprecated spelling of \Drift\Edge\slice($name).
 *
 * All backbone helpers use only PHP built-ins -- zero external dependencies.
 */

namespace Drift {

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

/**
 * The loop \Drift\run serves under DRIFT_RUNTIME, by number: newline-delimited
 * envelopes in, one reply line per envelope out, until stdin closes. The CLI
 * looks for this constant in the SDK a function resolves to, and declares the
 * loop for the function only when it finds it.
 */
const LOOP_PROTOCOL = 1;

/**
 * The version of the start check this SDK answers, by number. Before a deploy
 * replaces the function that serves, the slice starts the new version once with
 * DRIFT_INVOKE=probe<PROBE_PROTOCOL> and stdin closed, and wants one hello line
 * on stdout and exit status 0, with the handler never called. A deploy declares
 * the check by this number, and the slice runs it only for a function that did.
 * The platform owns the contract (src/slice/src/atomic/protocol.rs in
 * cloud/platform, "The start check").
 */
const PROBE_PROTOCOL = 1;

/**
 * Answer the slice's start check when this process was started as one.
 *
 * Started to learn only that it starts, the process says hello on the response
 * stream and leaves with status 0, before a request is read and before the
 * handler is touched.
 */
function _answer_start_check(): void {
    if (getenv('DRIFT_INVOKE') !== 'probe' . PROBE_PROTOCOL) {
        return;
    }
    _write_line('{"hello":{"proto":"drift-probe","v":' . PROBE_PROTOCOL . '}}');
    exit(0);
}

/**
 * Serve the handler.
 *
 * Under DRIFT_RUNTIME (a deployed function, or a trigger's spawn) this is the
 * loop LOOP_PROTOCOL names: one process reads envelopes until stdin closes and
 * answers each with one line, with TMPDIR, HOME and the DRIFT_SECRET_ variables
 * set from the envelope for that call, a handler's echo and PHP's diagnostics
 * going to stderr, and `rss_bytes` in every reply. Without it, a local
 * development server.
 */
function run(callable $handler): void {
    _answer_start_check();
    if (getenv('DRIFT_RUNTIME')) {
        _run_deployed($handler);
    } else {
        _run_local($handler);
    }
}

/**
 * The deployed loop: the slice (or a trigger's spawn) writes newline-delimited
 * envelopes to stdin and reads one reply line per envelope from stdout, and
 * stdin closing ends the process with status 0. A trigger's spawn is the same
 * loop with one envelope, no trailing newline, and stdin closed at once.
 *
 * The reply is written to the STDOUT constant and nothing else may reach it.
 * PHP cannot duplicate a file descriptor from userland, so a handler's `echo`
 * and `print` are caught by an output buffer that passes them to stderr, and
 * PHP's own diagnostics (warnings, notices, an uncaught exception) are sent to
 * stderr by configuration: stderr is the function's log. A handler that writes
 * to the STDOUT constant itself puts a stray line on the response stream; the
 * slice reads it as the reply, cannot parse it, fails that call and retires the
 * worker.
 *
 * A handler that throws ends the process, as it does in a one-shot spawn, and
 * the slice reports how from the exit status and stderr.
 */
function _run_deployed(callable $handler): void {
    ini_set('display_errors', 'stderr');
    ini_set('log_errors', '1');

    $apply = _envelope_environment();
    $scratch = _claim_scratch_directory();
    try {
        while (($line = fgets(STDIN)) !== false) {
            $raw = trim($line);
            if ($raw === '') {
                continue;
            }
            // The directory is in place for every call, even when what held it
            // (the temporary directory the worker was started with) has been
            // removed since the last.
            if ($scratch !== null && !is_dir($scratch)) {
                @mkdir($scratch, 0700, true);
            }
            $resp = _call_with_output_to_stderr($handler, $raw, $apply);
            if ($scratch !== null) {
                _empty_directory($scratch);
            }
            // Nothing exits for the slice to weigh with wait4, so the process
            // reports its own high-water mark.
            $rss = is_array($resp) ? _peak_rss_bytes() : 0;
            if ($rss > 0) {
                $resp['rss_bytes'] = $rss;
            }
            // A reply that cannot be encoded throws rather than putting an
            // empty line on the response stream.
            if (!_write_line(json_encode($resp, JSON_THROW_ON_ERROR))) {
                return; // the slice stopped reading
            }
        }
    } finally {
        if ($scratch !== null) {
            _empty_directory($scratch);
            @rmdir($scratch);
        }
    }
}

/**
 * What an envelope sets in the process environment for the call it carries,
 * as a function to call with the decoded request ahead of the handler.
 *
 * A one-shot child gets its scratch directory and its secrets at spawn; a
 * process that serves many calls was spawned once, so each envelope's values
 * are applied before its handler runs: TMPDIR and HOME become the envelope's
 * `tmpdir` (when it is an absolute path), every `secrets` entry becomes
 * DRIFT_SECRET_<NAME> and every `secrets_previous` entry
 * DRIFT_SECRET_<NAME>_PREVIOUS, and a secret variable an earlier envelope set
 * is removed when this one no longer carries it. Only variables this function
 * set from an envelope are ever removed.
 *
 * A variable is set where a handler can read it three ways, and the three agree:
 * getenv() (which is what the SDK's own accessors read), $_ENV and $_SERVER.
 * $_ENV and $_SERVER are filled once at start, so without this a rotated secret
 * read from either would be the first call's.
 */
function _envelope_environment(): callable {
    $held = [];
    return static function ($req) use (&$held): void {
        $vars = [];
        if (is_array($req)) {
            $dir = $req['tmpdir'] ?? null;
            if (is_string($dir) && str_starts_with($dir, '/')) {
                $vars['TMPDIR'] = $dir;
                $vars['HOME'] = $dir;
            }
            foreach (['secrets' => '', 'secrets_previous' => '_PREVIOUS'] as $member => $suffix) {
                $carried = $req[$member] ?? null;
                if (!is_array($carried)) {
                    continue;
                }
                foreach ($carried as $name => $value) {
                    $name = strtoupper((string) $name);
                    if ($name === '' || !is_string($value) || strpbrk($name, "=\0") !== false || str_contains($value, "\0")) {
                        continue;
                    }
                    $vars['DRIFT_SECRET_' . $name . $suffix] = $value;
                }
            }
        }
        foreach (array_keys($held) as $name) {
            if (!array_key_exists($name, $vars)) {
                putenv($name);
                unset($_ENV[$name], $_SERVER[$name], $held[$name]);
            }
        }
        foreach ($vars as $name => $value) {
            putenv("$name=$value");
            $_ENV[$name] = $value;
            $_SERVER[$name] = $value;
            if (str_starts_with($name, 'DRIFT_SECRET_')) {
                $held[$name] = true;
            }
        }
    };
}

/**
 * The directory sys_get_temp_dir(), tempnam() and tmpfile() use for the life of
 * a worker, and the rule that keeps it per call.
 *
 * PHP asks for the temporary directory once, the first time any of them needs
 * it, and keeps the answer: setting TMPDIR for a later call changes what
 * getenv() says and nothing else. The slice removes each envelope's directory
 * after the call, so a worker that let PHP resolve it from the first envelope
 * would find tempnam() and tmpfile() failing from the second call on, and a
 * worker that let it fall to the shared /tmp would leave files that outlive the
 * call. So the worker makes a directory of its own before anything has asked,
 * lets PHP resolve to that, and empties it after every call: a file written in
 * one call is not there for the next, and the directory is removed when the
 * worker ends. TMPDIR and HOME still name the envelope's directory for the
 * call; this is the directory PHP's own functions use.
 *
 * Null when it cannot be done (no directory could be made, or PHP resolved the
 * temporary directory before this ran, as a function's own top-level code can
 * do): the reason is written to stderr and files in PHP's directory are left
 * where they are.
 */
function _claim_scratch_directory(): ?string {
    $base = getenv('TMPDIR');
    $base = is_string($base) && $base !== '' ? rtrim($base, '/') : '/tmp';
    $dir = $base . '/drift-php-' . getmypid() . '-' . bin2hex(random_bytes(6));
    if (!@mkdir($dir, 0700)) {
        fwrite(STDERR, "drift-sdk: no scratch directory of its own could be made in $base; files PHP writes to its temporary directory are not removed between calls\n");
        return null;
    }
    $before = getenv('TMPDIR');
    putenv("TMPDIR=$dir");
    $resolved = sys_get_temp_dir();
    putenv($before === false ? 'TMPDIR' : "TMPDIR=$before");
    if ($resolved !== $dir) {
        @rmdir($dir);
        fwrite(STDERR, "drift-sdk: PHP's temporary directory was already resolved to $resolved, so it is shared by every call: files in it are not removed between calls\n");
        return null;
    }
    return $dir;
}

/** Remove everything in a directory and leave the directory. Links are removed, never followed. */
function _empty_directory(string $dir): void {
    foreach (@scandir($dir) ?: [] as $entry) {
        if ($entry === '.' || $entry === '..') {
            continue;
        }
        $path = "$dir/$entry";
        if (is_dir($path) && !is_link($path)) {
            _empty_directory($path);
            @rmdir($path);
        } else {
            @unlink($path);
        }
    }
}

/**
 * This process's peak resident size in bytes: VmHWM in /proc/self/status
 * (memory_get_peak_usage is PHP's heap, not the process). Zero where the file
 * cannot be read, and the reply then carries no `rss_bytes`.
 */
function _peak_rss_bytes(): int {
    $status = @file_get_contents('/proc/self/status');
    if (is_string($status) && preg_match('/^VmHWM:\s+(\d+)\s+kB/m', $status, $m) === 1) {
        return (int) $m[1] * 1024;
    }
    return 0;
}

/**
 * One envelope through the handler, with whatever the handler prints going to
 * stderr as it is printed. A buffer the handler opened and left open is closed
 * into this one afterwards, so nothing it holds is lost or reaches stdout.
 */
function _call_with_output_to_stderr(callable $handler, string $raw, ?callable $before = null) {
    $level = ob_get_level();
    ob_start(static function (string $chunk): string {
        fwrite(STDERR, $chunk);
        return '';
    }, 1);
    try {
        return _answer($handler, $raw, $before);
    } finally {
        while (ob_get_level() > $level) {
            ob_end_flush();
        }
    }
}

/** Write one line to the response stream, whole, and flush it. False when the stream is closed. */
function _write_line(string $line): bool {
    $data = $line . "\n";
    $length = strlen($data);
    for ($done = 0; $done < $length;) {
        $n = @fwrite(STDOUT, substr($data, $done));
        if ($n === false || $n === 0) {
            return false;
        }
        $done += $n;
    }
    return @fflush(STDOUT);
}

/**
 * What is done to one envelope, however many a process serves: the text is
 * decoded (text that is not JSON is a null request), the query string becomes
 * an array, `$before` sees the request and runs ahead of the handler (a
 * caller's per-call setup), and the handler's reply is returned as it gave it.
 */
function _answer(callable $handler, string $raw, ?callable $before = null) {
    $req = json_decode($raw, true);
    if (is_array($req) && isset($req['query']) && is_string($req['query'])) {
        $parsed = [];
        parse_str($req['query'], $parsed);
        $req['query'] = $parsed;
    }
    if ($before !== null) {
        $before($req);
    }
    return $handler($req);
}

/**
 * Turn a wrapper's response array into the body and headers to write, using the
 * same rule the slice applies to a deployed function
 * (Atomic::build_func_response): a Content-Type that is not JSON means
 * `payload` is a base64 string to be written raw, and anything else gets the
 * {status, message, payload} envelope.
 *
 * It exists so `drift atomic run` and a deployed function disagree about
 * nothing. A local server that always enveloped would let someone build a
 * webhook or an OAuth endpoint locally, watch it work, and find the envelope
 * back the first time it ran on a slice.
 *
 * @return array{0: int, 1: string, 2: array<string,string>} status, body, headers
 */
function _render_response(array $resp): array {
    $headers = $resp['headers'] ?? [];
    $status = $resp['status'] ?? 200;
    // The response format the Driftfile declares, set by `drift atomic run`.
    $mode = getenv('DRIFT_RESPONSE') ?: '';

    if ($mode === 'json') {
        if (!in_array('content-type', array_map('strtolower', array_keys($headers)), true)) {
            $headers['Content-Type'] = 'application/json';
        }
        return [$status, json_encode($resp['payload'] ?? null), $headers];
    }
    if ($mode === 'raw') {
        $payload = $resp['payload'] ?? null;
        if (is_string($payload)) {
            $text = explode('=', str_replace(["\r", "\n"], '', $payload))[0];
            if (preg_match('#\A[A-Za-z0-9+/]*\z#', $text) === 1) {
                return [$status, (string)base64_decode($text), $headers];
            }
        }
        $error = ['error' => 'this function answers raw, so its payload must be a base64 string'];
        return [500, json_encode($error), ['Content-Type' => 'application/json']];
    }

    $ct = $headers['Content-Type'] ?? $headers['content-type'] ?? '';
    $isJson = $ct === '' || $ct === 'application/json' || str_starts_with($ct, 'application/json;');

    if (!$isJson) {
        // The payload travels as base64 for the same reason it does on the
        // wire: it may be bytes that are not text at all.
        return [$status, base64_decode((string)($resp['payload'] ?? ''), true) ?: '', $headers];
    }

    $headers['Content-Type'] = 'application/json';
    $body = [
        'status' => $resp['status'] ?? null,
        'message' => $resp['message'] ?? null,
        'payload' => $resp['payload'] ?? null,
    ];
    return [$status, json_encode($body), $headers];
}

function _run_local(callable $handler): void {
    $port = (int)(getenv('PORT') ?: '8080');
    $server = stream_socket_server("tcp://0.0.0.0:$port", $errno, $errstr);
    if (!$server) {
        fwrite(STDERR, "drift-sdk: failed to start server: $errstr ($errno)\n");
        exit(1);
    }
    fwrite(STDERR, "drift-sdk: local server starting on :$port\n");

    while ($client = @stream_socket_accept($server, -1)) {
        try {
            $request_line = fgets($client);
            if (!$request_line) { fclose($client); continue; }
            $parts = explode(' ', trim($request_line));
            if (count($parts) < 2) { fclose($client); continue; }
            $method = $parts[0];
            $path_str = $parts[1];

            $headers = [];
            while (($line = fgets($client)) && trim($line) !== '') {
                $pair = explode(': ', trim($line), 2);
                if (count($pair) === 2) {
                    $headers[strtolower($pair[0])] = $pair[1];
                }
            }

            $body = null;
            if (isset($headers['content-length'])) {
                $raw = fread($client, (int)$headers['content-length']);
                $decoded = json_decode($raw, true);
                $body = ($decoded !== null) ? $decoded : $raw;
            }

            $parsed = parse_url($path_str);
            $req = [
                'path' => $parsed['path'] ?? '/',
                'headers' => $headers,
                'query' => $parsed['query'] ?? '',
                'body' => $body,
            ];

            $resp = $handler($req);
            [$status, $out, $outHeaders] = _render_response($resp);

            $response = "HTTP/1.1 $status OK\r\n";
            foreach ($outHeaders as $k => $v) {
                $response .= "$k: $v\r\n";
            }
            $response .= "Content-Length: " . strlen($out) . "\r\n";
            $response .= "\r\n";
            $response .= $out;

            fwrite($client, $response);
        } catch (\Throwable $e) {
            fwrite(STDERR, "drift-sdk: {$e->getMessage()}\n");
        } finally {
            @fclose($client);
        }
    }
}

// ---------------------------------------------------------------------------
// Backbone transport
// ---------------------------------------------------------------------------

$_backbone_url = null;

function _get_backbone_url(): string {
    global $_backbone_url;
    if ($_backbone_url === null) {
        $_backbone_url = getenv('BACKBONE_URL') ?: '';
    }
    return $_backbone_url;
}

$_deed_url = null;

// Deed has its own listener/port now (DEED_URL), separate from Backbone's
// — see _call_deed below.
function _get_deed_url(): string {
    global $_deed_url;
    if ($_deed_url === null) {
        $_deed_url = getenv('DEED_URL') ?: '';
    }
    return $_deed_url;
}

// _backbone_http issues a request over TCP (file_get_contents opens a fresh
// connection per call, so no persistent-connection thrashing concern
// between different hosts/ports). Returns [status_code, body]. Stdlib only —
// the http stream wrapper. $extra_headers is a one-off escape hatch for
// Drift\Deed\Pocket, the one call shape in this file that needs a bearer
// token attached (every other Backbone/Deed primitive is loopback-open); it
// defaults to [] so every existing call site is unaffected. $base defaults
// to Backbone's URL; _call_deed passes Deed's own URL instead, since Deed
// lives on a separate port.
function _backbone_http(string $method, string $path, ?string $body, string $content_type, array $extra_headers = [], ?string $base = null): array {
    $base = $base ?? _get_backbone_url();
    // TLS verification is explicit even though Backbone is loopback in
    // production — keeps the policy uniform with http_request().
    $opts = [
        'http' => ['method' => $method, 'ignore_errors' => true],
        'ssl'  => ['verify_peer' => true, 'verify_peer_name' => true],
    ];
    $header_str = '';
    if ($body !== null) {
        $header_str .= "Content-Type: $content_type\r\n";
    }
    foreach ($extra_headers as $name => $value) {
        $header_str .= "$name: $value\r\n";
    }
    if ($header_str !== '') {
        $opts['http']['header'] = $header_str;
    }
    if ($body !== null) {
        $opts['http']['content'] = $body;
    }
    $result = @file_get_contents("$base/$path", false, stream_context_create($opts));
    $status = 0;
    if (isset($http_response_header[0]) && preg_match('#^HTTP/\S+\s+(\d+)#', $http_response_header[0], $m)) {
        $status = (int) $m[1];
    }
    return [$status, $result === false ? null : $result];
}

/**
 * Thrown when Backbone answers a non-2xx. See _call for why this exists.
 *
 * A class of its own rather than \RuntimeException so a caller can tell a
 * refusal from the store apart from a bug in their own handler, which is the
 * distinction that decides whether retrying is sensible.
 */
class BackboneError extends \RuntimeException {}

function _call(string $method, string $path, $body = null) {
    // `drift atomic run --sql` sets DRIFT_SQL_URL: a local database that takes
    // the SQL calls.
    $base = str_starts_with($path, 'sql/') ? (getenv('DRIFT_SQL_URL') ?: '') : '';
    if ($base === '') $base = _get_backbone_url();
    if ($base === '') return _call_local($method, $path, $body);
    [$status, $result] = _backbone_http($method, $path, $body !== null ? json_encode($body) : null, 'application/json', [], $base);

    // A NON-2XX BODY IS AN ERROR, NOT DATA.
    //
    // `$status` was read here and then never consulted again, so a 404, a 401 or
    // a 500 body came back to the caller AS THE VALUE. `Secret::get` on an
    // undeclared name returned the refusal text, and a guard shaped like
    // `if ($token !== '')` took the wrong branch holding an error message.
    //
    // PHP was the last of the six SDKs without this check — Go's
    // callBackboneHTTP has it with a comment saying why, Node's `_call` has it,
    // and Ruby has `_check_backbone_status!`. `_call_raw` IN THIS FILE already
    // checked (`$status >= 200 && $status < 300`), which is what makes this an
    // oversight rather than a decision.
    //
    // The message names the status AND carries the slice's own words, as every
    // SDK's does, so a caller can tell a missing queue from any other failure.
    if ($status >= 400) {
        $msg = trim((string) $result);
        throw new BackboneError("drift: backbone $path: HTTP $status" . ($msg === '' ? '' : ": $msg"));
    }

    if ($status === 204 || $result === null || $result === '') return null;
    $decoded = json_decode($result, true);
    return ($decoded !== null) ? $decoded : $result;
}

function _call_raw(string $method, string $path, string $data_bytes, string $content_type = 'application/octet-stream'): ?string {
    // Local dev goes through the SAME dispatch every other primitive uses. This
    // used to `return null` here, before building a query string or touching the
    // store at all — so a local Blob::put reported success, wrote nothing, and
    // the matching get came back null. That reads as "blobs are broken" rather
    // than "blobs are not implemented", which is the worse of the two.
    if (_get_backbone_url() === '') {
        $r = _call_local($method, $path, $data_bytes);
        return is_string($r) ? $r : null;
    }
    [$status, $result] = _backbone_http($method, $path, $data_bytes, $content_type);
    return ($status >= 200 && $status < 300) ? $result : null;
}

// The page sizes the platform applies to a list read. Mirrored by the local store
// so a local run truncates where a slice would, and used as the page size list_all
// walks with. Referenced from Drift\Backbone as \Drift\LIST_MAX — an unqualified
// constant falls back to the global namespace, never to the parent one.
const LIST_DEFAULT = 100;
const LIST_MAX = 1000;

// In-memory backbone for local dev.
$_local_store = [
    'nosql' => [], 'cache' => [], 'queues' => [],
    'blobs' => [], 'locks' => [], 'next_id' => 0,
];

/**
 * The position a local document key encodes. The local store mints keys from its
 * own counter, so ordering by that value IS insertion order — the same guarantee
 * a slice gets from its order index, reached differently because the two mint
 * keys differently. A key that is not a number sorts as 0 and falls back to the
 * string compare beside it.
 */
function _local_key_index($key): int {
    return is_numeric($key) ? (int) $key : 0;
}

/**
 * The ONE address a blob has in the local store. put and get must derive it the
 * same way or they address different things while both reporting success —
 * precisely the defect this replaced, where the put never reached the store and
 * the get read a `name` query parameter the bucket/key wire format never sends.
 */
function _blob_address(string $bucket, string $key): string {
    return "$bucket/$key";
}

/** The most `field=…&value=…` pairs one filtered read may combine on a slice. */
const MAX_FILTER_PAIRS = 8;

/**
 * Every field and value a list query carries, in order, refused where the slice
 * refuses them: unequal numbers of each, more than MAX_FILTER_PAIRS pairs, or an
 * empty field or value among several. One pair or none is not checked, and reads
 * as it always has.
 */
function _local_filter_pairs(string $qs): array {
    $fields = [];
    $values = [];
    foreach (explode('&', $qs) as $pair) {
        if ($pair === '') continue;
        $kv = explode('=', $pair, 2);
        $k = urldecode($kv[0]);
        $v = urldecode($kv[1] ?? '');
        if ($k === 'field') $fields[] = $v;
        if ($k === 'value') $values[] = $v;
    }
    if (count($fields) <= 1 && count($values) <= 1) return [$fields, $values];
    if (count($fields) !== count($values)) {
        throw new \RuntimeException(sprintf(
            'drift: backbone nosql/list: HTTP 400: a filter pairs each field with a value by position: got %d field(s) and %d value(s)',
            count($fields), count($values)));
    }
    if (count($fields) > MAX_FILTER_PAIRS) {
        throw new \RuntimeException(sprintf(
            'drift: backbone nosql/list: HTTP 400: a filter combines at most %d fields, got %d',
            MAX_FILTER_PAIRS, count($fields)));
    }
    foreach (array_merge($fields, $values) as $s) {
        if ($s === '') {
            throw new \RuntimeException('drift: backbone nosql/list: HTTP 400: every field and value in a filter must be non-empty');
        }
    }
    return [$fields, $values];
}

/**
 * Whether $doc's top-level fields equal EVERY pair. No pair, or a single pair
 * with an empty field, filters nothing.
 */
function _local_matches_every(array $doc, array $fields, array $values): bool {
    if (count($fields) === 0 || (count($fields) === 1 && $fields[0] === '')) return true;
    foreach ($fields as $i => $f) {
        if ((string)($doc[$f] ?? '') !== ($values[$i] ?? '')) return false;
    }
    return true;
}

/**
 * The slice's rule for a single-segment resource name such as a queue: an
 * alphanumeric first byte, then alphanumerics and `. _ -`, at most 255 bytes.
 */
function _local_valid_name(string $s): bool {
    return strlen($s) >= 1 && strlen($s) <= 255 && preg_match('/\A[A-Za-z0-9][A-Za-z0-9._-]*\z/', $s) === 1;
}

/**
 * Create, empty, every queue DRIFT_DECLARED_QUEUES names that the local store
 * does not hold yet. The CLI sets it for a local run from the Driftfile's
 * declared queues, as `drift file apply` creates them on a slice before
 * anything runs. A queue it does not name still has to be pushed to first.
 */
function _ensure_declared_queues(): void {
    global $_local_store;
    foreach (explode(',', (string) getenv('DRIFT_DECLARED_QUEUES')) as $name) {
        $name = trim($name);
        if ($name !== '' && _local_valid_name($name) && !isset($_local_store['queues'][$name])) {
            $_local_store['queues'][$name] = ['msgs' => [], 'next_id' => 0];
        }
    }
}

/** The slice's message timestamp: RFC 3339 in UTC with nine fractional digits. */
function _queue_timestamp(): string {
    [$usec, $sec] = explode(' ', microtime());
    return gmdate('Y-m-d\TH:i:s', (int) $sec) . sprintf('.%09dZ', (int) floor((float) $usec * 1e6) * 1000);
}

function _call_local(string $method, string $path, $body = null) {
    global $_local_store;
    $s = &$_local_store;

    $parts = explode('?', $path, 2);
    $base_path = $parts[0];
    $query = [];
    if (isset($parts[1])) parse_str($parts[1], $query);

    // NoSQL
    if ($base_path === 'write' && $method === 'POST') {
        $col = ($body ?? [])['collection'] ?? 'default';
        if (!isset($s['nosql'][$col])) $s['nosql'][$col] = [];
        $s['next_id']++;
        $key = (string)$s['next_id'];
        // The platform injects the storage key into the stored document, and
        // paging reads it back off the last row. A local document without one
        // reads as un-pageable.
        $doc = ($body ?? []);
        $doc['_key'] = $key;
        $s['nosql'][$col][$key] = $doc;
        return ['key' => $key];
    }
    if ($base_path === 'read' && $method === 'GET') {
        $col = $query['collection'] ?? 'default';
        return ($s['nosql'][$col] ?? [])[$query['key'] ?? ''] ?? null;
    }
    if ($base_path === 'nosql/list' && $method === 'GET') {
        $col = $query['collection'] ?? 'default';
        // Every `field=…&value=…` pair, paired by position. Several are ANDed,
        // and refused on the same grounds the slice refuses them. parse_str keeps
        // only the last of a repeated key, so the pairs are read from the path.
        [$fields, $values] = _local_filter_pairs($parts[1] ?? '');
        $field = $fields[0] ?? null;
        $order = (string)($query['order'] ?? '');

        // The slice refuses an order it does not recognise rather than serving an
        // unordered read under the caller's name for one, and refuses the
        // combination with a filter because the field index carries no order.
        // Accepting either here would hide the failure until deployment.
        if ($order !== '' && $order !== 'insertion') {
            throw new \RuntimeException("drift: backbone nosql/list: HTTP 400: unknown order \"$order\"");
        }
        if ($order === 'insertion' && $field !== null) {
            throw new \RuntimeException('drift: backbone nosql/list: HTTP 400: order=insertion cannot be combined with a field filter');
        }

        $docs = $s['nosql'][$col] ?? [];
        // Walk in a DEFINED order, like the platform's ordered walk, and apply the
        // same page cap — a local store answering every read in full would hide
        // the truncation a paged read exists to avoid.
        //
        // The comparator is also what the cursor compares against, so paging
        // resumes in whichever order was asked for. strcmp, not <=, for the
        // default: an array key that looks like an integer is STORED as one, and
        // PHP compares two numeric strings NUMERICALLY — which would disagree
        // with the bytewise sort and both skip and repeat rows.
        $cmp = $order === 'insertion'
            ? static function ($a, $b): int {
                $ia = _local_key_index($a);
                $ib = _local_key_index($b);
                return $ia !== $ib ? $ia <=> $ib : strcmp((string)$a, (string)$b);
            }
            : static fn($a, $b): int => strcmp((string)$a, (string)$b);

        $after = (string)($query['after'] ?? '');
        $limit = (int)($query['limit'] ?? 0);
        if ($limit <= 0) $limit = LIST_DEFAULT;
        if ($limit > LIST_MAX) $limit = LIST_MAX;
        $keys = array_keys($docs);
        usort($keys, $cmp);
        $results = [];
        foreach ($keys as $k) {
            if ($after !== '' && $cmp($k, $after) <= 0) continue;
            $doc = $docs[$k];
            if (!_local_matches_every($doc, $fields, $values)) continue;
            $results[] = $doc;
            if (count($results) >= $limit) break;
        }
        return $results;
    }
    if ($base_path === 'nosql/drop' && $method === 'POST') {
        unset($s['nosql'][$query['collection'] ?? 'default']);
        return null;
    }

    // Cache
    if ($base_path === 'cache/set' && $method === 'POST') {
        $s['cache'][($body ?? [])['key'] ?? ''] = ($body ?? [])['value'] ?? null;
        return null;
    }
    if ($base_path === 'cache/get' && $method === 'GET') {
        return $s['cache'][$query['key'] ?? ''] ?? null;
    }
    if ($base_path === 'cache/del') {
        unset($s['cache'][$query['key'] ?? '']);
        return null;
    }

    // Queue
    //
    // Answered as a slice answers, refusals included: a push names its queue in
    // the body and must carry an object; a pop, a peek and a length name it in
    // the query string and nowhere else; a queue nothing was ever pushed to is a
    // 404. The message is judged by the JSON it encodes to, as the slice judges
    // it: an associative array is an object, and a list or an empty array is not.
    if (str_starts_with($base_path, 'queue/')) _ensure_declared_queues();
    if ($base_path === 'queue/push' && $method === 'POST') {
        $name = ($body ?? [])['queue'] ?? '';
        if (!is_string($name)) throw new BackboneError('drift: backbone queue/push: HTTP 400: invalid JSON');
        $encoded = json_encode(($body ?? [])['body'] ?? null);
        if ($name === '' || !is_string($encoded) || $encoded[0] !== '{') {
            throw new BackboneError('drift: backbone queue/push: HTTP 400: queue and body required');
        }
        if (!_local_valid_name($name)) throw new BackboneError('drift: backbone queue/push: HTTP 400: invalid queue name');
        if (!isset($s['queues'][$name])) $s['queues'][$name] = ['msgs' => [], 'next_id' => 0];
        $id = (string) $s['queues'][$name]['next_id']++;
        $s['queues'][$name]['msgs'][] = [
            'id' => $id,
            'body' => json_decode($encoded, true),
            'timestamp' => _queue_timestamp(),
        ];
        return ['id' => $id];
    }
    if (in_array([$method, $base_path], [['POST', 'queue/pop'], ['GET', 'queue/peek'], ['GET', 'queue/len']], true)) {
        $name = (string) ($query['queue'] ?? '');
        if ($name === '') throw new BackboneError("drift: backbone $base_path: HTTP 400: queue query param required");
        if (!_local_valid_name($name)) throw new BackboneError("drift: backbone $base_path: HTTP 400: invalid queue name");
        if (!isset($s['queues'][$name])) throw new BackboneError("drift: backbone $base_path: HTTP 404: queue $name not found");
        $msgs = &$s['queues'][$name]['msgs'];
        if ($base_path === 'queue/len') return ['length' => count($msgs)];
        if (count($msgs) === 0) return null;
        return $base_path === 'queue/pop' ? array_shift($msgs) : $msgs[0];
    }

    // Blob
    //
    // Addressed by BUCKET AND KEY, which is what the wire format sends. These arms
    // used to read a `name` — the shape from before the bucket/key split — and
    // nothing ever reached them anyway, because _call_raw returned before the
    // dispatch. Both halves are fixed together: one local address for a blob.
    if ($base_path === 'blob/put' && $method === 'POST') {
        $bucket = (string)($query['bucket'] ?? '');
        $key = (string)($query['key'] ?? '');
        if ($bucket === '' || $key === '') {
            throw new \RuntimeException('drift: backbone blob/put: HTTP 400: bucket and key are required');
        }
        $s['blobs'][_blob_address($bucket, $key)] = $body;
        return null;
    }
    if ($base_path === 'blob/get' && $method === 'GET') {
        $bucket = (string)($query['bucket'] ?? '');
        $key = (string)($query['key'] ?? '');
        $addr = _blob_address($bucket, $key);
        // ABSENT IS AN ERROR, matching the slice's 404 and Go's SDK. Returning
        // null would make "never stored" and "stored an empty value" the same
        // answer, which is the defect this whole path is being fixed for.
        if (!array_key_exists($addr, $s['blobs'])) {
            throw new \RuntimeException("drift: backbone blob/get: HTTP 404: no object \"$key\" in bucket \"$bucket\"");
        }
        return $s['blobs'][$addr];
    }

    // Secret — in local dev, read from environment variables (loaded from .env by the CLI)
    if ($base_path === 'secret/get' && $method === 'GET') {
        $name = $query['name'] ?? '';
        $val = getenv($name);
        return $val !== false ? $val : null;
    }

    // Lock
    if ($base_path === 'lock/acquire' && $method === 'POST') {
        $name = ($body ?? [])['name'] ?? '';
        if (isset($s['locks'][$name])) return null;
        $s['next_id']++;
        $token = "local-lock-{$s['next_id']}";
        $s['locks'][$name] = $token;
        return ['token' => $token];
    }
    if ($base_path === 'lock/release' && $method === 'POST') {
        unset($s['locks'][($body ?? [])['name'] ?? '']);
        return null;
    }

    return null;
}

// ---------------------------------------------------------------------------
// JWT error type
// ---------------------------------------------------------------------------

/**
 * Thrown by Drift\Deed\JWT::verify on validation failure. ``reason`` is one
 * of the stable wire strings: malformed, bad_signature, expired,
 * not_yet_valid, wrong_algorithm, wrong_issuer, wrong_audience,
 * invalid_claims, missing_exp, internal_error. Kept at the top level (it is an
 * error type, not a state entrypoint — same reasoning that keeps it out of
 * \Drift\Deed too, even though JWT itself moved there).
 */
class JWTError extends \Exception {
    public string $reason;
    public function __construct(string $reason) {
        parent::__construct("jwt verify: $reason");
        $this->reason = $reason;
    }
}

// ---------------------------------------------------------------------------
// Logging
// ---------------------------------------------------------------------------

function log($msg): void {
    fwrite(STDERR, strval($msg) . "\n");
}

// ---------------------------------------------------------------------------
// HTTP client
// ---------------------------------------------------------------------------

// Default 30s timeout. A function calling a hung remote shouldn't
// hold an Atomic invocation open longer than this; the runner's
// per-invocation deadline is the absolute ceiling.
//
// TLS verification (`verify_peer` + `verify_peer_name`) is set
// explicitly even though both default to true on PHP 5.6+ — making
// the intent visible to anyone reading this for security review.
function http_request(string $method, string $url, ?array $headers = null, $body = null, int $timeout = 30): array {
    $opts = [
        'http' => [
            'method'        => $method,
            'ignore_errors' => true,
            'timeout'       => $timeout,
        ],
        'ssl' => [
            'verify_peer'      => true,
            'verify_peer_name' => true,
        ],
    ];

    $header_str = '';
    if ($headers) {
        foreach ($headers as $k => $v) {
            $header_str .= "$k: $v\r\n";
        }
    }
    if ($body !== null) {
        $opts['http']['content'] = is_string($body) ? $body : json_encode($body);
    }
    if ($header_str) $opts['http']['header'] = $header_str;

    $context = stream_context_create($opts);
    $result = @file_get_contents($url, false, $context);

    $status = 0;
    if (isset($http_response_header[0]) && preg_match('/^HTTP\/\S+ (\d+)/', $http_response_header[0], $m)) {
        $status = (int)$m[1];
    }

    return ['status' => $status, 'body' => $result ?: ''];
}

// ─── SSE ────────────────────────────────────────────────────────────────────

function run_sse(callable $handler): void {
    _answer_start_check();
    if (getenv('DRIFT_RUNTIME')) {
        $input = file_get_contents('php://stdin');
        $req = json_decode($input, true) ?? [];
        $emit = function(string $event, $data) {
            if ($event) fwrite(STDOUT, "event: $event\n");
            fwrite(STDOUT, "data: " . json_encode($data) . "\n\n");
            fflush(STDOUT);
        };
        $handler($req, $emit);
        return;
    }
    _run_local_sse($handler);
}

// Local-dev SSE server. Mirrors `_run_local`'s socket plumbing but writes the
// HTTP response chunks incrementally and flushes after every emit so each
// SSE event reaches the client immediately. PHP's output buffering is the
// usual cause of "events arrive in one burst at the end" — fflush() defeats
// it on the per-connection socket level.
function _run_local_sse(callable $handler): void {
    $port = (int)(getenv('PORT') ?: '8080');
    $server = stream_socket_server("tcp://0.0.0.0:$port", $errno, $errstr);
    if (!$server) {
        fwrite(STDERR, "drift-sdk: failed to start SSE server: $errstr ($errno)\n");
        exit(1);
    }
    fwrite(STDERR, "drift-sdk: local SSE server starting on :$port\n");

    while ($client = @stream_socket_accept($server, -1)) {
        try {
            $request_line = fgets($client);
            if (!$request_line) { fclose($client); continue; }
            $parts = explode(' ', trim($request_line));
            if (count($parts) < 2) { fclose($client); continue; }
            $method = $parts[0];
            $path_str = $parts[1];

            $headers = [];
            while (($line = fgets($client)) && trim($line) !== '') {
                $pair = explode(': ', trim($line), 2);
                if (count($pair) === 2) {
                    $headers[strtolower($pair[0])] = $pair[1];
                }
            }

            $body = null;
            if (isset($headers['content-length'])) {
                $raw = fread($client, (int)$headers['content-length']);
                $decoded = json_decode($raw, true);
                $body = ($decoded !== null) ? $decoded : $raw;
            }

            $parsed = parse_url($path_str);
            $req = [
                'path' => $parsed['path'] ?? '/',
                'headers' => $headers,
                'query' => $parsed['query'] ?? '',
                'body' => $body,
            ];

            fwrite($client,
                "HTTP/1.1 200 OK\r\n" .
                "Content-Type: text/event-stream\r\n" .
                "Cache-Control: no-cache, no-transform\r\n" .
                "Connection: keep-alive\r\n" .
                "X-Accel-Buffering: no\r\n" .
                "\r\n"
            );
            fflush($client);

            $emit = function(string $event, $data) use ($client) {
                if ($event) fwrite($client, "event: $event\n");
                fwrite($client, "data: " . json_encode($data) . "\n\n");
                fflush($client);
            };

            try {
                $handler($req, $emit);
            } catch (\Throwable $e) {
                @fwrite($client, "event: error\ndata: " . json_encode(['error' => $e->getMessage()]) . "\n\n");
            }
        } catch (\Throwable $e) {
            fwrite(STDERR, "drift-sdk: {$e->getMessage()}\n");
        } finally {
            @fclose($client);
        }
    }
}

// ─── WebSocket ──────────────────────────────────────────────────────────────

class WsConn {
    public function read() {
        $line = fgets(STDIN);
        if ($line === false) return null;
        $line = trim($line);
        if ($line === '') return null;
        $decoded = json_decode($line, true);
        return ($decoded !== null) ? $decoded : $line;
    }

    public function write($data): void {
        fwrite(STDOUT, json_encode($data) . "\n");
        fflush(STDOUT);
    }

    public function write_raw(string $msg): void {
        fwrite(STDOUT, $msg . "\n");
        fflush(STDOUT);
    }
}

function run_ws(callable $handler): void {
    _answer_start_check();
    if (getenv('DRIFT_RUNTIME')) {
        $firstLine = fgets(STDIN);
        $req = $firstLine ? json_decode(trim($firstLine), true) : [];
        $conn = new WsConn();
        $handler($req, $conn);
    }
}

// ---------------------------------------------------------------------------
// Slice-to-slice links: the client \Drift\Edge\slice() returns
// ---------------------------------------------------------------------------
//
// Not Backbone — this is inter-slice networking. A link is an Edge fact,
// declared under edge.links in the Driftfile:
//
//   edge:
//     links: [billing, docs]
//
// The entrypoint is \Drift\Edge\slice($name), in the \Drift\Edge namespace
// below; \Drift\slice($name) is its deprecated alias.

function _link_env_name(string $name): string {
    return 'DRIFT_LINK_' . preg_replace('/[^A-Z0-9]/', '_', strtoupper($name)) . '_URL';
}

class SliceClient {
    private string $name;

    public function __construct(string $name) { $this->name = $name; }

    private function _url(string $path): string {
        $base = getenv(_link_env_name($this->name));
        if ($base === false || $base === '') {
            throw new \RuntimeException(
                "drift: slice \"{$this->name}\" is not linked: declare it under edge.links in the Driftfile"
            );
        }
        return rtrim($base, '/') . '/' . ltrim($path, '/');
    }

    /**
     * Call the linked slice. The X-Drift-Slice identity header is attached
     * last, and a caller's own X-Drift-Slice is dropped in any letter case, so
     * a caller cannot relabel the call. It is omitted when the runtime supplies
     * no identity: an empty header would assert an identity of "" rather than
     * none. See caller_slice() for why the header is a label and never evidence.
     */
    public function request(string $method, string $path, ?array $headers = null, $body = null): array {
        $url = $this->_url($path);
        $self = getenv('DRIFT_SLICE') ?: '';
        $h = [];
        foreach ($headers ?? [] as $k => $v) {
            if ($self !== '' && strtolower((string) $k) === 'x-drift-slice') continue;
            $h[$k] = $v;
        }
        if ($self !== '') $h['X-Drift-Slice'] = $self;
        return http_request($method, $url, $h, $body);
    }

    public function get(string $path): array {
        return $this->request('GET', $path);
    }

    public function post(string $path, $body = null): array {
        return $this->request('POST', $path,
            ['Content-Type' => 'application/json'],
            $body === null ? null : json_encode($body));
    }
}

/**
 * Returns exactly what \Drift\Edge\slice($name) returns.
 *
 * @deprecated Use \Drift\Edge\slice($name). This spelling keeps working, with
 * the same behaviour.
 */
function slice(string $name): SliceClient {
    return new SliceClient($name);
}

/**
 * The linked slice that called this request, or "" if not via a link. It reads
 * a header the caller writes, so it is a label for logging and routing and
 * authorises nothing.
 */
function caller_slice(array $req): string {
    $headers = $req['headers'] ?? [];
    foreach ($headers as $k => $v) {
        if (strtolower($k) === 'x-drift-slice') return $v;
    }
    return '';
}

/** An environment variable value ("" if unset). */
function env(string $key): string {
    $v = getenv($key);
    return $v !== false ? $v : '';
}

} // namespace Drift

// ===========================================================================
// Backbone — the B of the sacred A·B·C triad. The SOLE entrypoint for every
// state primitive. Reach these as \Drift\Backbone\Secret::get(...),
// \Drift\Backbone\queue(...), \Drift\Backbone\Realtime::channel(...), etc.
// Nothing stateful lives in the top-level \Drift namespace.
//
// Identity — KeyAuth, JWT, Vault, Link, Pocket — lives under \Drift\Deed,
// a peer of Backbone rather than one of its primitives; see the
// \Drift\Deed namespace at the end of this file.
// ===========================================================================

namespace Drift\Backbone {

use function Drift\_call;
use function Drift\_call_raw;
use function Drift\_backbone_http;
use function Drift\_get_backbone_url;

// ---------------------------------------------------------------------------
// Secret
// ---------------------------------------------------------------------------

class Secret {
    /**
     * Read order:
     *   1. DRIFT_SECRET_<NAME> env var — set by the runner from the
     *      function's Driftfile `secrets:` list. Only path that works
     *      in production: backbone /secret/get is SAT-guarded and the
     *      subprocess does not hold the SAT.
     *   2. HTTP fallback — local-dev only. In production, returns 401.
     */
    public static function get(string $name): string {
        $env_val = getenv('DRIFT_SECRET_' . strtoupper($name));
        if ($env_val !== false) {
            return $env_val;
        }
        $resp = _call('GET', 'secret/get?name=' . urlencode($name));
        return is_string($resp) ? $resp : ($resp !== null ? json_encode($resp) : '');
    }

    /**
     * The value this secret held before it was last replaced, while that is
     * still inside its grace window; '' once it closes.
     *
     * For a credential the handler VERIFIES rather than presents — a webhook
     * signing secret whose sender is still using the old value while they
     * catch up.
     *
     * '' rather than throwing when there is none: that is the normal state,
     * and the caller's branch is the same whether the secret was never
     * replaced, was replaced long ago, or does not exist.
     */
    public static function previous(string $name): string {
        $env_val = getenv('DRIFT_SECRET_' . strtoupper($name) . '_PREVIOUS');
        return $env_val === false ? '' : $env_val;
    }

    public static function set(string $name, string $value): void {
        _call('POST', 'secret/set', ['name' => $name, 'value' => $value]);
    }

    public static function delete(string $name): void {
        _call('DELETE', 'secret/delete?name=' . urlencode($name));
    }
}

// ---------------------------------------------------------------------------
// Cache
// ---------------------------------------------------------------------------

class Cache {
    public static function get(string $key) {
        return _call('GET', 'cache/get?key=' . urlencode($key));
    }

    public static function set(string $key, $value, int $ttl): void {
        $payload = ['key' => $key, 'value' => $value];
        if ($ttl > 0) $payload['ttl'] = $ttl;
        _call('POST', 'cache/set', $payload);
    }

    public static function delete(string $key): void {
        _call('DELETE', 'cache/del?key=' . urlencode($key));
    }
}

// ---------------------------------------------------------------------------
// NoSQL
// ---------------------------------------------------------------------------

class Nosql {
    public static function collection(string $name): NosqlCollection {
        return new NosqlCollection($name);
    }
}

class NosqlCollection {
    private string $name;

    public function __construct(string $name) { $this->name = $name; }

    public function insert($doc): string {
        $payload = ['collection' => $this->name];
        if (is_array($doc)) {
            $payload = array_merge($payload, $doc);
        } else {
            $payload['data'] = $doc;
        }
        $resp = _call('POST', 'write', $payload);
        return is_array($resp) ? ($resp['key'] ?? '') : '';
    }

    public function read(string $key) {
        return _call('GET', 'read?collection=' . urlencode($this->name) . '&key=' . urlencode($key));
    }

    public function get(string $id) {
        $path = 'nosql/list?collection=' . urlencode($this->name) . '&field=_id&value=' . urlencode($id);
        $resp = _call('GET', $path);
        if (is_array($resp) && !empty($resp)) return $resp[0];
        return null;
    }

    public function delete(string $key) {
        return _call('POST', 'nosql/delete?collection=' . urlencode($this->name) . '&key=' . urlencode($key));
    }

    /**
     * Return ONE page of documents, optionally filtered.
     *
     * Every entry in $filter must match: ['group' => 'g1', 'status' => 'open']
     * returns the documents whose `group` is "g1" AND whose `status` is "open". A
     * filter combines at most 8 fields, each compared against a top-level field of
     * the document, and every field and value in a filter of two or more must be
     * non-empty.
     *
     * Pass a limit for any collection that grows. Omitting it does not mean
     * "everything" — the platform applies its own default of 100 documents and
     * returns a short list with nothing marking it truncated. Rows come back in key
     * order rather than newest-first, so a capped read of an append-only log is
     * missing its most recent entries. The platform clamps the limit to 1000.
     *
     * $after resumes from a document's `_key`. Use list_all for a collection that
     * can outgrow one page.
     */
    public function list(?array $filter = null, ?int $limit = null, ?string $after = null): array {
        $path = 'nosql/list?collection=' . urlencode($this->name);
        if ($filter) {
            foreach ($filter as $k => $v) {
                $path .= '&field=' . urlencode($k) . '&value=' . urlencode($v);
            }
        }
        if ($limit !== null && $limit > 0) {
            $path .= '&limit=' . urlencode((string) $limit);
        }
        if ($after !== null && $after !== '') {
            $path .= '&after=' . urlencode($after);
        }
        $resp = _call('GET', $path);
        return is_array($resp) ? $resp : [];
    }

    /**
     * Return EVERY document matching the filter, paging until exhausted.
     *
     * One page is capped at 1000 and its response carries nothing marking it short,
     * so a bigger collection cannot be read correctly with list() alone — and
     * because rows arrive in key order rather than newest-first, what a capped read
     * omits is arbitrary rather than merely recent. An append-only log is the case
     * that breaks: a Merkle root over a subset of the log is not a proof of the log.
     *
     * Every matching document is held in memory at once — the point for a ledger,
     * and a cost worth knowing elsewhere, since a function runs under a limit.
     */
    public function list_all(?array $filter = null): array {
        $page = \Drift\LIST_MAX;
        $out = [];
        $after = null;
        while (true) {
            $rows = $this->list($filter, $page, $after);
            $out = array_merge($out, $rows);
            if (count($rows) < $page) return $out;
            $last = $rows[count($rows) - 1];
            $next = is_array($last) ? ($last['_key'] ?? null) : null;
            if ($next === null || $next === '') {
                throw new \RuntimeException('drift: list row carries no _key, so the collection cannot be paged');
            }
            // A full page that does not move the cursor would loop forever. Report
            // it rather than returning a short read, which is the failure this
            // method exists to prevent.
            if ($next === $after) {
                throw new \RuntimeException("drift: listing {$this->name} did not advance past _key {$after}");
            }
            $after = (string) $next;
        }
    }

    /**
     * Return ONE page of documents in the order they were WRITTEN.
     *
     * list() and list_all() return rows in storage-key order, which is not the
     * order anything was appended: the key's counter is not zero-padded, so a
     * collection written 1…12 comes back 10, 11, 12, 1, 2 … 9. That is stable and
     * complete and it is not chronological, and it LOOKS chronological for the
     * first nine documents — long enough to pass a manual test.
     *
     * This is the read for anything shaped like a LOG: an event store, a ledger,
     * an activity feed, an outbox, a chat history. The platform keeps a separate
     * order index for it, so no document key changes and a cursor you already
     * hold keeps working.
     *
     * NO FILTER. The field index carries the same unpadded key the scan does, so
     * an ordered filtered read needs a second index rather than a flag — the
     * platform refuses the combination rather than quietly ignoring it. Filter in
     * the caller, or keep the partition in its own collection.
     *
     * Same limit rules as list(): pass one for any collection that grows, and the
     * platform clamps to 1000. Use list_all_in_order for a log past a page.
     */
    public function list_in_order(?int $limit = null, ?string $after = null): array {
        $path = 'nosql/list?order=insertion&collection=' . urlencode($this->name);
        if ($limit !== null && $limit > 0) {
            $path .= '&limit=' . urlencode((string) $limit);
        }
        if ($after !== null && $after !== '') {
            $path .= '&after=' . urlencode($after);
        }
        $resp = _call('GET', $path);
        return is_array($resp) ? $resp : [];
    }

    /**
     * Return EVERY document in the order it was written, paging until the
     * collection is exhausted.
     *
     * This is what makes a hash-chained log verifiable: walking it in order is the
     * whole point, and a Merkle root over a subset is not a proof of the set.
     * Every document is held in memory at once — the point for a ledger, and a
     * cost worth knowing elsewhere, since a function runs under a limit.
     */
    public function list_all_in_order(): array {
        $page = \Drift\LIST_MAX;
        $out = [];
        $after = null;
        while (true) {
            $rows = $this->list_in_order($page, $after);
            $out = array_merge($out, $rows);
            if (count($rows) < $page) return $out;
            $last = $rows[count($rows) - 1];
            $next = is_array($last) ? ($last['_key'] ?? null) : null;
            if ($next === null || $next === '') {
                throw new \RuntimeException('drift: list row carries no _key, so the collection cannot be paged');
            }
            // A full page that does not move the cursor would loop forever. Same
            // guard, same reason, as list_all: a short read is the failure this
            // method exists to prevent.
            if ($next === $after) {
                throw new \RuntimeException("drift: listing {$this->name} did not advance past _key {$after}");
            }
            $after = (string) $next;
        }
    }

    public function drop(): void {
        _call('POST', 'nosql/drop?collection=' . urlencode($this->name));
    }
}

// ---------------------------------------------------------------------------
// Queue
// ---------------------------------------------------------------------------

function queue(string $name): QueueHandle {
    return new QueueHandle($name);
}

/**
 * A Backbone queue.
 *
 * The slice takes a push's queue name in the JSON body, and a pop's, a peek's
 * and a length's in the query string and nowhere else. A pop or a peek answers
 * with the message's envelope ({id, body, timestamp}); the caller gets the body
 * it pushed, or null when the queue is empty. A queue nothing was ever pushed to
 * does not exist, and every read of it throws.
 */
class QueueHandle {
    private string $name;

    public function __construct(string $name) { $this->name = $name; }

    /**
     * $body must encode to a JSON object; the slice refuses anything else.
     * Returns the id the slice gave the message.
     */
    public function push($body): string {
        $reply = _call('POST', 'queue/push', ['queue' => $this->name, 'body' => $body]);
        $id = is_array($reply) ? ($reply['id'] ?? null) : null;
        if (!is_string($id) || $id === '') {
            throw new \Drift\BackboneError("drift: queue {$this->name}: the push may have succeeded, but its reply carries no id: " . json_encode($reply));
        }
        return $id;
    }

    /** Remove the message at the head of the queue and return its body. */
    public function pop() {
        return $this->head('POST', 'queue/pop');
    }

    /** The body of the message at the head, left in place. */
    public function peek() {
        return $this->head('GET', 'queue/peek');
    }

    /** How many messages are waiting. */
    public function len(): int {
        $reply = _call('GET', $this->at('queue/len'));
        if (!is_array($reply) || !is_int($reply['length'] ?? null)) {
            throw new \Drift\BackboneError("drift: queue {$this->name}: the length reply is unreadable: " . json_encode($reply));
        }
        return $reply['length'];
    }

    private function at(string $path): string {
        return $path . '?queue=' . rawurlencode($this->name);
    }

    private function head(string $method, string $path) {
        $msg = _call($method, $this->at($path));
        if ($msg === null) return null;
        if (!is_array($msg) || !array_key_exists('body', $msg)) {
            throw new \Drift\BackboneError("drift: queue {$this->name}: the $path reply is not a message: " . json_encode($msg));
        }
        return $msg['body'];
    }
}

// ---------------------------------------------------------------------------
// Blob
// ---------------------------------------------------------------------------

function _split_bucket_key(string $name): array {
    $i = strpos($name, '/');
    if ($i === false) return ['default', $name];
    return [substr($name, 0, $i), substr($name, $i + 1)];
}

class Blob {
    public static function put(string $name, $data, ?string $content_type = null): void {
        [$bucket, $key] = _split_bucket_key($name);
        $path = 'blob/put?bucket=' . urlencode($bucket) . '&key=' . urlencode($key);
        $bytes = is_string($data) ? $data : json_encode($data);
        _call_raw('POST', $path, $bytes, $content_type ?? 'application/octet-stream');
    }

    public static function get(string $name) {
        [$bucket, $key] = _split_bucket_key($name);
        $path = 'blob/get?bucket=' . urlencode($bucket) . '&key=' . urlencode($key);
        // Same dispatch as the put, so the two agree on where a blob lives. This
        // used to `return null` in local dev, which made a missing blob and a
        // stored empty one the same answer.
        //
        // Fully qualified, like \Drift\LIST_MAX above: an unqualified name inside
        // Drift\Backbone resolves to THIS namespace and then the global one,
        // never to the parent, and _call_local is not among the names imported
        // here the way _call is.
        if (_get_backbone_url() === '') return \Drift\_call_local('GET', $path, null);
        [$status, $r] = _backbone_http('GET', $path, null, '');
        return ($status >= 200 && $status < 300) ? $r : null;
    }
}

// ---------------------------------------------------------------------------
// Lock
// ---------------------------------------------------------------------------

class Lock {
    public static function acquire(string $name, int $ttl): string {
        $resp = _call('POST', 'lock/acquire', ['name' => $name, 'ttl' => $ttl]);
        return ($resp ?? [])['token'] ?? '';
    }

    public static function release(string $name, string $token): void {
        _call('POST', 'lock/release', ['name' => $name, 'token' => $token]);
    }
}

// ---------------------------------------------------------------------------
// Realtime — pub/sub fan-out over the slice's Canvas WebSocket hub.
// ---------------------------------------------------------------------------
//
// Subscribers connect over WebSocket at the Canvas route /realtime/<name>;
// publish fans a message out to every connected subscriber.

class Realtime {
    public static function channel(string $name): RealtimeChannel {
        return new RealtimeChannel($name);
    }
}

class RealtimeChannel {
    private string $name;

    public function __construct(string $name) { $this->name = $name; }

    /** Publish a message to every subscriber. Returns the recipient count. */
    public function publish($message): int {
        $resp = _call('POST', 'realtime/publish', ['channel' => $this->name, 'message' => $message]);
        return is_array($resp) ? (int)($resp['recipients'] ?? 0) : 0;
    }

    /** The number of subscribers currently connected to this channel. */
    public function presence(): int {
        $resp = _call('GET', 'realtime/presence?channel=' . urlencode($this->name));
        return is_array($resp) ? (int)($resp['present'] ?? 0) : 0;
    }
}

// ─── SQL ────────────────────────────────────────────────────────────────────
//
// Per-slice SQLite databases addressed by name. Reached via
// \Drift\Backbone\sql($name). Wire shape: one JSON envelope per call.
// See docs/memos/backbone-sql.md.
//
//   $db = Drift\Backbone\sql('clinic');
//   $rows = $db->query('SELECT * FROM appointments WHERE slot >= ?', ['2026-05-01']);
//   $res = $db->execute('INSERT INTO appointments(...) VALUES(?, ?)', ['alice', '10:00']);
//   $db->transaction(function (Drift\Backbone\SqlTx $tx) {
//       $tx->execute('UPDATE appointments SET status=? WHERE id=?', ['confirmed', 7]);
//   });
//

class SqlDb {
    private string $name;

    public function __construct(string $name) {
        $this->name = $name;
    }

    public function query(string $sql, array $args = []): array {
        $resp = _call('POST', 'sql/query',
            ['db' => $this->name, 'sql' => $sql, 'args' => $args]) ?: [];
        $cols = $resp['columns'] ?? [];
        $rows = $resp['rows'] ?? [];
        $out = [];
        foreach ($rows as $r) {
            $assoc = [];
            foreach ($cols as $i => $c) {
                $assoc[$c] = $r[$i] ?? null;
            }
            $out[] = $assoc;
        }
        return $out;
    }

    public function execute(string $sql, array $args = []): array {
        return _call('POST', 'sql/execute',
            ['db' => $this->name, 'sql' => $sql, 'args' => $args]) ?: [];
    }

    public function begin(): SqlTx {
        $resp = _call('POST', 'sql/begin', ['db' => $this->name]) ?: [];
        return new SqlTx($this->name, $resp['tx'] ?? '');
    }

    public function transaction(callable $fn) {
        $tx = $this->begin();
        try {
            $out = $fn($tx);
            $tx->commit();
            return $out;
        } catch (\Throwable $e) {
            try { $tx->rollback(); } catch (\Throwable $_) { /* ignore */ }
            throw $e;
        }
    }
}

class SqlTx {
    private string $db;
    private string $token;

    public function __construct(string $db, string $token) {
        $this->db = $db;
        $this->token = $token;
    }

    public function query(string $sql, array $args = []): array {
        $resp = _call('POST', 'sql/query',
            ['db' => $this->db, 'sql' => $sql, 'args' => $args, 'tx' => $this->token]) ?: [];
        $cols = $resp['columns'] ?? [];
        $rows = $resp['rows'] ?? [];
        $out = [];
        foreach ($rows as $r) {
            $assoc = [];
            foreach ($cols as $i => $c) {
                $assoc[$c] = $r[$i] ?? null;
            }
            $out[] = $assoc;
        }
        return $out;
    }

    public function execute(string $sql, array $args = []): array {
        return _call('POST', 'sql/execute',
            ['db' => $this->db, 'sql' => $sql, 'args' => $args, 'tx' => $this->token]) ?: [];
    }

    public function commit(): void {
        _call('POST', 'sql/commit', ['tx' => $this->token]);
    }

    public function rollback(): void {
        _call('POST', 'sql/rollback', ['tx' => $this->token]);
    }
}

function sql(string $name): SqlDb {
    return new SqlDb($name);
}

} // namespace Drift\Backbone

// ===========================================================================
// Edge — calls to the slices this slice links to. A link is declared under
// edge.links in the Driftfile; reach a linked slice as
// \Drift\Edge\slice($name).
// ===========================================================================

namespace Drift\Edge {

/**
 * A client for another slice of the same owner that this slice links to under
 * edge.links in the Driftfile. The call stays inside Drift and carries this slice's identity
 * (X-Drift-Slice) as a label when the runtime supplies one.
 */
function slice(string $name): \Drift\SliceClient {
    return new \Drift\SliceClient($name);
}

} // namespace Drift\Edge

// ===========================================================================
// Deed — the 4th pillar: identity, verified. A peer of \Drift\Backbone (not
// one of its primitives), reached as \Drift\Deed\KeyAuth, \Drift\Deed\JWT,
// \Drift\Deed\Vault, \Drift\Deed\Link, \Drift\Deed\Pocket.
//
// KeyAuth: passwordless Ed25519 device-key auth. JWT: general-purpose HS256
// sign/verify (KeyAuth mints its own tokens through it). Vault: an
// account-key-wrapped keyring. Link: multi-device attestation / enrollment /
// revocation. Pocket: E2EE per-identity app data, JWT-gated.
//
// Not to be confused with cross-slice calling (\Drift\Edge\slice($name) /
// \Drift\caller_slice($req)) — that's inter-slice networking, declared under
// edge.links in the Driftfile. Deed\Link enrolls another DEVICE for the same
// identity; it has nothing to do with calling another SLICE.
// ===========================================================================

namespace Drift\Deed {

use function Drift\_backbone_http;
use function Drift\_get_deed_url;

// ---------------------------------------------------------------------------
// KeyAuth — passwordless Ed25519 device-key auth.
// ---------------------------------------------------------------------------
//
// uid = the public key. ``challenge`` mints a one-time nonce; the client signs
// the canonical {domain,nonce,pubkey,slice}; ``verify`` checks the signature and
// returns THIS slice's session JWT. ``domain`` namespaces the signature per
// app (replay-safety). Moved here verbatim from \Drift\Backbone\KeyAuth —
// routes are unchanged, only the namespace moved.

class KeyAuth {
    public static function challenge(string $pubkey): string {
        $resp = _call_deed('POST', 'keyauth/challenge', ['pubkey' => $pubkey]);
        return is_array($resp) ? (string)($resp['nonce'] ?? '') : '';
    }

    public static function verify(string $pubkey, string $sig, string $domain): string {
        $resp = _call_deed('POST', 'keyauth/verify', ['pubkey' => $pubkey, 'sig' => $sig, 'domain' => $domain]);
        return is_array($resp) ? (string)($resp['token'] ?? '') : '';
    }
}

// ---------------------------------------------------------------------------
// JWT primitive
// ---------------------------------------------------------------------------
//
// HS256 minting + verification, signed with the slice's per-slice JKey. The
// signing key never leaves the slice's backbone process; all operations flow
// through loopback HTTP to backbone /jwt/{sign,verify,slice-id}. Moved here
// verbatim from \Drift\Backbone\JWT — routes and method surface are
// unchanged, only the namespace moved.
//
// Design: internal/todo/slice-jwt-primitive.md.

class JWT {
    /**
     * Sign a JWT with the slice's HS256 JKey. ``exp`` is required;
     * ``iat``, ``iss``, and ``jti`` are auto-set when null. ``custom``
     * is an associative array of app-specific claims that the platform
     * never inspects.
     */
    public static function issue(array $claims = []): string {
        $allowed = ['sub', 'iat', 'exp', 'nbf', 'iss', 'aud', 'jti', 'custom'];
        $body = [];
        foreach ($allowed as $k) {
            if (array_key_exists($k, $claims) && $claims[$k] !== null) {
                $body[$k] = $claims[$k];
            }
        }
        $resp = _call_deed('POST', 'jwt/sign', $body);
        return is_array($resp) ? (string)($resp['token'] ?? '') : '';
    }

    /**
     * Validate a token. Returns the parsed claims array on success;
     * throws Drift\JWTError on validation failure.
     */
    public static function verify(string $token, ?string $audience = null, ?string $allowed_issuer = null): array {
        $body = ['token' => $token];
        if ($audience !== null)       $body['audience']       = $audience;
        if ($allowed_issuer !== null) $body['allowed_issuer'] = $allowed_issuer;
        $resp = _call_deed('POST', 'jwt/verify', $body);
        if (!is_array($resp)) {
            throw new \Drift\JWTError('internal_error');
        }
        if (empty($resp['valid'])) {
            throw new \Drift\JWTError($resp['reason'] ?? 'internal_error');
        }
        return $resp['claims'] ?? [];
    }

    /** The slice's auto-set issuer string ("drift-slice-<user>-<slice>"). */
    public static function slice_id(): string {
        $resp = _call_deed('GET', 'jwt/slice-id');
        return is_array($resp) ? (string)($resp['slice_id'] ?? '') : '';
    }
}

// ---------------------------------------------------------------------------
// Vault — zero-knowledge recovery store.
// ---------------------------------------------------------------------------
//
// Opaque, user-scoped, append-only. The client encrypts the blob under a key
// derived from its recovery phrase (which the slice NEVER sees), so Drift
// stores the backup but cannot read it. Backed by Deed's own dedicated
// routes (deed/vault/put, deed/vault/get): AES-256-GCM at rest is defense
// in depth only — the blob must already be ciphertext before it arrives,
// since that's the actual source of Vault's confidentiality guarantee. No
// Driftfile declaration needed — this REWRITES and replaces the old
// generic-NoSQL-collection (`keyvault`) implementation entirely.

class Vault {
    /**
     * Append an opaque encrypted backup blob for uid. Append-only (a new
     * version each call); get() returns the newest.
     */
    public static function put(string $uid, $blob): void {
        _call_deed('POST', 'deed/vault/put', ['uid' => $uid, 'blob' => $blob]);
    }

    /**
     * Return the most recent backup blob for uid. Throws \RuntimeException
     * if uid has never written one (same "not found is an error"
     * convention as Deed\Pocket::get() below).
     */
    public static function get(string $uid) {
        $resp = _call_deed('GET', 'deed/vault/get?uid=' . urlencode($uid));
        return is_array($resp) ? ($resp['blob'] ?? null) : null;
    }
}

// ---------------------------------------------------------------------------
// Link — multi-device attestation / enrollment / revocation.
// ---------------------------------------------------------------------------
//
// Generalizes the enroll/attest/revoke pattern so an identity's KeyAuth
// session can move to a second, third, ... device. The signature
// parameters below ($sig, $attesting_pubkey, etc.) are produced entirely
// client-side — this SDK only forwards them, the same way KeyAuth::verify()
// forwards a signature it never computes itself. The one rule the whole
// design rests on: Deed verifies, it never decides — a device is only ever
// added on the strength of a signature from a device already active in the
// identity's registry.
//
// Not to be confused with cross-slice calling (\Drift\Edge\slice($name) /
// \Drift\caller_slice($req)) — this Link enrolls a DEVICE for one identity,
// it does not call another slice.

class Link {
    /**
     * Start a device-linking session for a not-yet-enrolled device's
     * pubkey (usually carried in a QR code alongside the pubkey). Returns
     * a session ID for an already-active device to present to attest().
     *
     * $metadata is an optional opaque string an attesting device can read
     * back via session_info() — e.g. an ephemeral key it should seal a
     * payload for. Deed never interprets it.
     */
    public static function begin(string $pubkey, ?string $metadata = null): string {
        $body = ['pubkey' => $pubkey];
        if ($metadata !== null) $body['metadata'] = $metadata;
        $resp = _call_deed('POST', 'deed/link/begin', $body);
        return is_array($resp) ? (string)($resp['session_id'] ?? '') : '';
    }

    /**
     * A read-only, repeatable peek at a pending session — what an
     * attesting device (which only ever learns $session_id, from a
     * scanned/typed code) uses to learn new_pubkey (attest()'s message is
     * verified server-side against the session's own stored value, never
     * the request body, so the attester has to reconstruct it exactly)
     * and whatever opaque metadata the joining device passed to begin().
     * Result: ['new_pubkey' => ..., 'metadata' => ...].
     */
    public static function session_info(string $session_id): array {
        $resp = _call_deed('POST', 'deed/link/session', ['session_id' => $session_id]);
        return is_array($resp) ? $resp : ['new_pubkey' => '', 'metadata' => ''];
    }

    /**
     * Render $text (in practice, a Link session ID) as a scannable QR
     * code, returning inline SVG markup. Pure rendering — no session or
     * identity involvement, so it works for any short string.
     */
    public static function qr(string $text): string {
        $resp = _call_deed('POST', 'deed/link/qr', ['text' => $text]);
        return is_array($resp) ? (string)($resp['svg'] ?? '') : '';
    }

    /**
     * Have an already-active device vouch for the session's pending
     * device. $sig is the client's signature over the canonical
     * {domain,identity,new_pubkey,slice} message — computed client-side, never
     * by this SDK.
     *
     * $sealed is an optional opaque string relayed back once complete()
     * reports 'attested' — e.g. a payload end-to-end-encrypted for
     * whatever key the joiner published as begin()'s metadata. Deed only
     * relays it, never opens it.
     */
    public static function attest(string $identity, string $session_id, string $attesting_pubkey, string $sig, ?string $sealed = null): void {
        $body = [
            'identity'         => $identity,
            'session_id'       => $session_id,
            'attesting_pubkey' => $attesting_pubkey,
            'sig'              => $sig,
        ];
        if ($sealed !== null) $body['sealed'] = $sealed;
        _call_deed('POST', 'deed/link/attest', $body);
    }

    /**
     * Poll a session the new device started with begin(), returning
     * whether an active device has attested it yet. Result:
     * ['status' => ..., 'identity' => ..., 'sealed' => ...] — identity/
     * sealed are set only once status === 'attested' (sealed only if
     * attest() supplied one).
     */
    public static function complete(string $session_id): array {
        $resp = _call_deed('POST', 'deed/link/complete', ['session_id' => $session_id]);
        return is_array($resp) ? $resp : ['status' => '', 'identity' => ''];
    }

    /**
     * Deactivate target_pubkey in identity's device registry. Any
     * currently-active device may revoke another (or itself);
     * $revoking_pubkey is the device doing the revoking, $sig its
     * signature over the canonical {domain,identity,slice,target_pubkey}
     * message.
     */
    public static function revoke(string $identity, string $target_pubkey, string $revoking_pubkey, string $sig): void {
        _call_deed('POST', 'deed/link/revoke', [
            'identity'        => $identity,
            'target_pubkey'   => $target_pubkey,
            'revoking_pubkey' => $revoking_pubkey,
            'sig'             => $sig,
        ]);
    }
}

// ---------------------------------------------------------------------------
// Pocket — E2EE per-identity app data, JWT-gated.
// ---------------------------------------------------------------------------
//
// An app's actual data — E2EE, content-keyed, following an identity across
// every device Link has enrolled. The crypto work happens entirely
// client-side before anything reaches this primitive; Pocket never
// encrypts or decrypts the payload itself. Every call takes $token
// explicitly (the JWT KeyAuth::verify() returned) rather than holding
// hidden session state — matching the rest of this SDK's stateless posture
// inside an Atomic function invocation. The token's sub is the only
// identity a call can read or write under; there is no way to name a
// different one. Every call sends "Authorization: Bearer <token>".

class Pocket {
    /** Store $blob under $key for whichever identity $token resolves to. */
    public static function set(string $token, string $key, $blob): void {
        _call_deed('POST', 'deed/pocket/set', ['key' => $key, 'blob' => $blob], $token);
    }

    /**
     * Return the blob stored under $key for $token's identity. Throws
     * \RuntimeException if no such key exists.
     */
    public static function get(string $token, string $key) {
        $resp = _call_deed('GET', 'deed/pocket/get?key=' . urlencode($key), null, $token);
        return is_array($resp) ? ($resp['blob'] ?? null) : null;
    }

    /**
     * Remove $key for $token's identity. Throws \RuntimeException if no
     * such key exists.
     */
    public static function delete(string $token, string $key): void {
        _call_deed('POST', 'deed/pocket/delete', ['key' => $key], $token);
    }

    /**
     * Every key stored under $token's identity — never another identity's,
     * even by guessing.
     *
     * Named list_keys(), not list(): PHP 7+ technically permits `list` as
     * a method name (verified with `php -l`/`php` directly), but this file
     * avoids it anyway for clarity at the call site, following the same
     * snake_case naming already used elsewhere here (slice_id(),
     * caller_slice()).
     */
    public static function list_keys(string $token): array {
        $resp = _call_deed('GET', 'deed/pocket/list', null, $token);
        return is_array($resp) ? $resp : [];
    }
}

// _call_deed is \Drift\_call with a status check and, optionally, a bearer
// token attached — used by Deed's own dedicated routes (Vault, Link,
// Pocket), which need a hard "not found is an error" convention (unlike the
// older generic Backbone primitives such as Secret::get()/Blob::get(),
// which return an empty/null value for a missing item) and, for Pocket, an
// Authorization header (unlike every other loopback-open Backbone/Deed
// primitive). Requires a running slice (DEED_URL) — same as KeyAuth/JWT
// above, there is no local-dev in-memory fallback for Deed's own dedicated
// routes.
function _call_deed(string $method, string $path, $body = null, ?string $token = null) {
    $base = _get_deed_url();
    if ($base === '') {
        throw new \RuntimeException(
            'drift: deed requires a running slice (DEED_URL) — not available in local dev'
        );
    }
    $headers = $token !== null ? ['Authorization' => "Bearer $token"] : [];
    [$status, $result] = _backbone_http(
        $method, $path, $body !== null ? json_encode($body) : null, 'application/json', $headers, $base
    );
    if ($status >= 400) {
        $msg = trim((string)$result);
        if ($msg === '') $msg = "HTTP $status";
        throw new \RuntimeException("drift: backbone $path: HTTP $status: $msg");
    }
    if ($status === 204 || $result === null || $result === '') return null;
    $decoded = json_decode($result, true);
    return ($decoded !== null) ? $decoded : $result;
}

} // namespace Drift\Deed
