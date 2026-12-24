package project

// deploy.go reads what a manifest deploys: its functions and flows, its sites and
// its seeds, and refuses, before the platform is asked anything, a file whose
// parts cannot be deployed together. It also runs the file's hooks.
//
// It sends nothing. The platform deploys what `drift apply` hands it
// (platformapply.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	"github.com/ondrift/cloud/cli/common"
)

// driftfileName is the canonical filename. Per the spec, the CLI
// looks for `./Driftfile` and nowhere else.
const driftfileName = "Driftfile"

// preflightManifest is everything that can refuse a file before the network is
// asked, returned with the build it read.
func preflightManifest(m *Manifest) ([]atomic_cmd.Backend, error, error) {
	// Route collisions, before the plan and its questions, so a path clash fails
	// at once.
	if err := checkRouteCollisions(m); err != nil {
		return nil, nil, err
	}

	// Two sites landing on one slug overwrite each other in the slice's layout,
	// and the survivor is whichever uploaded last.
	if _, err := canvasSites(m); err != nil {
		return nil, nil, err
	}

	// The build, whose failure is the caller's to report: the plan surfaces a
	// missing handler or a mixed-language backend with the message built for it. A
	// Worker written in anything but Go, and a concurrency the Function cannot
	// have, ARE: BuildBackends refuses each before anything is built, and that
	// refusal is the message.
	els, berr := atomic_cmd.BuildBackends(AtomicSpecs(m))
	if errors.Is(berr, atomic_cmd.ErrWorkerLanguage) || errors.Is(berr, atomic_cmd.ErrConcurrency) {
		return nil, nil, berr
	}

	// The `edge` keys: one this CLI cannot apply refuses the file here, before
	// anything reaches the slice, rather than after the rest of it is live.
	for _, preflight := range []func(*Manifest) error{
		preflightEdgeSiteAuth,
		preflightEdgeLinks,
		preflightEdgeAllow,
		preflightEdgeHosts,
		preflightClientChannels,
	} {
		if err := preflight(m); err != nil {
			return nil, nil, err
		}
	}
	return els, berr, nil
}

// runHooks runs one Driftfile lifecycle phase: each command in order, via the
// shell, from the project root, streaming output. A non-zero exit aborts with
// the failing command surfaced. An empty list is a no-op. Commands are the
// user's own (same trust as a Makefile or package.json script) and run on the
// user's machine, not in a slice — the one-subprocess sandbox rule is a slice
// runtime constraint and does not apply here.
func runHooks(phase string, cmds []string, dir string) error {
	if len(cmds) == 0 {
		return nil
	}
	fmt.Printf("\n  %s %s\n", common.Hint("hooks ·"), phase)
	for _, c := range cmds {
		fmt.Printf("    %s %s\n", common.Hint("$"), c)
		h := exec.Command("sh", "-c", c) // #nosec G204 — the user's own Driftfile, run on the user's machine
		h.Dir = dir
		h.Stdout = os.Stdout
		h.Stderr = os.Stderr
		h.Stdin = os.Stdin
		if err := h.Run(); err != nil {
			return fmt.Errorf("%s hook failed (%s): %w", phase, c, err)
		}
	}
	return nil
}

// ─── Atomic ─────────────────────────────────────────────────────────

// checkRouteCollisions rejects a manifest in which two functions share a deploy
// identity. Two entries with the same name would shadow each other on the
// slice: the last one deployed wins, and the survivor answers for both. It is
// surfaced here, up front and offline, instead of becoming a quiet mis-route in
// production.
//
// It reads the manifest and nothing else, so it costs no filesystem access and
// runs before anything is built.
func checkRouteCollisions(m *Manifest) error {
	return atomic_cmd.CheckCollisions(AtomicSpecs(m))
}

// flowSpecs is the Functions of specs that a flow file serves, in the order of
// their booking keys. They are shipped after the code: a flow has no build.
func flowSpecs(specs []atomic_cmd.FunctionSpec) []atomic_cmd.FunctionSpec {
	var flows []atomic_cmd.FunctionSpec
	for _, s := range specs {
		if s.IsFlow() {
			flows = append(flows, s)
		}
	}
	sort.Slice(flows, func(i, j int) bool { return flows[i].Name < flows[j].Name })
	return flows
}

// ─── Canvas ─────────────────────────────────────────────────────────

// leftOutNote says what an upload left out of a site's folder: the entries whose
// names start with a dot (.env, .git, .vscode), which are not part of a site and
// are not sent. .well-known is not one of them.
func leftOutNote(names []string) string {
	const shown = 4
	more := ""
	list := names
	if len(list) > shown {
		more = fmt.Sprintf(" and %d more", len(list)-shown)
		list = list[:shown]
	}
	what := "entries"
	if len(names) == 1 {
		what = "entry"
	}
	return fmt.Sprintf("left out %d hidden %s (a name that starts with a dot is not part of a site, except .well-known): %s%s",
		len(names), what, strings.Join(list, ", "), more)
}

// canvasSite is one resolved `canvas.sites[]` entry — the directory as the
// document writes it, where it mounts, and the slug the slice stores it under.
type canvasSite struct {
	Dir   string
	Route string
	Slug  string
}

// siteMount reads where one `canvas.sites[]` entry mounts, and the slug the
// slice stores it under: its `path`, which the compiler writes for every `site`
// block not at the root.
//
// An entry with no `path` mounts at the root, which is `site "/"`. An entry
// naming one and leaving it empty is refused, because a mount path nobody can
// read is how every site on a project ends up sharing one slug.
func siteMount(s Node) (route, slug string, err error) {
	// An entry with NO mount key at all is the root, and that is the common case.
	if !s.Has("path") {
		return "/", "default", nil
	}

	route, err = common.CanonicalRoute(s.Str("path"))
	if err != nil {
		return "", "", fmt.Errorf("canvas site %q: path: %w", s.Str("dir"), err)
	}
	slug, err = common.SlugifyRoute(route)
	if err != nil {
		return "", "", fmt.Errorf("canvas site %q: path: %w", s.Str("dir"), err)
	}
	return route, slug, nil
}

// canvasSites resolves every declared site, and refuses a document in which two
// of them land on one slug. Two sites sharing a slug overwrite each other in
// the slice's layout, so the refusal has to come before the first upload rather
// than after the site it replaced is already gone.
func canvasSites(m *Manifest) ([]canvasSite, error) {
	entries := m.Slice().Entries("dir", "canvas", "sites")
	out := make([]canvasSite, 0, len(entries))
	bySlug := map[string][]string{}

	for _, s := range entries {
		route, slug, err := siteMount(s)
		if err != nil {
			return nil, err
		}
		out = append(out, canvasSite{Dir: s.Str("dir"), Route: route, Slug: slug})
		bySlug[slug] = append(bySlug[slug], fmt.Sprintf("%s → %s", s.Str("dir"), route))
	}

	var collisions []string
	for slug, sites := range bySlug {
		if len(sites) > 1 {
			sort.Strings(sites)
			collisions = append(collisions,
				fmt.Sprintf("%q is served by %d sites: %s", slug, len(sites), strings.Join(sites, ", ")))
		}
	}
	if len(collisions) > 0 {
		sort.Strings(collisions)
		return nil, fmt.Errorf("canvas site collision — these sites share a slug and would "+
			"overwrite each other on the slice:\n  - %s", strings.Join(collisions, "\n  - "))
	}
	return out, nil
}

// ─── Seeds ──────────────────────────────────────────────────────────

// seedDoc is one record of a NoSQL seed file: the _id the platform replaces a
// document by, and the document as an apply writes it.
type seedDoc struct {
	ID string
	// Doc is the record with the collection it is written to.
	Doc map[string]any
}

// maxSeedIDBytes is the longest _id the platform replaces a document by. A write
// whose _id is longer, or is not a string, is added to the collection as a new
// document, so a seed carrying one would add a copy at every apply.
const maxSeedIDBytes = 255

// readNoSQLSeed reads the JSONL seed file of a collection when the Driftfile is
// parsed, so a seed the platform would refuse is refused here. Every record that
// cannot be loaded is reported with the file and the line it is on, and the
// records it could read come back beside the errors.
func readNoSQLSeed(collection, path string) ([]seedDoc, ParseErrors) {
	data, err := os.ReadFile(path) // #nosec G304 -- manifest-declared path
	if err != nil {
		return nil, ParseErrors{fmt.Sprintf("nosql %q seed: read %s: %v", collection, path, err)}
	}

	var docs []seedDoc
	var errs ParseErrors
	for i, ln := range strings.Split(string(data), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		at := fmt.Sprintf("nosql %q seed: %s:%d:", collection, path, i+1)
		var doc map[string]any
		if err := json.Unmarshal([]byte(ln), &doc); err != nil {
			errs = append(errs, fmt.Sprintf("%s invalid JSON: %v", at, err))
			continue
		}
		id, problem := seedID(doc)
		if problem != "" {
			errs = append(errs, at+" "+problem)
			continue
		}
		doc["collection"] = collection
		docs = append(docs, seedDoc{ID: id, Doc: doc})
	}
	return docs, errs
}

// seedID is the _id a record is replaced by, or what is wrong with it.
func seedID(doc map[string]any) (id, problem string) {
	raw, ok := doc["_id"]
	switch v := raw.(type) {
	case nil:
		if !ok {
			return "", "missing _id"
		}
		return "", "empty _id"
	case string:
		switch {
		case v == "":
			return "", "empty _id"
		case len(v) > maxSeedIDBytes:
			return "", fmt.Sprintf("_id is %d bytes: the platform replaces a document by its _id only up to %d bytes, "+
				"and adds a copy at every apply beyond that", len(v), maxSeedIDBytes)
		}
		return v, ""
	}
	return "", fmt.Sprintf("_id must be a string, not %s: the platform replaces a document by a string _id, "+
		"and adds a copy at every apply for any other", jsonKind(raw))
}

// jsonKind names what a decoded JSON value is, as a person says it.
func jsonKind(v any) string {
	switch v.(type) {
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return "that"
}

// ─── URL builder ────────────────────────────────────────────────────

func buildSiteURL() string {
	username := common.GetUsername()
	slice := common.GetActiveSlice()
	if username == "" || slice == "" {
		return ""
	}
	return common.SliceURL(username, slice)
}
