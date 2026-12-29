// driftfile.go — keeping this machine's copy of the Driftfile format in step
// with the platform's.
//
// The platform owns the format and serves it from
// https://api.ondrift.eu/driftfile/schema. The CLI ships NO copy of it: a
// schema compiled into the binary is a second source of truth that goes stale
// the moment the platform moves, and the whole point of serving the format is
// that there is exactly one definition of it.
//
// So the schema arrives the first time this CLI talks to the platform for any
// reason, and is stored at ~/.drift/driftfile.schema.json. From then on:
//
//   - platform reachable   → fetch and overwrite the local copy, so the format
//     is never older than the last time this machine was online;
//   - platform unreachable → use the local copy, so being offline costs
//     freshness and nothing else.
//
// # The one consequence worth stating
//
// A CLI that has NEVER reached the platform has no schema and cannot validate
// a Driftfile. That is honest rather than a gap: a binary that has never met
// the platform has no basis for claiming what the format is, and inventing one
// is exactly how the two drifted apart before. One online command — any
// command — fixes it permanently.
//
// # Cost
//
// The refresh is a conditional request. The server derives its ETag from the
// format version, so a machine already holding the current schema pays one 304
// with an empty body rather than a re-download. That is what makes "refresh
// whenever we talk to the platform" affordable instead of chatty.
package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// driftfileRefreshOnce bounds the refresh to a single attempt per invocation.
// "Whenever we call the API" is the intent; once per PROCESS is the honest
// implementation — a single `drift apply` makes many HTTP calls, and paying a
// schema round-trip on each would be latency nobody asked for.
var driftfileRefreshOnce sync.Once

// DriftfileSchemaPath is where this machine's copy lives — beside the session,
// under the user's own dot-dir.
func DriftfileSchemaPath() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return "", errors.New("HOME is not set, so there is nowhere to keep the Driftfile schema")
	}
	return filepath.Join(home, ".drift", "driftfile.schema.json"), nil
}

// RefreshDriftfileSchema brings the local copies of the platform's formats up to
// date, best-effort: the Driftfile's, and the flow format's (flowschema.go), asked
// for side by side so the second costs no more time than the first. Called
// automatically on the first API contact of each invocation.
//
// Every failure is silent by design: this runs alongside whatever the user
// actually asked for, and a schema refresh must never be the reason a deploy
// or a login appears to fail.
func RefreshDriftfileSchema() {
	driftfileRefreshOnce.Do(refreshSchemas)
}

// refreshSchemas is the one refresh: both formats, concurrently, each bounded by
// its own short timeout.
func refreshSchemas() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		refreshFlowSchema()
	}()
	refreshDriftfileSchema()
	wg.Wait()
}

// ResetDriftfileSchemaRefresh lets the next RefreshDriftfileSchema attempt the
// refresh again, for a test that needs more than one attempt in its process.
func ResetDriftfileSchemaRefresh() {
	driftfileRefreshOnce = sync.Once{}
}

// ConsumeDriftfileSchemaRefresh marks this process's refresh as done without
// making it, for tests whose stub API counts the requests a command makes: the
// refresh runs on the first API contact of a process, so whichever test talks to
// the API first would otherwise meet it, and a test's result would depend on the
// order the tests run in.
func ConsumeDriftfileSchemaRefresh() {
	driftfileRefreshOnce = sync.Once{}
	driftfileRefreshOnce.Do(func() {})
}

func refreshDriftfileSchema() {
	req, err := http.NewRequest(http.MethodGet, APIBaseURL+"/driftfile/schema", nil)
	if err != nil {
		return
	}
	// The server's ETag is derived from the format version, so the version we
	// already hold reconstructs it — no second file to keep in step.
	if v := DriftfileSchemaVersion(); v != "" {
		req.Header.Set("If-None-Match", `"driftfile-`+v+`"`)
	}

	// Short. This is a side errand attached to someone else's command.
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	// Already current — the common case, and it costs an empty body.
	if resp.StatusCode == http.StatusNotModified || resp.StatusCode != http.StatusOK {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return
	}
	// Only overwrite with something that is actually a versioned schema.
	// Replacing a good local copy with whatever a captive portal returned
	// would turn "offline" into "corrupted".
	if driftfileVersionOf(raw) == "" {
		return
	}
	storeDriftfileSchema(raw)
}

func storeDriftfileSchema(raw []byte) {
	p, err := DriftfileSchemaPath()
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	// Write-then-rename: a schema half-written by an interrupted command is
	// worse than no schema, because it fails at parse time rather than at a
	// point anyone can act on.
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// LocalDriftfileSchema returns this machine's schema, or an error naming what
// to do about it.
func LocalDriftfileSchema() ([]byte, error) {
	p, err := DriftfileSchemaPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p) // #nosec G304 — a path this process wrote, under the user's own home
	if err != nil {
		return nil, fmt.Errorf(
			"no Driftfile schema on this machine yet.\n" +
				"The format is served by the platform and fetched the first time the CLI reaches it — " +
				"run any command while online (`drift slice list` will do) and it will be here from then on")
	}
	return raw, nil
}

// DriftfileSchemaVersion reports the format version this machine holds, or ""
// if it has never been fetched.
func DriftfileSchemaVersion() string {
	raw, err := LocalDriftfileSchema()
	if err != nil {
		return ""
	}
	return driftfileVersionOf(raw)
}

// DriftfileSchemaVersionOrNone renders the version for humans, including the
// case where there is not one yet.
func DriftfileSchemaVersionOrNone() string {
	if v := DriftfileSchemaVersion(); v != "" {
		return v
	}
	return "not fetched yet — run any command while online"
}

func driftfileVersionOf(raw []byte) string {
	var doc struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return doc.Version
}

// ImplementedDriftfileFormat is the format version this binary was built to
// understand.
//
// It has to be written down here, because nothing else on the machine can say
// it. The cached schema reports the format the PLATFORM last served, never the
// one this code was written against, so without a second number there is
// nothing to compare — and skew is then reachable only as a validation failure
// that names the symptom instead of the cause.
//
// Bump it in the release that implements a format change.
//
// The format is the DOCUMENT the platform's schema describes, which the HCL
// Driftfile compiles to (cmd/project/compile.go). Format 2 is that document and
// nothing else: the keys the compiler writes, with the spellings no compiler
// writes removed. The compiler writes no key format 1 lacked, so a binary
// implementing 2 also compiles a document format 1 accepts, and while a machine
// still holds format 1 it is told the schema is behind, never refused.
//
// 2.1.0 adds backbone.realtime.client_channels, which the compiler writes from
// the `realtime` block.
//
// 2.2.0 adds edge.site_auth.paths, which the compiler writes from the `paths`
// attribute of `site_auth`.
//
// 2.3.0 adds poll_ms and max_retry on a queue function, which the compiler writes
// from the `poll` and `max_retries` attributes of `function "QUEUE <name>"`, and
// `alerts` on a function, which it writes from its `alert` blocks.
//
// 2.4.0 changes what the egress text says (a block that names hosts without a
// mode is an allowlist), and no key.
//
// 3.0.0 removes `tests`, which the compiler no longer writes: a `test` block is
// refused at compile time.
//
// 3.1.0 adds `flow` on a function, which the compiler writes from the `flow`
// attribute of a `function` block: the path of a flow file that serves the function
// in place of a handler.
//
// 3.2.0 adds `headers` on a site, which the compiler writes from the `headers`
// blocks of a `site` block.
//
// 3.3.0 adds edge.rate_limit_per_address, which the compiler writes from the
// attribute of that name in the `edge` block, in requests per minute.
const ImplementedDriftfileFormat = "3.3.0"

// DriftfileFormatHeader carries ImplementedDriftfileFormat on every
// authenticated request.
//
// It is the only way the platform can tell one client from another: nothing
// else the CLI sends names a version, and there is no User-Agent. A gate that
// lives only in the client protects the people who have already upgraded, which
// is the exact complement of the population at risk — a binary too old to read
// the manifest it is applying will never run the new check. Only the server can
// refuse that request, and this is what lets it.
//
// A request carrying no such header is therefore meaningful rather than merely
// unlabelled: it is a client older than this change.
const DriftfileFormatHeader = "X-Driftfile-Format"

// DriftfileMajor returns the leading semver component, the only part that
// decides whether a client can read a file at all.
func DriftfileMajor(v string) int { return semverPart(v, 0) }

// driftfileMinor returns the second component. Inside one major it says only
// that this binary is BEHIND, never that it cannot read.
func driftfileMinor(v string) int { return semverPart(v, 1) }

// semverPart returns one dotted component, or 0 when it is absent or not a
// number.
//
// Unparseable grading as 0 is the safe direction and is deliberate: every
// comparison below asks whether the SERVED version is ahead, and 0 is never
// ahead. A version string this cannot read therefore says nothing, rather than
// becoming the reason a working deploy is refused.
func semverPart(v string, i int) int {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if i >= len(parts) {
		return 0
	}
	n, err := strconv.Atoi(parts[i])
	if err != nil {
		return 0
	}
	return n
}

// ReportDriftfileFormatSkew compares the format this binary implements against
// the one this machine holds, writes the warning if there is one, and returns
// an error when the two are too far apart for the parse below to mean anything.
//
// The one call a command makes before it parses a Driftfile.
//
// A held schema OLDER than the format this binary implements is refreshed
// first, once, because it is the one skew a refresh can cure: the cache is only
// as new as the last command that reached the platform, so a binary upgraded
// since then validates against a format it has outgrown and refuses every key
// added in between. The refresh is the same conditional request every online
// command makes, attempted only when the cache is known to be behind, so an
// offline lint of a current cache still touches no network; offline, it fails
// fast and the warning below says what to run.
func ReportDriftfileFormatSkew(w io.Writer) error {
	if driftfileSchemaBehind(ImplementedDriftfileFormat, DriftfileSchemaVersion()) {
		RefreshDriftfileSchema()
	}
	warning, err := driftfileFormatSkew(ImplementedDriftfileFormat, DriftfileSchemaVersion())
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintln(w, warning)
	}
	return nil
}

// driftfileFormatSkew grades one pair of versions.
//
// Three rungs, because there are three different situations:
//
//   - the served MAJOR is ahead — keys have been renamed, retyped or removed, so
//     this binary would misread a file written for that format. It refuses, and
//     every error the parse could have printed would have described the symptom.
//   - the served MINOR is ahead inside the same major — this binary is behind but
//     can still parse, so it says so and carries on.
//   - the held schema is BEHIND the format this binary implements. The binary
//     understands everything that schema can express, so nothing is refused; but
//     the document is validated against that schema, and a key added since is
//     refused as "not allowed" with nothing naming the cause. It says so, names
//     both versions and what refreshes the schema, and carries on.
//
// A served version that does not parse grades as 0 and therefore says nothing.
// A machine holding no schema, or a corrupted one, has a remedy of its own, and
// meeting either with a version complaint sends the user to fix the wrong thing.
func driftfileFormatSkew(implemented, served string) (string, error) {
	servedMajor, implementedMajor := DriftfileMajor(served), DriftfileMajor(implemented)

	if servedMajor > implementedMajor {
		return "", fmt.Errorf(
			"this platform speaks Driftfile format %s and this drift implements %s.\n"+
				"A major version differs, which means keys have been renamed, retyped or removed, "+
				"and this binary would misread a file written for it.\n"+
				"Upgrade with `drift upgrade`.",
			served, implemented)
	}

	if servedMajor == implementedMajor && driftfileMinor(served) > driftfileMinor(implemented) {
		return fmt.Sprintf(
			"This drift implements Driftfile format %s and the platform serves %s.\n"+
				"If a file that should be valid is refused below, that skew is the likely cause — "+
				"run `drift upgrade` before changing the Driftfile.",
			implemented, served), nil
	}

	if driftfileSchemaBehind(implemented, served) {
		return fmt.Sprintf(
			"This drift implements Driftfile format %s, and the schema on this machine is format %s.\n"+
				"The file is validated against %s, so a key added since then is refused below as not allowed.\n"+
				"Refresh the schema by running any command that reaches the platform, such as `drift slice list`, "+
				"then run this again. If the platform still serves %s after that, it does not accept those keys yet.",
			implemented, served, served, served), nil
	}

	return "", nil
}

// driftfileSchemaBehind reports whether the served version is older than the
// implemented one, in the major or in the minor. A served version that does not
// parse is never behind: a machine holding no schema, or a corrupted one, has a
// remedy of its own.
func driftfileSchemaBehind(implemented, served string) bool {
	servedMajor, implementedMajor := DriftfileMajor(served), DriftfileMajor(implemented)
	if servedMajor == 0 {
		return false
	}
	return servedMajor < implementedMajor ||
		(servedMajor == implementedMajor && driftfileMinor(served) < driftfileMinor(implemented))
}
