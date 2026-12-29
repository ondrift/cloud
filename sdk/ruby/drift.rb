# Drift SDK for Ruby Atomic functions.
#
# == HOW A DEPLOYED FUNCTION IS CALLED
#
# `drift atomic deploy` generates a wrapper that requires your file and calls
# your method BY NAME. So a deployed function must:
#
#   1. be a top-level `def`, so the wrapper can call it by the name the
#      Driftfile's `handler:` gives.
#   2. return the 3-element array `[status, message, payload]`.
#
# The signature differs by method, because the wrapper unwraps the body for
# you on writes:
#
#   GET                      def my_handler(req)
#   POST/PUT/DELETE/PATCH    def my_handler(body, req)
#
#   require 'drift'
#
#   # Driftfile: name get:expenses, handler get_expenses
#   def get_expenses(req)
#     rows = Drift::Backbone.sql('ledger').query('SELECT * FROM expenses')
#     [200, 'OK', { 'count' => rows.length, 'expenses' => rows }]
#   end
#
# You do NOT call Drift.run yourself — the generated wrapper does.
# `drift atomic new` scaffolds exactly this shape.
#
# This single-file SDK provides:
#   - Drift.run(handler): the entry point the generated wrapper calls.
#   - A start check: a process the slice starts only to learn that it starts
#     (DRIFT_INVOKE=probe1, stdin closed) gets one hello line and exit status 0
#     from Drift.run, Drift.run_sse and Drift.run_ws, before a request is read and
#     without calling the handler, as the platform defines it
#     (src/slice/src/atomic/protocol.rs in cloud/platform, which owns the
#     contract); Drift::PROBE_PROTOCOL is the version this SDK answers.
#   - Drift::Backbone — the B of the sacred A·B·C triad; the SOLE entrypoint for
#     every STATE primitive: Secret, Cache, Nosql, queue, Blob, Lock, sql,
#     Realtime. (There is no top-level Drift::Secret etc. — go through
#     Drift::Backbone.)
#   - Drift::Deed — identity, verified. The fourth pillar alongside Atomic /
#     Backbone / Canvas: KeyAuth, JWT, Vault, Link, Pocket. Not to be confused
#     with Drift::Edge.slice(name) below (inter-slice networking) -- Deed::Link
#     enrolls another DEVICE for one identity; it has nothing to do with
#     calling another SLICE.
#   - Drift.log(msg): Writes to stderr (captured by the runner as function logs).
#   - Drift.http_request(): Outbound HTTP from within a function.
#   - Drift::Edge.slice(name) / Drift.caller_slice(req): slice-to-slice links,
#     declared under edge.links in the Driftfile. Drift.slice(name) is the
#     deprecated spelling of Drift::Edge.slice(name).
#
# All backbone/deed helpers use only stdlib (net/http) -- zero external
# dependencies.

require 'json'
require 'net/http'
require 'socket'
require 'uri'

# `webrick` and `socket` are required lazily inside the local-dev paths
# (_run_local / _run_local_sse). Ruby 3.0+ removed webrick from stdlib;
# requiring it at file scope unconditionally crashes the deployed
# runtime, which doesn't ship webrick and doesn't need it (deployed
# mode is stdin → handler → stdout, no HTTP server).

module Drift

  # ---------------------------------------------------------------------------
  # Entry point
  # ---------------------------------------------------------------------------

  # The loop Drift.run serves under DRIFT_RUNTIME, by number: newline-delimited
  # envelopes in, one reply line per envelope out, until stdin closes. The CLI
  # looks for this constant in the SDK a function resolves to, and declares the
  # loop for the function only when it finds it.
  LOOP_PROTOCOL = 1

  # The version of the start check this SDK answers, by number. Before a deploy
  # replaces the function that serves, the slice starts the new version once with
  # DRIFT_INVOKE=probe<PROBE_PROTOCOL> and stdin closed, and wants one hello line
  # on stdout and exit status 0, with the handler never called. A deploy declares
  # the check by this number, and the slice runs it only for a function that did.
  # The platform owns the contract (src/slice/src/atomic/protocol.rs in
  # cloud/platform, "The start check").
  PROBE_PROTOCOL = 1

  # Answer the slice's start check when this process was started as one.
  #
  # Started to learn only that it starts, the process says hello on stdout and
  # leaves with status 0, before a request is read and before the handler is
  # touched. It leaves through exit!, so nothing the function registered to run
  # at exit, and no thread of its own, runs or holds the check.
  def self._answer_start_check
    return unless ENV['DRIFT_INVOKE'] == "probe#{PROBE_PROTOCOL}"

    $stdout.write(%({"hello":{"proto":"drift-probe","v":#{PROBE_PROTOCOL}}}\n))
    $stdout.flush
    exit!(0)
  end

  # Serve the handler.
  #
  # Under DRIFT_RUNTIME (a deployed function, or a trigger's spawn) this is the
  # loop LOOP_PROTOCOL names: one process reads envelopes until stdin closes and
  # answers each with one line, with TMPDIR, HOME and the DRIFT_SECRET_
  # variables set from the envelope for that call, +puts+ going to stderr, and
  # rss_bytes in every reply. Without it, a local development server.
  def self.run(handler)
    _answer_start_check
    if ENV['DRIFT_RUNTIME']
      _run_deployed(handler)
    else
      _run_local(handler)
    end
  end

  # The deployed loop: the slice (or a trigger's spawn) writes newline-delimited
  # envelopes to stdin and reads one reply line per envelope from stdout, and
  # stdin closing ends the process with status 0. A trigger's spawn is the same
  # loop with one envelope, no trailing newline, and stdin closed at once.
  #
  # A handler that raises ends the process (the exception is not rescued), and
  # the slice reports how from the exit status and stderr.
  def self._run_deployed(handler)
    out = _separate_protocol_stream
    # The secret names (as an envelope spells them) whose current value, and
    # whose previous value, this process has set in ENV.
    set = { '' => [], '_PREVIOUS' => [] }
    # ENV is read by the SDK's accessors and by the handler on this thread. A
    # handler must not leave a thread running that reads ENV after it returns:
    # the next envelope's values replace these under it.
    add_rss = lambda do |resp|
      # Nothing exits for the slice to weigh with wait4, so the process reports
      # its own high-water mark.
      rss = _peak_rss_bytes
      rss.positive? && resp.is_a?(Hash) ? resp.merge('rss_bytes' => rss) : resp
    end
    while (line = $stdin.gets)
      raw = line.strip
      next if raw.empty?

      reply = _answer(handler, raw, before: ->(req) { _apply_call(req, set) }, after: add_rss)
      out.write("#{reply}\n")
      out.flush
    end
  end

  # What an envelope sets in the process environment for the call it carries.
  #
  # A one-shot child gets its scratch directory and its secrets at spawn; a
  # process that serves many calls was spawned once, so each envelope's values
  # are applied before its handler runs: TMPDIR and HOME become the envelope's
  # +tmpdir+ (when it is an absolute path, which Dir.tmpdir and Dir.home read at
  # call time), every +secrets+ entry becomes DRIFT_SECRET_<NAME> and every
  # +secrets_previous+ entry DRIFT_SECRET_<NAME>_PREVIOUS, and a variable an
  # earlier envelope set is removed when this one no longer carries it. +set+ is
  # the names this process has set, per suffix.
  def self._apply_call(req, set)
    return unless req.is_a?(Hash)

    dir = req['tmpdir']
    if dir.is_a?(String) && dir.start_with?('/')
      ENV['TMPDIR'] = dir
      ENV['HOME'] = dir
    end
    { '' => 'secrets', '_PREVIOUS' => 'secrets_previous' }.each do |suffix, member|
      carried = req[member].is_a?(Hash) ? req[member].select { |_, v| v.is_a?(String) } : {}
      set[suffix].reject! do |name|
        gone = !carried.key?(name)
        ENV.delete("DRIFT_SECRET_#{name.upcase}#{suffix}") if gone
        gone
      end
      carried.each do |name, value|
        ENV["DRIFT_SECRET_#{name.upcase}#{suffix}"] = value
        set[suffix] << name unless set[suffix].include?(name)
      end
    end
  end

  # This process's peak resident size in bytes: VmHWM in /proc/self/status.
  # Zero where there is no such file, and the reply then carries no rss_bytes.
  def self._peak_rss_bytes
    File.foreach('/proc/self/status') do |l|
      return Regexp.last_match(1).to_i * 1024 if l =~ /\AVmHWM:\s*(\d+)\s*kB/
    end
    0
  rescue SystemCallError
    0
  end

  # The stream replies are written to: a duplicate of the original stdout made
  # before the first handler runs, with fd 1 (and so $stdout, +puts+, +print+
  # and a native extension's own writes) pointed at stderr. A function's output
  # is its log, never a stray line on the response stream. The duplicate is
  # close-on-exec, so a process a handler starts cannot hold the slice's pipe
  # open. Where the descriptors cannot be rearranged the replies stay on stdout
  # and the reason is written to stderr.
  def self._separate_protocol_stream
    protocol = $stdout.dup
    protocol.sync = true
    $stdout.reopen($stderr)
    $stdout.sync = true
    protocol
  rescue SystemCallError, IOError => e
    $stderr.puts("drift-sdk: replies stay on stdout, the response stream could not be moved off it: #{e.message}")
    $stdout
  end

  # What is done to one envelope, however many a process serves: the text is
  # parsed, the query string is decoded into a hash, +before+ sees the request
  # and runs ahead of the handler (a caller's per-call setup), the handler runs,
  # +after+ may return a changed reply, and the reply is serialised.
  def self._answer(handler, raw, before: nil, after: nil)
    req = JSON.parse(raw)
    raw_query = req['query']
    if raw_query.is_a?(String)
      parsed = {}
      raw_query.split('&').each do |pair|
        next if pair.empty?
        k, v = pair.split('=', 2)
        parsed[URI.decode_www_form_component(k)] = URI.decode_www_form_component(v || '')
      end
      req['query'] = parsed
    end
    before&.call(req)
    resp = handler.call(req)
    resp = after.call(resp) if after
    JSON.generate(resp)
  end

  # Turn a wrapper's response hash into the body and headers to write, using the
  # same rule the slice applies to a deployed function
  # (+Atomic::build_func_response+): a Content-Type that is not JSON means
  # +payload+ is a base64 string to be written raw, and anything else gets the
  # {status, message, payload} envelope.
  #
  # It exists so `drift atomic run` and a deployed function disagree about
  # nothing. A local server that always enveloped would let someone build a
  # webhook or an OAuth endpoint locally, watch it work, and find the envelope
  # back the first time it ran on a slice.
  def self._render_response(resp)
    headers = (resp['headers'] || {}).dup
    status = resp['status'] || 200
    mode = ENV['DRIFT_RESPONSE'].to_s

    if mode == 'json'
      headers['Content-Type'] = 'application/json' unless headers.keys.any? { |k| k.to_s.casecmp?('content-type') }
      return [status, JSON.generate(resp['payload']), headers]
    end
    if mode == 'raw'
      text = resp['payload'].is_a?(String) ? resp['payload'].delete("\r\n").split('=').first.to_s : nil
      if text && text.match?(%r{\A[A-Za-z0-9+/]*\z})
        return [status, text.unpack1('m'), headers]
      end
      error = { 'error' => 'this function answers raw, so its payload must be a base64 string' }
      return [500, JSON.generate(error), { 'Content-Type' => 'application/json' }]
    end

    ct = headers['Content-Type'] || headers['content-type'] || ''
    is_json = ct.empty? || ct == 'application/json' || ct.start_with?('application/json;')

    unless is_json
      # The payload travels as base64 for the same reason it does on the wire:
      # it may be bytes that are not text at all.
      require 'base64'
      return [status, Base64.decode64(resp['payload'].to_s), headers]
    end

    headers['Content-Type'] = 'application/json'
    body = {
      'status' => resp['status'],
      'message' => resp['message'],
      'payload' => resp['payload'],
    }
    [status, JSON.generate(body), headers]
  end

  def self._run_local(handler)
    require 'webrick'
    port = (ENV['PORT'] || '8080').to_i

    server = WEBrick::HTTPServer.new(Port: port, Logger: WEBrick::Log.new($stderr, WEBrick::Log::WARN), AccessLog: [])
    $stderr.puts "drift-sdk: local server starting on :#{port}"

    server.mount_proc '/' do |http_req, http_resp|
      headers = {}
      http_req.header.each { |k, v| headers[k.downcase] = v.is_a?(Array) ? v.first : v }

      body = nil
      if http_req.body && !http_req.body.empty?
        begin
          body = JSON.parse(http_req.body)
        rescue JSON::ParserError
          body = http_req.body
        end
      end

      req = {
        'path' => http_req.path,
        'headers' => headers,
        'query' => http_req.query_string || '',
        'body' => body,
      }

      resp = handler.call(req)
      status, out, out_headers = _render_response(resp)

      http_resp.status = status
      out_headers.each { |k, v| http_resp[k] = v }
      http_resp.body = out
    end

    trap('INT') { server.shutdown }
    server.start
  end

  # ---------------------------------------------------------------------------
  # Backbone transport
  # ---------------------------------------------------------------------------

  @backbone_url = nil

  def self._get_backbone_url
    @backbone_url ||= ENV['BACKBONE_URL'] || ''
  end

  @deed_url = nil

  # Deed has its own listener/port now (DEED_URL), separate from
  # Backbone's -- see _call_deed/_call_deed_auth below.
  def self._get_deed_url
    @deed_url ||= ENV['DEED_URL'] || ''
  end

  # _backbone_http issues a request over TCP (Net::HTTP opens a fresh
  # connection per call, so no persistent-connection thrashing concern
  # between different hosts/ports). Returns [status_code, body]. Stdlib
  # only — Net::HTTP. `base:` defaults to Backbone's URL; _call_deed/
  # _call_deed_auth pass Deed's own URL instead, since Deed lives on a
  # separate port. `token:`, when given, sets an Authorization: Bearer
  # header -- the one call shape that needs it (Drift::Deed::Pocket, whose
  # routes are JWT-gated; see _call_deed_auth below). Every other caller
  # omits it.
  def self._backbone_http(method, path, body, content_type, token: nil, base: nil)
    base ||= _get_backbone_url
    uri = URI("#{base}/#{path}")
    http = Net::HTTP.new(uri.host, uri.port)
    http.use_ssl = uri.scheme == 'https'
    req = Net::HTTP.const_get(method.capitalize).new(uri)
    if body
      req['Content-Type'] = content_type
      req.body = body
    end
    req['Authorization'] = "Bearer #{token}" if token
    resp = http.request(req)
    [resp.code.to_i, resp.body]
  end

  # Raises Drift::BackboneError on any non-2xx response -- shared by _call
  # and _call_raw (see BackboneError's doc comment above for why).
  # The message names the status AND carries the slice's own words, as every
  # SDK's does: a caller can tell a missing queue from any other failure.
  def self._check_backbone_status!(code, resp_body, path)
    return unless code && code >= 400
    msg = resp_body.to_s.strip
    raise BackboneError, "drift: backbone #{path}: HTTP #{code}" if msg.empty?
    raise BackboneError, "drift: backbone #{path}: HTTP #{code}: #{msg}"
  end

  def self._call(method, path, body = nil)
    # `drift atomic run --sql` sets DRIFT_SQL_URL: a local database that takes
    # the SQL calls.
    base = path.start_with?('sql/') ? ENV['DRIFT_SQL_URL'].to_s : ''
    base = _get_backbone_url if base.empty?
    return _call_local(method, path, body) if base.empty?
    code, resp_body = _backbone_http(method, path, body ? JSON.generate(body) : nil, 'application/json', base: base)
    _check_backbone_status!(code, resp_body, path)
    return nil if code == 204 || resp_body.nil? || resp_body.empty?
    begin
      JSON.parse(resp_body)
    rescue JSON::ParserError
      resp_body
    end
  end

  def self._call_raw(method, path, data_bytes, content_type = 'application/octet-stream')
    # Local dev goes through the SAME dispatch every other primitive uses. This
    # used to `return nil` here, before building a query string or touching the
    # store at all — so a local Blob.put reported success, wrote nothing, and the
    # matching get came back nil. That reads as "blobs are broken" rather than
    # "blobs are not implemented", which is the worse of the two.
    return _call_local(method, path, data_bytes) if _get_backbone_url.empty?
    code, resp_body = _backbone_http(method, path, data_bytes, content_type)
    _check_backbone_status!(code, resp_body, path)
    resp_body
  end

  # _call_deed / _call_deed_auth back Drift::Deed's Vault/Link/Pocket calls.
  # Unlike the general _call above (which never inspects the HTTP status
  # code at all -- see its comment), these raise Drift::DeedError on any
  # non-2xx response, mirroring the Go SDK's callBackboneHTTP: a 404 body
  # is an ERROR, not data, so e.g. Vault.get on an unwritten uid fails
  # loudly instead of silently returning nil. There's no in-memory
  # local-dev backing store for deed/* routes (none of the local-only
  # stubs in _call_local below handle them), so in local dev
  # fire-and-forget writes (Vault.put, Link.begin/attest/revoke) are
  # harmless no-ops, while accessor calls (Vault.get, Link.complete) fall
  # back to whatever their own not-a-Hash guard returns.
  def self._deed_response(code, resp_body, path)
    if code && code >= 400
      msg = resp_body.to_s.strip
      msg = "HTTP #{code}" if msg.empty?
      raise DeedError, "drift: deed #{path}: #{msg}"
    end
    return nil if code == 204 || resp_body.nil? || resp_body.empty?
    begin
      JSON.parse(resp_body)
    rescue JSON::ParserError
      resp_body
    end
  end

  def self._call_deed(method, path, body = nil)
    return nil if _get_deed_url.empty?
    code, resp_body = _backbone_http(method, path, body ? JSON.generate(body) : nil, 'application/json', base: _get_deed_url)
    _deed_response(code, resp_body, path)
  end

  # _call_deed_auth is _call_deed with a bearer token attached -- used only
  # by Deed::Pocket, whose routes are JWT-gated (unlike every other
  # loopback-open Backbone/Deed primitive). Local dev has no JWT
  # verification to check a token against, so -- same as KeyAuth/JWT
  # already -- Pocket simply isn't available without a running slice.
  def self._call_deed_auth(method, path, token, body = nil)
    if _get_deed_url.empty?
      raise DeedError, 'drift: deed pocket requires a running slice (DEED_URL) -- not available in local dev'
    end
    code, resp_body = _backbone_http(method, path, body ? JSON.generate(body) : nil, 'application/json', token: token, base: _get_deed_url)
    _deed_response(code, resp_body, path)
  end

  # The page sizes the platform applies to a list read. Mirrored by the local
  # store so a local run truncates where a slice would, and used as the page size
  # list_all walks with.
  LIST_DEFAULT = 100
  LIST_MAX = 1000

  # In-memory backbone for local dev.
  @local_store = {
    'nosql' => {}, 'cache' => {}, 'queues' => {},
    'blobs' => {}, 'locks' => {}, 'next_id' => 0,
  }

  # The position a local document key encodes. The local store mints keys from
  # its own counter, so ordering by that value IS insertion order. A key that is
  # not a number sorts as 0 and falls back to the string compare beside it.
  def self._local_key_index(key)
    Integer(key, 10)
  rescue ArgumentError, TypeError
    0
  end

  # The ONE address a blob has in the local store. put and get must derive it the
  # same way or they address different things while both reporting success.
  def self._blob_address(bucket, key)
    "#{bucket}/#{key}"
  end

  # The most `field=…&value=…` pairs one filtered read may combine on a slice.
  MAX_FILTER_PAIRS = 8

  # Every field and value a list query carries, in order, refused where the
  # slice refuses them: unequal numbers of each, more than MAX_FILTER_PAIRS
  # pairs, or an empty field or value among several. One pair or none is not
  # checked, and reads as it always has.
  def self._local_filter_pairs(qs)
    fields = []
    values = []
    (qs || '').split('&').each do |pair|
      next if pair.empty?
      k, v = pair.split('=', 2)
      k = URI.decode_www_form_component(k)
      v = URI.decode_www_form_component(v || '')
      fields << v if k == 'field'
      values << v if k == 'value'
    end
    return [fields, values] if fields.length <= 1 && values.length <= 1
    if fields.length != values.length
      raise BackboneError, "drift: backbone nosql/list: HTTP 400: a filter pairs each field with a value by position: got #{fields.length} field(s) and #{values.length} value(s)"
    end
    if fields.length > MAX_FILTER_PAIRS
      raise BackboneError, "drift: backbone nosql/list: HTTP 400: a filter combines at most #{MAX_FILTER_PAIRS} fields, got #{fields.length}"
    end
    if (fields + values).any?(&:empty?)
      raise BackboneError, 'drift: backbone nosql/list: HTTP 400: every field and value in a filter must be non-empty'
    end
    [fields, values]
  end

  # Whether doc's top-level fields equal EVERY pair. No pair, or a single pair
  # with an empty field, filters nothing.
  def self._local_matches_every(doc, fields, values)
    return true if fields.empty? || (fields.length == 1 && fields.first.empty?)
    fields.each_with_index.all? { |f, i| doc[f].to_s == (values[i] || '') }
  end

  # The slice's rule for a single-segment resource name such as a queue: an
  # alphanumeric first byte, then alphanumerics and `. _ -`, at most 255 bytes.
  def self._local_valid_name?(s)
    s.bytesize.between?(1, 255) && s.match?(/\A[A-Za-z0-9][A-Za-z0-9._-]*\z/)
  end

  # Create, empty, every queue DRIFT_DECLARED_QUEUES names that the local store
  # does not hold yet. The CLI sets it for a local run from the Driftfile's
  # declared queues, as `drift file apply` creates them on a slice before
  # anything runs. A queue it does not name still has to be pushed to first.
  def self._ensure_declared_queues
    ENV.fetch('DRIFT_DECLARED_QUEUES', '').split(',').map(&:strip).each do |name|
      next unless _local_valid_name?(name)
      @local_store['queues'][name] ||= { 'msgs' => [], 'next_id' => 0 }
    end
  end

  # The slice's message timestamp: RFC 3339 in UTC with nine fractional digits.
  def self._queue_timestamp
    Time.now.utc.strftime('%Y-%m-%dT%H:%M:%S.%9NZ')
  end

  def self._call_local(method, path, body = nil)
    s = @local_store
    base_path, qs = path.split('?', 2)
    query = {}
    if qs
      qs.split('&').each do |pair|
        k, v = pair.split('=', 2)
        query[URI.decode_www_form_component(k)] = URI.decode_www_form_component(v || '')
      end
    end

    # NoSQL
    if base_path == 'write' && method == 'POST'
      col = (body || {})['collection'] || 'default'
      s['nosql'][col] ||= {}
      s['next_id'] += 1
      key = s['next_id'].to_s
      # The platform injects the storage key into the stored document, and paging
      # reads it back off the last row. A local document without one reads as
      # un-pageable.
      s['nosql'][col][key] = (body || {}).merge('_key' => key)
      return { 'key' => key }
    end
    if base_path == 'read' && method == 'GET'
      col = query['collection'] || 'default'
      return (s['nosql'][col] || {})[query['key'] || '']
    end
    if base_path == 'nosql/list' && method == 'GET'
      col = query['collection'] || 'default'
      # Every `field=…&value=…` pair, paired by position. Several are ANDed, and
      # refused on the same grounds the slice refuses them.
      fields, values = _local_filter_pairs(qs)
      field = fields.first
      order = query['order'].to_s

      # The slice refuses an order it does not recognise rather than serving an
      # unordered read under the caller's name for one, and refuses the
      # combination with a filter because the field index carries no order.
      # Accepting either here would hide the failure until deployment.
      unless order.empty? || order == 'insertion'
        raise BackboneError, "drift: backbone nosql/list: HTTP 400: unknown order #{order.inspect}"
      end
      if order == 'insertion' && field
        raise BackboneError, 'drift: backbone nosql/list: HTTP 400: order=insertion cannot be combined with a field filter'
      end

      docs = s['nosql'][col] || {}
      # Walk in a DEFINED order, like the platform's ordered walk, and apply the
      # same page cap — a local store answering every read in full would hide the
      # truncation a paged read exists to avoid. The sort key is also what the
      # cursor compares against, so paging resumes in whichever order was asked
      # for.
      #
      # For order=insertion the key's NUMBER is the sequence: the local store
      # mints keys from its own counter, so ordering by that value IS insertion
      # order — the same guarantee a slice gets from its order index, reached
      # differently because the two mint keys differently.
      sort_key = order == 'insertion' ? ->(k) { [_local_key_index(k), k] } : ->(k) { [k] }
      after = query['after'].to_s
      limit = query['limit'].to_i
      limit = LIST_DEFAULT if limit <= 0
      limit = LIST_MAX if limit > LIST_MAX
      results = []
      docs.keys.sort_by(&sort_key).each do |k|
        next if !after.empty? && (sort_key.call(k) <=> sort_key.call(after)) <= 0
        doc = docs[k]
        next unless _local_matches_every(doc, fields, values)
        results << doc
        break if results.length >= limit
      end
      return results
    end
    if base_path == 'nosql/drop' && method == 'POST'
      s['nosql'].delete(query['collection'] || 'default')
      return nil
    end

    # Cache
    if base_path == 'cache/set' && method == 'POST'
      s['cache'][(body || {})['key'] || ''] = (body || {})['value']
      return nil
    end
    if base_path == 'cache/get' && method == 'GET'
      return s['cache'][query['key'] || '']
    end
    if base_path == 'cache/del'
      s['cache'].delete(query['key'] || '')
      return nil
    end

    # Queue
    #
    # Answered as a slice answers, refusals included: a push names its queue in
    # the body and must carry an object; a pop, a peek and a length name it in
    # the query string and nowhere else; a queue nothing was ever pushed to is a
    # 404. The message goes through JSON on the way in, as it does on the wire,
    # so a symbol key comes back a string here as it does from a slice.
    _ensure_declared_queues if base_path.start_with?('queue/')
    if base_path == 'queue/push' && method == 'POST'
      name = (body || {})['queue'] || ''
      raise BackboneError, 'drift: backbone queue/push: HTTP 400: invalid JSON' unless name.is_a?(String)
      msg = JSON.parse(JSON.generate([(body || {})['body']])).first
      if name.empty? || !msg.is_a?(Hash)
        raise BackboneError, 'drift: backbone queue/push: HTTP 400: queue and body required'
      end
      raise BackboneError, 'drift: backbone queue/push: HTTP 400: invalid queue name' unless _local_valid_name?(name)
      q = (s['queues'][name] ||= { 'msgs' => [], 'next_id' => 0 })
      id = q['next_id'].to_s
      q['next_id'] += 1
      q['msgs'] << { 'id' => id, 'body' => msg, 'timestamp' => _queue_timestamp }
      return { 'id' => id }
    end
    if [%w[POST queue/pop], %w[GET queue/peek], %w[GET queue/len]].include?([method, base_path])
      name = query['queue'] || ''
      raise BackboneError, "drift: backbone #{base_path}: HTTP 400: queue query param required" if name.empty?
      raise BackboneError, "drift: backbone #{base_path}: HTTP 400: invalid queue name" unless _local_valid_name?(name)
      q = s['queues'][name]
      raise BackboneError, "drift: backbone #{base_path}: HTTP 404: queue #{name} not found" if q.nil?
      return { 'length' => q['msgs'].length } if base_path == 'queue/len'
      return nil if q['msgs'].empty?
      return base_path == 'queue/pop' ? q['msgs'].shift : q['msgs'].first
    end

    # Blob
    #
    # Addressed by BUCKET AND KEY, which is what the wire format sends. These arms
    # used to read a `name` — the shape from before the bucket/key split — and
    # nothing ever reached them anyway, because _call_raw returned before the
    # dispatch. Both halves are fixed together: one local address for a blob.
    if base_path == 'blob/put' && method == 'POST'
      bucket = query['bucket'].to_s
      key = query['key'].to_s
      if bucket.empty? || key.empty?
        raise BackboneError, 'drift: backbone blob/put: HTTP 400: bucket and key are required'
      end
      s['blobs'][_blob_address(bucket, key)] = body
      return nil
    end
    if base_path == 'blob/get' && method == 'GET'
      bucket = query['bucket'].to_s
      key = query['key'].to_s
      addr = _blob_address(bucket, key)
      # ABSENT IS AN ERROR, matching the slice's 404 and Go's SDK. Returning nil
      # would make "never stored" and "stored an empty value" the same answer,
      # which is the defect this whole path is being fixed for.
      unless s['blobs'].key?(addr)
        raise BackboneError, "drift: backbone blob/get: HTTP 404: no object #{key.inspect} in bucket #{bucket.inspect}"
      end
      return s['blobs'][addr]
    end

    # Secret — in local dev, read from environment variables (loaded from .env by the CLI)
    if base_path == 'secret/get' && method == 'GET'
      return ENV[query['name']]
    end

    # Lock
    if base_path == 'lock/acquire' && method == 'POST'
      name = (body || {})['name'] || ''
      return nil if s['locks'].key?(name)
      s['next_id'] += 1
      token = "local-lock-#{s['next_id']}"
      s['locks'][name] = token
      return { 'token' => token }
    end
    if base_path == 'lock/release' && method == 'POST'
      s['locks'].delete((body || {})['name'] || '')
      return nil
    end

    nil
  end

  # Raised by Drift::Deed::JWT.verify on validation failure. `reason` is one
  # of the stable wire strings: malformed, bad_signature, expired, not_yet_valid,
  # wrong_algorithm, wrong_issuer, wrong_audience, invalid_claims, missing_exp,
  # internal_error. Kept top-level (it is an error type, not a state entrypoint).
  class JWTError < StandardError
    attr_reader :reason
    def initialize(reason)
      super("jwt verify: #{reason}")
      @reason = reason
    end
  end

  # Raised by Drift::Deed's Vault/Link/Pocket calls on a non-2xx HTTP response
  # from a Deed route -- e.g. Vault.get/Pocket.get on a uid/key that never
  # wrote anything propagate the 404 as this error rather than returning nil
  # (see their doc comments). Kept top-level for the same reason as JWTError:
  # it is an error type, not a state/identity entrypoint.
  class DeedError < StandardError; end

  # Raised by any Backbone call (Secret, Cache, NoSQL, Queue, Blob, Lock, SQL,
  # Realtime) on a non-2xx HTTP response -- a 404/409/etc body is an ERROR,
  # not data, matching the Go SDK's callBackboneHTTP and Deed's DeedError
  # above. In particular a "not found" Get (Secret.get on an undeclared name,
  # Blob.get on an unwritten key, NoSQL Collection#read on an unknown key) now
  # raises instead of silently returning nil -- the same convention as every
  # other language's SDK.
  class BackboneError < StandardError; end

  # ===========================================================================
  # Backbone — the B of the sacred A·B·C triad. The SOLE entrypoint for every
  # state primitive. Use Drift::Backbone::Secret, Drift::Backbone.queue(...),
  # Drift::Backbone::Realtime, etc. — nothing stateful lives at the top level.
  # ===========================================================================

  module Backbone

    # -------------------------------------------------------------------------
    # Secret
    # -------------------------------------------------------------------------

    module Secret
      # Read order:
      #   1. DRIFT_SECRET_<NAME> env var — set by the runner from the
      #      function's Driftfile `secrets:` list. This is the only path
      #      that works in production: backbone /secret/get is SAT-guarded
      #      and the subprocess does not have the SAT.
      #   2. HTTP fallback — local-dev (`drift atomic run`) only. In
      #      production the call returns 401.
      def self.get(name)
        env_val = ENV["DRIFT_SECRET_#{name.upcase}"]
        return env_val unless env_val.nil?
        resp = Drift._call('GET', "secret/get?name=#{URI.encode_www_form_component(name)}")
        resp.is_a?(String) ? resp : (resp ? JSON.generate(resp) : '')
      end

      # The value this secret held before it was last replaced, while that is
      # still inside its grace window; '' once it closes.
      #
      # For a credential the handler VERIFIES rather than presents — a webhook
      # signing secret whose sender is still using the old value while they
      # catch up.
      #
      # '' rather than raising when there is none: that is the normal state, and
      # the caller's branch is the same whether the secret was never replaced,
      # was replaced long ago, or does not exist.
      def self.previous(name)
        ENV["DRIFT_SECRET_#{name.upcase}_PREVIOUS"] || ''
      end

      def self.set(name, value)
        Drift._call('POST', 'secret/set', { 'name' => name, 'value' => value })
      end

      def self.delete(name)
        Drift._call('DELETE', "secret/delete?name=#{URI.encode_www_form_component(name)}")
      end
    end

    # -------------------------------------------------------------------------
    # Cache
    # -------------------------------------------------------------------------

    module Cache
      def self.get(key)
        Drift._call('GET', "cache/get?key=#{URI.encode_www_form_component(key)}")
      end

      def self.set(key, value, ttl:)
        payload = { 'key' => key, 'value' => value }
        payload['ttl'] = ttl if ttl > 0
        Drift._call('POST', 'cache/set', payload)
      end

      def self.delete(key)
        Drift._call('DELETE', "cache/del?key=#{URI.encode_www_form_component(key)}")
      end
    end

    # -------------------------------------------------------------------------
    # NoSQL
    # -------------------------------------------------------------------------

    module Nosql
      def self.collection(name)
        Collection.new(name)
      end

      class Collection
        def initialize(name)
          @name = name
        end

        def insert(doc)
          payload = { 'collection' => @name }
          if doc.is_a?(Hash)
            payload.merge!(doc)
          else
            payload['data'] = doc
          end
          resp = Drift._call('POST', 'write', payload)
          resp.is_a?(Hash) ? (resp['key'] || '') : ''
        end

        def read(key)
          Drift._call('GET', "read?collection=#{URI.encode_www_form_component(@name)}&key=#{URI.encode_www_form_component(key)}")
        end

        def get(id)
          path = "nosql/list?collection=#{URI.encode_www_form_component(@name)}&field=_id&value=#{URI.encode_www_form_component(id)}"
          rows = Drift._call('GET', path)
          rows = rows.is_a?(Array) ? rows : []
          rows.first
        end

        def delete(key)
          Drift._call('POST', "nosql/delete?collection=#{URI.encode_www_form_component(@name)}&key=#{URI.encode_www_form_component(key)}")
        end

        # Return ONE page of documents, optionally filtered.
        #
        # Every entry in `filter` must match: { 'group' => 'g1', 'status' => 'open' }
        # returns the documents whose `group` is "g1" AND whose `status` is "open".
        # A filter combines at most 8 fields, each compared against a top-level
        # field of the document, and every field and value in a filter of two or
        # more must be non-empty.
        #
        # Pass a limit for any collection that grows. Omitting it does not mean
        # "everything" — the platform applies its own default of 100 documents and
        # returns a short list with nothing marking it truncated, so a caller
        # cannot tell "all of them" from "the first hundred". Rows come back in key
        # order rather than newest-first, so a capped read of an append-only log is
        # missing its most recent entries. The platform clamps the limit to 1000.
        #
        # `after` resumes from a document's `_key`. Use list_all for a collection
        # that can outgrow one page.
        def list(filter = nil, limit: nil, after: nil)
          path = "nosql/list?collection=#{URI.encode_www_form_component(@name)}"
          if filter
            filter.each do |k, v|
              path += "&field=#{URI.encode_www_form_component(k)}&value=#{URI.encode_www_form_component(v)}"
            end
          end
          path += "&limit=#{limit.to_i}" if limit && limit.to_i > 0
          path += "&after=#{URI.encode_www_form_component(after.to_s)}" if after && !after.to_s.empty?
          resp = Drift._call('GET', path)
          resp.is_a?(Array) ? resp : []
        end

        # Return EVERY document matching the filter, paging until exhausted.
        #
        # One page is capped at 1000 and its response carries nothing marking it
        # short, so a bigger collection cannot be read correctly with list alone —
        # and because rows arrive in key order rather than newest-first, what a
        # capped read omits is arbitrary rather than merely recent. An append-only
        # log is the case that breaks: a Merkle root over a subset of the log is
        # not a proof of the log.
        #
        # Every matching document is held in memory at once — the point for a
        # ledger, and a cost worth knowing elsewhere, since a function runs under
        # a limit.
        def list_all(filter = nil)
          page = Drift::LIST_MAX
          out = []
          after = nil
          loop do
            rows = list(filter, limit: page, after: after)
            out.concat(rows)
            return out if rows.length < page

            nxt = rows.last.is_a?(Hash) ? rows.last['_key'] : nil
            raise 'drift: list row carries no _key, so the collection cannot be paged' if nxt.nil? || nxt.to_s.empty?
            # A full page that does not move the cursor would loop forever. Report
            # it rather than returning a short read, which is the failure this
            # method exists to prevent.
            raise "drift: listing #{@name} did not advance past _key #{after}" if nxt == after

            after = nxt
          end
        end

        # Return ONE page of documents in the order they were WRITTEN.
        #
        # list and list_all return rows in storage-key order, which is not the
        # order anything was appended: the key's counter is not zero-padded, so a
        # collection written 1…12 comes back 10, 11, 12, 1, 2 … 9. That is stable
        # and complete and it is not chronological, and it LOOKS chronological
        # for the first nine documents — long enough to pass a manual test.
        #
        # This is the read for anything shaped like a LOG: an event store, a
        # ledger, an activity feed, an outbox, a chat history. The platform keeps
        # a separate order index for it, so no document key changes and a cursor
        # you already hold keeps working.
        #
        # NO FILTER. The field index carries the same unpadded key the scan does,
        # so an ordered filtered read needs a second index rather than a flag —
        # the platform refuses the combination rather than quietly ignoring it.
        # Filter in the caller, or keep the partition in its own collection.
        #
        # Same limit rules as list: pass one for any collection that grows, and
        # the platform clamps to 1000. Use list_all_in_order for a log past a
        # page.
        def list_in_order(limit: nil, after: nil)
          path = "nosql/list?order=insertion&collection=#{URI.encode_www_form_component(@name)}"
          path += "&limit=#{limit.to_i}" if limit && limit.to_i > 0
          path += "&after=#{URI.encode_www_form_component(after.to_s)}" if after && !after.to_s.empty?
          resp = Drift._call('GET', path)
          resp.is_a?(Array) ? resp : []
        end

        # Return EVERY document in the order it was written, paging until the
        # collection is exhausted.
        #
        # This is what makes a hash-chained log verifiable: walking it in order
        # is the whole point, and a Merkle root over a subset is not a proof of
        # the set. Every document is held in memory at once — the point for a
        # ledger, and a cost worth knowing elsewhere, since a function runs under
        # a limit.
        def list_all_in_order
          page = Drift::LIST_MAX
          out = []
          after = nil
          loop do
            rows = list_in_order(limit: page, after: after)
            out.concat(rows)
            return out if rows.length < page

            nxt = rows.last.is_a?(Hash) ? rows.last['_key'] : nil
            raise 'drift: list row carries no _key, so the collection cannot be paged' if nxt.nil? || nxt.to_s.empty?
            # A full page that does not move the cursor would loop forever. Same
            # guard, same reason, as list_all: a short read is the failure this
            # method exists to prevent.
            raise "drift: listing #{@name} did not advance past _key #{after}" if nxt == after

            after = nxt
          end
        end

        def drop
          Drift._call('POST', "nosql/drop?collection=#{URI.encode_www_form_component(@name)}")
        end
      end
    end

    # -------------------------------------------------------------------------
    # Queue
    # -------------------------------------------------------------------------

    def self.queue(name)
      QueueHandle.new(name)
    end

    # The slice takes a push's queue name in the JSON body, and a pop's, a
    # peek's and a length's in the query string and nowhere else. A pop or a
    # peek answers with the message's envelope ({id, body, timestamp}); the
    # caller gets the body it pushed, or nil when the queue is empty. A queue
    # nothing was ever pushed to does not exist, and every read of it raises.
    class QueueHandle
      def initialize(name)
        @name = name
      end

      # body must be a Hash; the slice refuses anything else. Returns the id the
      # slice gave the message.
      def push(body)
        reply = Drift._call('POST', 'queue/push', { 'queue' => @name, 'body' => body })
        id = reply.is_a?(Hash) ? reply['id'] : nil
        unless id.is_a?(String) && !id.empty?
          raise BackboneError, "drift: queue #{@name}: the push may have succeeded, but its reply carries no id: #{reply.inspect}"
        end
        id
      end

      # Remove the message at the head of the queue and return its body.
      def pop
        head('POST', 'queue/pop')
      end

      # The body of the message at the head, left in place.
      def peek
        head('GET', 'queue/peek')
      end

      # How many messages are waiting.
      def len
        reply = Drift._call('GET', at('queue/len'))
        unless reply.is_a?(Hash) && reply['length'].is_a?(Integer)
          raise BackboneError, "drift: queue #{@name}: the length reply is unreadable: #{reply.inspect}"
        end
        reply['length']
      end

      private

      def at(path)
        "#{path}?queue=#{URI.encode_www_form_component(@name)}"
      end

      def head(method, path)
        msg = Drift._call(method, at(path))
        return nil if msg.nil?
        unless msg.is_a?(Hash) && msg.key?('body')
          raise BackboneError, "drift: queue #{@name}: the #{path} reply is not a message: #{msg.inspect}"
        end
        msg['body']
      end
    end

    # -------------------------------------------------------------------------
    # Blob
    # -------------------------------------------------------------------------

    module Blob
      def self._split(name)
        i = name.index('/')
        i ? [name[0...i], name[(i + 1)..]] : ['default', name]
      end

      def self.put(name, data, content_type: nil)
        bucket, key = _split(name)
        path = "blob/put?bucket=#{URI.encode_www_form_component(bucket)}&key=#{URI.encode_www_form_component(key)}"
        bytes = data.is_a?(String) ? data : data.to_s
        Drift._call_raw('POST', path, bytes, content_type || 'application/octet-stream')
      end

      def self.get(name)
        bucket, key = _split(name)
        path = "blob/get?bucket=#{URI.encode_www_form_component(bucket)}&key=#{URI.encode_www_form_component(key)}"
        # Same dispatch as the put, so the two agree on where a blob lives. This
        # used to `return nil` in local dev, which made a missing blob and a
        # stored empty one the same answer.
        return Drift._call_local('GET', path, nil) if Drift._get_backbone_url.empty?
        code, body = Drift._backbone_http('GET', path, nil, nil)
        Drift._check_backbone_status!(code, body, path)
        body
      end
    end

    # -------------------------------------------------------------------------
    # Lock
    # -------------------------------------------------------------------------

    module Lock
      def self.acquire(name, ttl:)
        resp = Drift._call('POST', 'lock/acquire', { 'name' => name, 'ttl' => ttl })
        (resp || {})['token'] || ''
      end

      def self.release(name, token)
        Drift._call('POST', 'lock/release', { 'name' => name, 'token' => token })
      end
    end

    # -------------------------------------------------------------------------
    # Realtime — pub/sub fan-out over the slice's Canvas WebSocket hub.
    # -------------------------------------------------------------------------
    #
    # Subscribers connect over WebSocket at the Canvas route /realtime/<name>;
    # publish fans a message out to every connected subscriber.

    module Realtime
      def self.channel(name)
        Channel.new(name)
      end

      class Channel
        def initialize(name)
          @name = name
        end

        # Publish a message to every subscriber. Returns the recipient count.
        def publish(message)
          resp = Drift._call('POST', 'realtime/publish', { 'channel' => @name, 'message' => message })
          resp.is_a?(Hash) ? (resp['recipients'] || 0) : 0
        end

        # The number of subscribers currently connected to this channel.
        def presence
          resp = Drift._call('GET', "realtime/presence?channel=#{URI.encode_www_form_component(@name)}")
          resp.is_a?(Hash) ? (resp['present'] || 0) : 0
        end
      end
    end

    # -------------------------------------------------------------------------
    # SQL — per-slice SQLite databases.
    # -------------------------------------------------------------------------

    def self.sql(name)
      Drift::SqlDb.new(name)
    end
  end

  # ===========================================================================
  # Deed — identity, verified. The fourth pillar alongside Atomic / Backbone /
  # Canvas -- a peer subsystem, not a Backbone primitive, with its own
  # loopback listener (DEED_URL) separate from Backbone's (BACKBONE_URL).
  #
  #   Drift::Deed::KeyAuth / JWT / Vault / Link / Pocket
  #
  # KeyAuth: passwordless Ed25519 device-key auth. JWT: general-purpose HS256
  # sign/verify (KeyAuth mints its own tokens through it). Vault: an
  # account-key-wrapped keyring. Link: multi-device attestation / enrollment /
  # revocation. Pocket: E2EE per-identity app data, JWT-gated.
  #
  # Not to be confused with cross-slice calling (Drift::Edge.slice(name) /
  # Drift.caller_slice, further below) -- that's inter-slice networking, an
  # unrelated concept. Deed::Link enrolls another DEVICE for the same
  # identity; it has nothing to do with calling another SLICE.
  # ===========================================================================

  module Deed

    # -------------------------------------------------------------------------
    # KeyAuth — passwordless Ed25519 device-key auth.
    # -------------------------------------------------------------------------
    #
    # uid = the public key. `challenge` mints a one-time nonce; the client signs
    # the canonical {domain,nonce,pubkey,slice}; `verify` checks the signature and
    # returns THIS slice's session JWT. `domain` namespaces the signature per
    # app (replay-safety).

    module KeyAuth
      def self.challenge(pubkey)
        resp = Drift._call_deed('POST', 'keyauth/challenge', { 'pubkey' => pubkey })
        resp.is_a?(Hash) ? (resp['nonce'] || '') : ''
      end

      def self.verify(pubkey, sig, domain)
        resp = Drift._call_deed('POST', 'keyauth/verify', { 'pubkey' => pubkey, 'sig' => sig, 'domain' => domain })
        resp.is_a?(Hash) ? (resp['token'] || '') : ''
      end
    end

    # -------------------------------------------------------------------------
    # JWT — general-purpose HS256 sign/verify.
    # -------------------------------------------------------------------------
    #
    # Signed with the slice's per-slice JKey. The signing key never leaves the
    # slice's backbone process; all operations flow through loopback HTTP to
    # backbone /jwt/{sign,verify,slice-id}. KeyAuth mints its own session
    # tokens through this same primitive.
    #
    # Design: internal/todo/slice-jwt-primitive.md.

    module JWT
      # Sign a JWT with the slice's HS256 JKey. `exp` is required; `iat`,
      # `iss`, and `jti` are auto-set when nil. `custom` is a hash of
      # app-specific claims that the platform never inspects.
      def self.issue(sub: nil, exp: nil, iat: nil, nbf: nil, iss: nil, aud: nil, jti: nil, custom: nil)
        body = {}
        body['sub']    = sub    unless sub.nil?
        body['exp']    = exp    unless exp.nil?
        body['iat']    = iat    unless iat.nil?
        body['nbf']    = nbf    unless nbf.nil?
        body['iss']    = iss    unless iss.nil?
        body['aud']    = aud    unless aud.nil?
        body['jti']    = jti    unless jti.nil?
        body['custom'] = custom unless custom.nil?
        resp = Drift._call_deed('POST', 'jwt/sign', body)
        (resp || {})['token']
      end

      # Validate a token. Returns the parsed claims hash on success;
      # raises Drift::JWTError on validation failure.
      def self.verify(token, audience: nil, allowed_issuer: nil)
        body = { 'token' => token }
        body['audience']       = audience       unless audience.nil?
        body['allowed_issuer'] = allowed_issuer unless allowed_issuer.nil?
        resp = Drift._call_deed('POST', 'jwt/verify', body)
        raise JWTError.new('internal_error') unless resp.is_a?(Hash)
        raise JWTError.new(resp['reason'] || 'internal_error') unless resp['valid']
        resp['claims'] || {}
      end

      # The slice's auto-set issuer string ("drift-slice-<user>-<slice>").
      def self.slice_id
        resp = Drift._call_deed('GET', 'jwt/slice-id')
        resp.is_a?(Hash) ? (resp['slice_id'] || '') : ''
      end
    end

    # -------------------------------------------------------------------------
    # Vault — zero-knowledge recovery store.
    # -------------------------------------------------------------------------
    #
    # Opaque, user-scoped, append-only. The client encrypts the blob under a
    # key derived from its recovery phrase (which the slice NEVER sees), so
    # Drift stores the backup but cannot read it. Scoped to a uid the caller
    # supplies -- typically the authenticated KeyAuth pubkey. Backed by Deed's
    # own dedicated routes (deed/vault/*) -- no Driftfile declaration needed,
    # and no generic-NoSQL-collection scan behind it any more.

    module Vault
      # Append an opaque encrypted backup blob for uid. Append-only -- a new
      # version each call; get returns the newest.
      def self.put(uid, blob)
        Drift._call_deed('POST', 'deed/vault/put', { 'uid' => uid, 'blob' => blob })
      end

      # Return the most recent backup blob for uid. Raises Drift::DeedError if
      # uid has never written one (same "not found is an error" convention
      # observed by the other Deed accessors below -- see Pocket.get).
      def self.get(uid)
        resp = Drift._call_deed('GET', "deed/vault/get?uid=#{URI.encode_www_form_component(uid)}")
        raise DeedError, "drift: vault get: no blob for uid #{uid.inspect}" unless resp.is_a?(Hash)
        resp['blob']
      end
    end

    # -------------------------------------------------------------------------
    # Link — multi-device continuity.
    # -------------------------------------------------------------------------
    #
    # Generalizes the enroll/attest/revoke pattern so an identity's KeyAuth
    # session can move to a second, third, ... device. The signature
    # parameters below (sig, attesting_pubkey, etc.) are produced entirely
    # client-side -- this SDK only forwards them, the same way KeyAuth.verify
    # forwards a signature it never computes itself. The one rule the whole
    # design rests on: Deed verifies, it never decides -- a device is only
    # ever added on the strength of a signature from a device already active
    # in the identity's registry.
    #
    # Not to be confused with Drift::Edge.slice(name)/Drift.caller_slice
    # further below -- this Link enrolls a DEVICE for one identity, it does
    # not call another slice.

    module Link
      # Start a device-linking session for a not-yet-enrolled device's
      # pubkey (usually carried in a QR code alongside the pubkey). Returns
      # a session ID for an already-active device to present to attest.
      #
      # Named `begin`, not `start`, to track the wire route 1:1 -- `begin`
      # compiles fine as a plain method name given an explicit receiver
      # (it's a reserved word only in expression position); Drift::SqlDb#begin
      # elsewhere in this file is the same precedent already in production.
      #
      # metadata is an optional opaque string an attesting device can read
      # back via session_info -- e.g. an ephemeral key it should seal a
      # payload for. Deed never interprets it.
      def self.begin(pubkey, metadata: nil)
        body = { 'pubkey' => pubkey }
        body['metadata'] = metadata unless metadata.nil?
        resp = Drift._call_deed('POST', 'deed/link/begin', body)
        resp.is_a?(Hash) ? (resp['session_id'] || '') : ''
      end

      # A read-only, repeatable peek at a pending session -- what an
      # attesting device (which only ever learns session_id, from a
      # scanned/typed code) uses to learn new_pubkey (attest's message is
      # verified server-side against the session's own stored value, never
      # the request body, so the attester has to reconstruct it exactly)
      # and whatever opaque metadata the joining device passed to begin.
      # Returns { 'new_pubkey' => ..., 'metadata' => ... }.
      def self.session_info(session_id)
        resp = Drift._call_deed('POST', 'deed/link/session', { 'session_id' => session_id })
        resp.is_a?(Hash) ? resp : {}
      end

      # Render text (in practice, a Link session ID) as a scannable QR
      # code, returning inline SVG markup. Pure rendering -- no session or
      # identity involvement, so it works for any short string.
      def self.qr(text)
        resp = Drift._call_deed('POST', 'deed/link/qr', { 'text' => text })
        resp.is_a?(Hash) ? (resp['svg'] || '') : ''
      end

      # Have an already-active device vouch for the session's pending
      # device. `sig` is the client's signature over the canonical
      # {domain,identity,new_pubkey,slice} message -- computed client-side, never
      # by this SDK.
      #
      # sealed is an optional opaque string relayed back once complete
      # reports "attested" -- e.g. a payload end-to-end-encrypted for
      # whatever key the joiner published as begin's metadata. Deed only
      # relays it, never opens it.
      def self.attest(identity, session_id, attesting_pubkey, sig, sealed: nil)
        body = {
          'identity' => identity, 'session_id' => session_id,
          'attesting_pubkey' => attesting_pubkey, 'sig' => sig,
        }
        body['sealed'] = sealed unless sealed.nil?
        Drift._call_deed('POST', 'deed/link/attest', body)
      end

      # Poll a session the new device started with begin, returning whether
      # an active device has attested it yet:
      # { 'status' => ..., 'identity' => ..., 'sealed' => ... } --
      # 'identity'/'sealed' are only set once status == "attested" ('sealed'
      # only if attest supplied one).
      def self.complete(session_id)
        resp = Drift._call_deed('POST', 'deed/link/complete', { 'session_id' => session_id })
        resp.is_a?(Hash) ? resp : {}
      end

      # Deactivate target_pubkey in identity's device registry. Any
      # currently-active device may revoke another (or itself);
      # revoking_pubkey is the device doing the revoking, sig its signature
      # over the canonical {domain,identity,slice,target_pubkey} message.
      def self.revoke(identity, target_pubkey, revoking_pubkey, sig)
        Drift._call_deed('POST', 'deed/link/revoke', {
          'identity' => identity, 'target_pubkey' => target_pubkey,
          'revoking_pubkey' => revoking_pubkey, 'sig' => sig,
        })
      end
    end

    # -------------------------------------------------------------------------
    # Pocket — E2EE per-identity app data.
    # -------------------------------------------------------------------------
    #
    # An app's actual data -- content-keyed, following an identity across
    # every device Link has enrolled. The crypto work happens entirely
    # client-side before anything reaches this primitive; Pocket never
    # encrypts or decrypts the payload itself. Every call takes token
    # explicitly (the JWT KeyAuth.verify returned) rather than holding
    # hidden session state -- matching the rest of this SDK's stateless
    # posture inside an Atomic function invocation. The token's sub is the
    # only identity a call can read or write under; there is no way to name
    # a different one.

    module Pocket
      # Store blob under key for whichever identity token resolves to.
      def self.set(token, key, blob)
        Drift._call_deed_auth('POST', 'deed/pocket/set', token, { 'key' => key, 'blob' => blob })
      end

      # Return the blob stored under key for token's identity. Raises
      # Drift::DeedError if no such key exists.
      def self.get(token, key)
        resp = Drift._call_deed_auth('GET', "deed/pocket/get?key=#{URI.encode_www_form_component(key)}", token)
        raise DeedError, "drift: pocket get: no blob for key #{key.inspect}" unless resp.is_a?(Hash)
        resp['blob']
      end

      # Remove key for token's identity. Raises Drift::DeedError if no such
      # key exists.
      def self.delete(token, key)
        Drift._call_deed_auth('POST', 'deed/pocket/delete', token, { 'key' => key })
      end

      # Return every key stored under token's identity -- never another
      # identity's, even by guessing.
      def self.list(token)
        resp = Drift._call_deed_auth('GET', 'deed/pocket/list', token)
        resp.is_a?(Array) ? resp : []
      end
    end
  end

  # ---------------------------------------------------------------------------
  # Logging
  # ---------------------------------------------------------------------------

  def self.log(msg)
    $stderr.puts msg.to_s
    $stderr.flush
  end

  # ---------------------------------------------------------------------------
  # HTTP client
  # ---------------------------------------------------------------------------

  # Default 30s timeout. A function calling a hung remote shouldn't
  # hold an Atomic invocation open longer than this; the runner's
  # per-invocation deadline is the absolute ceiling.
  def self.http_request(method, url, headers = {}, body = nil, timeout: 30)
    uri = URI(url)
    http = Net::HTTP.new(uri.host, uri.port)
    http.use_ssl = uri.scheme == 'https'
    http.open_timeout = timeout
    http.read_timeout = timeout

    request = case method.upcase
    when 'GET'    then Net::HTTP::Get.new(uri)
    when 'POST'   then Net::HTTP::Post.new(uri)
    when 'PUT'    then Net::HTTP::Put.new(uri)
    when 'DELETE' then Net::HTTP::Delete.new(uri)
    when 'PATCH'  then Net::HTTP::Patch.new(uri)
    else Net::HTTP::Get.new(uri)
    end

    (headers || {}).each { |k, v| request[k] = v }
    request.body = body if body

    resp = http.request(request)
    { 'status' => resp.code.to_i, 'body' => resp.body }
  end

  # ─── SSE ──────────────────────────────────────────────────────────────────────

  def self.run_sse(&handler)
    _answer_start_check
    if ENV['DRIFT_RUNTIME']
      req = JSON.parse($stdin.read)
      emit = ->(event, data) {
        $stdout.write("event: #{event}\n") if event
        $stdout.write("data: #{JSON.generate(data)}\n\n")
        $stdout.flush
      }
      handler.call(req, emit)
    else
      _run_local_sse(handler)
    end
  end

  # Local-dev SSE server. WEBrick buffers responses, which defeats streaming;
  # we use a raw TCPServer so each `emit` flushes to the wire immediately.
  # The handler is called with (req, emit) where emit is a lambda mirroring
  # the deployed-mode protocol.
  def self._run_local_sse(handler)
    require 'socket'
    port = (ENV['PORT'] || '8080').to_i
    server = TCPServer.new(port)
    $stderr.puts "drift-sdk: local SSE server starting on :#{port}"
    trap('INT') { server.close; exit }

    loop do
      sock = server.accept
      Thread.new(sock) do |s|
        begin
          request_line = s.gets
          next unless request_line
          _, path_query, _ = request_line.split(' ', 3)
          path, query = (path_query || '/').split('?', 2)

          headers = {}
          while (line = s.gets)
            break if line.strip.empty?
            k, v = line.split(':', 2)
            headers[k.downcase.strip] = (v || '').strip if k && v
          end

          body = nil
          if (cl = headers['content-length']&.to_i) && cl > 0
            raw = s.read(cl)
            begin
              body = JSON.parse(raw)
            rescue JSON::ParserError
              body = raw
            end
          end

          req = {
            'path' => path,
            'headers' => headers,
            'query' => query || '',
            'body' => body,
          }

          s.write("HTTP/1.1 200 OK\r\n" \
                  "Content-Type: text/event-stream\r\n" \
                  "Cache-Control: no-cache, no-transform\r\n" \
                  "Connection: keep-alive\r\n" \
                  "X-Accel-Buffering: no\r\n" \
                  "\r\n")
          s.flush

          emit = ->(event, data) {
            s.write("event: #{event}\n") if event
            s.write("data: #{JSON.generate(data)}\n\n")
            s.flush
          }

          begin
            handler.call(req, emit)
          rescue => e
            (s.write("event: error\ndata: #{JSON.generate({'error' => e.to_s})}\n\n") rescue nil)
          end
        ensure
          s.close rescue nil
        end
      end
    end
  end

  # ─── WebSocket ────────────────────────────────────────────────────────────────

  class WsConn
    def read
      line = $stdin.gets
      return nil unless line
      line = line.strip
      return nil if line.empty?
      begin
        JSON.parse(line)
      rescue JSON::ParserError
        line
      end
    end

    def write(data)
      $stdout.puts(JSON.generate(data))
      $stdout.flush
    end

    def write_raw(msg)
      $stdout.puts(msg)
      $stdout.flush
    end
  end

  def self.run_ws(&handler)
    _answer_start_check
    if ENV['DRIFT_RUNTIME']
      first_line = $stdin.gets
      req = first_line ? JSON.parse(first_line) : {}
      conn = WsConn.new
      handler.call(req, conn)
    else
      _run_local(handler)
    end
  end

  # ---------------------------------------------------------------------------
  # Edge: slice-to-slice links (unrelated to Drift::Deed::Link)
  # ---------------------------------------------------------------------------
  #
  # Not Backbone, and NOT Deed — this is inter-slice networking: one slice
  # calling another slice it's linked to. Drift::Deed::Link (above) is a
  # different thing entirely: it enrolls another DEVICE under the same
  # identity. Same English word, unrelated concepts -- don't conflate them.
  #
  # A link is an Edge fact, declared under edge.links in the Driftfile:
  #
  #   edge:
  #     links: [billing, docs]

  def self._link_env_name(name)
    'DRIFT_LINK_' + name.upcase.gsub(/[^A-Z0-9]/, '_') + '_URL'
  end

  class SliceClient
    def initialize(name)
      @name = name
    end

    def _url(path)
      base = ENV[Drift._link_env_name(@name)]
      if base.nil? || base.empty?
        raise "drift: slice \"#{@name}\" is not linked: declare it under edge.links in the Driftfile"
      end
      base.chomp('/') + '/' + path.to_s.sub(%r{\A/}, '')
    end

    # The X-Drift-Slice identity header is attached last, and a caller's own
    # X-Drift-Slice is dropped in any letter case, so a caller cannot relabel
    # the call. It is omitted when the runtime supplies no identity: an empty
    # header would assert an identity of "" rather than none. See caller_slice
    # for why the header is a label and never evidence.
    def request(method, path, headers: {}, body: nil)
      url = _url(path)
      own = ENV['DRIFT_SLICE'].to_s
      h = {}
      (headers || {}).each do |k, v|
        next if !own.empty? && k.to_s.downcase == 'x-drift-slice'
        h[k] = v
      end
      h['X-Drift-Slice'] = own unless own.empty?
      Drift.http_request(method, url, h, body)
    end

    def get(path)
      request('GET', path)
    end

    def post(path, body = nil)
      request('POST', path,
              headers: { 'Content-Type' => 'application/json' },
              body: body.nil? ? nil : JSON.generate(body))
    end
  end

  # Edge is the entrypoint for calling another slice of the same owner that
  # this slice links to under edge.links in the Driftfile.
  module Edge
    # A client for a slice linked under edge.links. The call stays inside Drift
    # and carries this slice's identity (X-Drift-Slice) as a label when the
    # runtime supplies one.
    def self.slice(name)
      SliceClient.new(name)
    end
  end

  # Deprecated: use Drift::Edge.slice(name), which returns exactly the same
  # client. This spelling keeps working, with the same behaviour.
  def self.slice(name)
    Edge.slice(name)
  end

  # The linked slice that called this request, or "" if not via a link. It
  # reads a header the caller writes, so it is a label for logging and routing
  # and authorises nothing.
  def self.caller_slice(req)
    headers = (req || {})['headers'] || {}
    headers.each { |k, v| return v if k.to_s.downcase == 'x-drift-slice' }
    ''
  end

  # An environment variable value ("" if unset).
  def self.env(key)
    ENV[key] || ''
  end

  # ─── SQL ────────────────────────────────────────────────────────────────────
  #
  # Per-slice SQLite databases. Reached via Drift::Backbone.sql(name). Wire
  # shape: one JSON envelope per call ({db, sql, args, tx?}).
  # See docs/memos/backbone-sql.md.
  #
  #   db = Drift::Backbone.sql("clinic")
  #   rows = db.query("SELECT * FROM appointments WHERE slot >= ?", ["2026-05-01"])
  #   res = db.execute("INSERT INTO appointments(...) VALUES(?, ?)", ["alice", "10:00"])
  #   db.transaction do |tx|
  #     tx.execute("UPDATE appointments SET status=? WHERE id=?", ["confirmed", 7])
  #   end
  #
  # SqlDb/SqlTx are implementation classes — reach them through Backbone.sql.

  # The `args` every statement sends: always a JSON array. A default parameter
  # covers an omitted argument and not an explicit nil, which would go out as
  # `"args":null`, and a slice that reads args as a list refuses that whole body
  # as invalid JSON.
  def self._sql_args(args)
    args.nil? ? [] : args
  end

  class SqlDb
    def initialize(name)
      @name = name
    end

    def query(sql, args = [])
      resp = Drift._call('POST', 'sql/query',
                         { 'db' => @name, 'sql' => sql, 'args' => Drift._sql_args(args) }) || {}
      cols = resp['columns'] || []
      rows = resp['rows'] || []
      rows.map { |r| cols.zip(r).to_h }
    end

    def execute(sql, args = [])
      Drift._call('POST', 'sql/execute',
                  { 'db' => @name, 'sql' => sql, 'args' => Drift._sql_args(args) }) || {}
    end

    def begin
      resp = Drift._call('POST', 'sql/begin', { 'db' => @name }) || {}
      SqlTx.new(@name, resp['tx'])
    end

    def transaction
      tx = self.begin
      begin
        result = yield tx
        tx.commit
        result
      rescue StandardError
        begin
          tx.rollback
        rescue StandardError
          # idempotent: rollback failure is non-fatal
        end
        raise
      end
    end
  end

  class SqlTx
    def initialize(db, token)
      @db = db
      @token = token
    end

    def query(sql, args = [])
      resp = Drift._call('POST', 'sql/query',
                         { 'db' => @db, 'sql' => sql, 'args' => Drift._sql_args(args), 'tx' => @token }) || {}
      cols = resp['columns'] || []
      rows = resp['rows'] || []
      rows.map { |r| cols.zip(r).to_h }
    end

    def execute(sql, args = [])
      Drift._call('POST', 'sql/execute',
                  { 'db' => @db, 'sql' => sql, 'args' => Drift._sql_args(args), 'tx' => @token }) || {}
    end

    def commit
      Drift._call('POST', 'sql/commit', { 'tx' => @token })
    end

    def rollback
      Drift._call('POST', 'sql/rollback', { 'tx' => @token })
    end
  end

end
