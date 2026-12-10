package project

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The egress refresh POST, and the header it has to carry.
//
// `/ops/atomic/egress/refresh` gates on `Content-Type: application/json` before
// it looks at anything else, and `common.DoRequest` sets no content type at all
// — so this POSTed with none and came back `415 Content-Type must be
// application/json` on every deploy whose egress block differed from the live
// one.
//
// It was invisible: applyEgress prints the error as a hint and returns nil, so
// `drift apply` reports `Done!` on the line underneath. Nothing failed,
// nothing retried, and the allowlist was simply never refreshed.

func TestRefreshEgress_DeclaresItsContentType(t *testing.T) {
	var contentType string
	hits := 0
	stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ops/atomic/egress/refresh" {
			hits++
			contentType = r.Header.Get("Content-Type")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})

	if err := refreshEgress("allowlist", []string{"api.stripe.com"}); err != nil {
		t.Fatalf("refreshEgress: %v", err)
	}
	if hits != 1 {
		t.Fatalf("the refresh endpoint was called %d times, want 1", hits)
	}
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q, want \"application/json\" — the route answers 415 without it", contentType)
	}
}

// THE DECLARATION IS IN THE BODY. This is the whole of what was missing: the
// operator read `config.atomic.egress` in eight places and nothing ever wrote
// it, so every slice rendered the open policy whatever its Driftfile said. A
// POST that carries no hosts is a refresh, not a declaration.
func TestRefreshEgress_SendsTheDeclaration(t *testing.T) {
	var body map[string]any
	stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ops/atomic/egress/refresh" {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})

	if err := refreshEgress("allowlist", []string{"api.stripe.com", "api.github.com"}); err != nil {
		t.Fatalf("refreshEgress: %v", err)
	}
	if body["mode"] != "allowlist" {
		t.Errorf("mode = %v, want allowlist — without it the operator re-resolves the old posture", body["mode"])
	}
	hosts, _ := body["hosts"].([]any)
	if len(hosts) != 2 || hosts[0] != "api.stripe.com" {
		t.Errorf("hosts = %v, want both declared entries", body["hosts"])
	}
}

// MODE IS SENT EVEN WHEN IT IS "open", and an empty host list is an empty
// ARRAY rather than a missing key.
//
// The operator tells an absent mode from "open" and treats only the absent one
// as "re-resolve what you hold". So a tenant REMOVING their allowlist sends
// `{"mode":"open","hosts":[]}`; omitting either would leave the old allowlist
// in force and the slice locked down after the manifest said it should not be.
func TestRefreshEgress_RemovingAnAllowlistSaysSoExplicitly(t *testing.T) {
	var raw string
	stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ops/atomic/egress/refresh" {
			b, _ := io.ReadAll(r.Body)
			raw = string(b)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})

	if err := refreshEgress("open", nil); err != nil {
		t.Fatalf("refreshEgress: %v", err)
	}
	if !strings.Contains(raw, `"mode":"open"`) {
		t.Errorf("body %q does not state open mode; the operator would keep the previous allowlist", raw)
	}
	if !strings.Contains(raw, `"hosts":[]`) {
		t.Errorf("body %q sends no host array; an absent one is not a cleared one", raw)
	}
}

// The declaration is read from `edge.egress`, the block a Driftfile writes it
// in. A reader of any other key would see an open slice for every file.
func TestDesiredEgress_ReadsEdgeEgress(t *testing.T) {
	m := &Manifest{slice: Node{"edge": map[string]any{"egress": map[string]any{
		"mode": "Allowlist", "hosts": []any{"api.stripe.com"},
	}}}}
	mode, hosts, declared := desiredEgress(m)
	if !declared || mode != "allowlist" || len(hosts) != 1 || hosts[0] != "api.stripe.com" {
		t.Errorf("desiredEgress = (%q, %v, %v), want (allowlist, [api.stripe.com], true)", mode, hosts, declared)
	}

	if _, _, declared := desiredEgress(&Manifest{slice: Node{}}); declared {
		t.Error("no edge.egress was read as a declaration; an absent key leaves the slice's egress as it is")
	}

	m = &Manifest{slice: Node{"edge": map[string]any{"egress": map[string]any{}}}}
	if mode, hosts, declared := desiredEgress(m); !declared || mode != "open" || len(hosts) != 0 {
		t.Errorf("edge.egress with no mode = (%q, %v, %v), want (open, [], true)", mode, hosts, declared)
	}
}

// A declared egress block that names hosts without a mode is an allowlist of
// exactly those hosts, not an open slice that ignores them, the way the
// platform reads the same file. A block with neither mode nor hosts is the
// default, open. A block that declares mode open stays open.
func TestDesiredEgress_HostsWithoutModeIsAnAllowlist(t *testing.T) {
	m := &Manifest{slice: Node{"edge": map[string]any{"egress": map[string]any{
		"hosts": []any{"api.stripe.com", "smtp.sendgrid.net:587"},
	}}}}
	if mode, hosts, declared := desiredEgress(m); !declared || mode != "allowlist" ||
		len(hosts) != 2 || hosts[0] != "api.stripe.com" || hosts[1] != "smtp.sendgrid.net:587" {
		t.Errorf("hosts without mode = (%q, %v, %v), want (allowlist, [api.stripe.com smtp.sendgrid.net:587], true)",
			mode, hosts, declared)
	}

	m = &Manifest{slice: Node{"edge": map[string]any{"egress": map[string]any{"mode": "open"}}}}
	if mode, hosts, declared := desiredEgress(m); !declared || mode != "open" || len(hosts) != 0 {
		t.Errorf("mode open = (%q, %v, %v), want (open, [], true)", mode, hosts, declared)
	}

	// A present but empty hosts list names no host, so it stays the default,
	// open: the merged reading counts the hosts, not the key's presence.
	m = &Manifest{slice: Node{"edge": map[string]any{"egress": map[string]any{
		"hosts": []any{},
	}}}}
	if mode, hosts, declared := desiredEgress(m); !declared || mode != "open" || len(hosts) != 0 {
		t.Errorf("edge.egress with an empty hosts list = (%q, %v, %v), want (open, [], true)", mode, hosts, declared)
	}
}

// The live side is unchanged by the reading of an omitted mode: a slice that
// reports no mode is an open slice.
func TestEgressInSync_LiveEmptyModeIsStillOpen(t *testing.T) {
	if !egressInSync("open", nil, liveEgressView{}) {
		t.Error("desired open against a live empty mode is not in sync; the live empty mode is open")
	}
	if egressInSync("allowlist", []string{"api.stripe.com"}, liveEgressView{}) {
		t.Error("an allowlist is in sync with a live empty mode; the live empty mode is open, so it never is")
	}
}

// openSliceStub is a slice that exists, is ready, and is open, so an apply that
// declares an allowlist is visible as a refresh carrying `"mode":"allowlist"`.
// It returns the refresh bodies.
func openSliceStub(t *testing.T) *[]string {
	t.Helper()
	var refreshes []string
	stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ops/slice":
			_, _ = w.Write([]byte(`{"name":"demo","tier":"custom","config":{}}`))
		case "/ops/slice/status":
			_, _ = w.Write([]byte(`{"ready":true}`))
		case "/ops/atomic/egress":
			_, _ = w.Write([]byte(`{"mode":"open","declared_hosts":[]}`))
		case "/ops/atomic/egress/refresh":
			b, _ := io.ReadAll(r.Body)
			refreshes = append(refreshes, string(b))
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	// After the stub, which gives the test a HOME of its own.
	withRealSchema(t)
	return &refreshes
}

// Through the real command: a Driftfile whose egress block names hosts without
// a mode is applied as an allowlist of those hosts, sent on the refresh.
func TestApply_HostsWithoutModeSendsTheAllowlist(t *testing.T) {
	refreshes := openSliceStub(t)
	applyIn(t, "slice \"demo\" {}\nedge {\n  egress {\n    hosts = [\"api.stripe.com\"]\n  }\n}\n")

	if err := applyAgreeingAtZero(t); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(*refreshes) != 1 || !strings.Contains((*refreshes)[0], `"mode":"allowlist"`) ||
		!strings.Contains((*refreshes)[0], "api.stripe.com") {
		t.Errorf("apply refreshed with %q, want one refresh sending the allowlist and its host", *refreshes)
	}
}

// `drift plan` shows the allowlist for a block that names hosts without a mode.
func TestPlan_HostsWithoutModeShowsTheAllowlist(t *testing.T) {
	planStubWith(t, fxevmLive, `[]`, map[string]string{
		"/ops/atomic/egress": `{"mode":"open","declared_hosts":[]}`,
	})
	out, err := planIn(t, func(s string) string {
		return strings.Replace(s, "edge {\n  site_auth {",
			"edge {\n  egress {\n    hosts = [\"api.stripe.com\"]\n  }\n  site_auth {", 1)
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !strings.Contains(out, "allowlist api.stripe.com") {
		t.Errorf("the plan does not show the allowlist for hosts without a mode:\n%s", out)
	}
}

// allowlistedSliceStub is a slice that exists, is ready, and holds an egress
// allowlist, so an apply that moves it back to open is visible as a refresh
// carrying `"mode":"open"`. It returns the recorder and the refresh bodies.
//
// The slice is a monthly one, so a monthly Driftfile is applied to it rather than
// refused as a move off the free slice.
func allowlistedSliceStub(t *testing.T) (*recorder, *[]string) {
	t.Helper()
	var refreshes []string
	rec := stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ops/slice":
			_, _ = w.Write([]byte(`{"name":"demo","tier":"custom","config":{}}`))
		case "/ops/slice/status":
			_, _ = w.Write([]byte(`{"ready":true}`))
		case "/ops/atomic/egress":
			_, _ = w.Write([]byte(`{"mode":"allowlist","declared_hosts":["api.stripe.com"]}`))
		case "/ops/atomic/egress/refresh":
			b, _ := io.ReadAll(r.Body)
			refreshes = append(refreshes, string(b))
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	// After the stub, which gives the test a HOME of its own.
	withRealSchema(t)
	return rec, &refreshes
}

// An absent `edge.egress` leaves the slice's egress as it is: the apply neither
// reads nor refreshes it. A file that does not mention egress must not move an
// allowlisted slice back to open.
func TestApplyEgress_AbsentLeavesTheLiveSettingAsItIs(t *testing.T) {
	for _, m := range []*Manifest{
		{slice: Node{"slice": "demo"}},
		edgeManifest(map[string]any{"rate_limit": "600/min"}),
	} {
		rec, refreshes := allowlistedSliceStub(t)
		if err := applyEgress(m); err != nil {
			t.Fatalf("applyEgress: %v", err)
		}
		if len(*refreshes) != 0 {
			t.Errorf("an absent edge.egress refreshed the slice's egress with %q", *refreshes)
		}
		if n := rec.count("GET /ops/atomic/egress"); n != 0 {
			t.Errorf("an absent edge.egress read the live egress %d time(s)", n)
		}
	}
}

// The same, through the real command: a Driftfile with no egress key, applied
// to an allowlisted slice, calls no egress route.
func TestApply_AbsentEgressCallsNoEgressRoute(t *testing.T) {
	rec, refreshes := allowlistedSliceStub(t)
	applyIn(t, "slice \"demo\" {}\nedge { rate_limit = \"600/min\" }\n")

	if err := applyAgreeingAtZero(t); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if rec.count("GET /ops/slice") == 0 {
		t.Fatal("the apply never reached the slice, so this proves nothing")
	}
	if len(*refreshes) != 0 {
		t.Errorf("an absent edge.egress refreshed the slice's egress with %q", *refreshes)
	}
	for _, hit := range rec.hits {
		if strings.Contains(hit, "/ops/atomic/egress") {
			t.Errorf("an absent edge.egress called %s", hit)
		}
	}
}

// A present `mode = "open"` is a declaration, and moves an allowlisted slice
// back to open; so is an egress block that states no mode at all.
func TestApply_ADeclaredOpenEgressStillSetsOpen(t *testing.T) {
	for _, body := range []string{
		"slice \"demo\" {}\nedge {\n  egress {\n    mode = \"open\"\n  }\n}\n",
		"slice \"demo\" {}\nedge {\n  egress {}\n}\n",
	} {
		_, refreshes := allowlistedSliceStub(t)
		applyIn(t, body)

		if err := applyAgreeingAtZero(t); err != nil {
			t.Fatalf("apply of %q: %v", body, err)
		}
		if len(*refreshes) != 1 || !strings.Contains((*refreshes)[0], `"mode":"open"`) {
			t.Errorf("apply of %q refreshed with %q, want one refresh to open", body, *refreshes)
		}
	}
}

// The same read through the real command: `egress { hosts = [...] }` with no
// mode moves an open slice to an allowlist of those hosts, as the platform
// reads the same file.
func TestApply_HostsWithoutModeRefreshesAnAllowlist(t *testing.T) {
	var refreshes []string
	rec := stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ops/slice":
			_, _ = w.Write([]byte(`{"name":"demo","tier":"custom","config":{}}`))
		case "/ops/slice/status":
			_, _ = w.Write([]byte(`{"ready":true}`))
		case "/ops/atomic/egress":
			_, _ = w.Write([]byte(`{"mode":"open","declared_hosts":[]}`))
		case "/ops/atomic/egress/refresh":
			b, _ := io.ReadAll(r.Body)
			refreshes = append(refreshes, string(b))
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	withRealSchema(t)
	applyIn(t, "slice \"demo\" {}\nedge {\n  egress {\n    hosts = [\"api.stripe.com\"]\n  }\n}\n")

	if err := applyAgreeingAtZero(t); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if rec.count("GET /ops/slice") == 0 {
		t.Fatal("the apply never reached the slice, so this proves nothing")
	}
	if len(refreshes) != 1 || !strings.Contains(refreshes[0], `"mode":"allowlist"`) {
		t.Errorf("apply refreshed with %q, want one refresh to allowlist", refreshes)
	}
}

// A non-2xx must reach the caller. applyEgress downgrades it to a hint either
// way, but a refresh that silently reports success would leave the CLI printing
// "egress allowlist declared" for a call the platform refused.
func TestRefreshEgress_ReportsARefusal(t *testing.T) {
	stubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ops/atomic/egress/refresh" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			_, _ = w.Write([]byte(`{"error":"Content-Type must be application/json"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})

	if err := refreshEgress("allowlist", []string{"api.stripe.com"}); err == nil {
		t.Error("a 415 was reported as success, so a refused refresh reads as an applied one")
	}
}
