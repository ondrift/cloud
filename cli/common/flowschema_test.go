package common

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// flowPlatform is a platform that serves both formats and records what it was
// asked, so a test can say what a refresh did and did not send.
type flowPlatform struct {
	mu        sync.Mutex
	flowDoc   []byte
	flowCalls int
	// ifNoneMatch is the If-None-Match header of the last /flow/schema request.
	ifNoneMatch string
	// driftfileCalls counts /driftfile/schema requests.
	driftfileCalls int
}

func (p *flowPlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.URL.Path {
	case "/driftfile/schema":
		p.driftfileCalls++
		_, _ = w.Write([]byte(`{"version":"` + ImplementedDriftfileFormat + `","properties":{}}`))
	case "/flow/schema":
		p.flowCalls++
		p.ifNoneMatch = r.Header.Get("If-None-Match")
		if p.ifNoneMatch != "" && p.ifNoneMatch == flowSchemaETag(p.flowDoc) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("X-Flow-Format", "1")
		_, _ = w.Write(p.flowDoc)
	default:
		http.NotFound(w, r)
	}
}

const aFlowSchema = `{"$schema":"https://json-schema.org/draft/2020-12/schema","x-flow":{"format":1},"type":"object"}`

// withFlowPlatform points the CLI at a platform serving doc as its flow format, in
// an empty HOME, and lets the test make its own refresh.
func withFlowPlatform(t *testing.T, doc string) *flowPlatform {
	t.Helper()
	p := &flowPlatform{flowDoc: []byte(doc)}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	withAPIBase(t, srv.URL)
	return p
}

// The first contact with the platform of an invocation brings the flow format
// down beside the Driftfile's, and the machine keeps it.
func TestRefresh_BringsTheFlowFormatDownBesideTheDriftfilesAndKeepsIt(t *testing.T) {
	p := withFlowPlatform(t, aFlowSchema)

	if _, err := LocalFlowSchema(); err == nil {
		t.Fatal("the machine held a flow schema before any refresh")
	}
	RefreshDriftfileSchema()

	got, err := LocalFlowSchema()
	if err != nil {
		t.Fatalf("the refresh left no flow schema on the machine: %v", err)
	}
	if string(got) != aFlowSchema {
		t.Errorf("the machine holds %q, want what the platform served", got)
	}
	if n := FlowSchemaFormat(); n != 1 {
		t.Errorf("FlowSchemaFormat() = %d, want 1", n)
	}
	if p.flowCalls != 1 || p.driftfileCalls != 1 {
		t.Errorf("one refresh asked for the flow format %d times and the Driftfile's %d times, want once each", p.flowCalls, p.driftfileCalls)
	}
	path, _ := FlowSchemaPath()
	if filepath.Base(path) != "flow.schema.json" || filepath.Base(filepath.Dir(path)) != ".drift" {
		t.Errorf("the copy lives at %s, want ~/.drift/flow.schema.json", path)
	}
}

// A process refreshes once, however many requests it makes: the refresh is a side
// errand, and two of them in a command would be latency nobody asked for.
func TestRefresh_AsksForTheFlowFormatOncePerProcess(t *testing.T) {
	p := withFlowPlatform(t, aFlowSchema)

	RefreshDriftfileSchema()
	RefreshDriftfileSchema()
	RefreshDriftfileSchema()

	if p.flowCalls != 1 {
		t.Errorf("three refreshes asked for the flow format %d times, want once", p.flowCalls)
	}
}

// A machine that already holds the platform's copy asks for it by its ETag and is
// answered with nothing: the copy is kept, not rewritten.
func TestRefresh_AMachineHoldingTheCopyAsksByItsETagAndKeepsIt(t *testing.T) {
	p := withFlowPlatform(t, aFlowSchema)
	storeFlowSchema([]byte(aFlowSchema))
	path, _ := FlowSchemaPath()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	RefreshDriftfileSchema()

	if want := flowSchemaETag([]byte(aFlowSchema)); p.ifNoneMatch != want {
		t.Errorf("the refresh asked with If-None-Match %q, want %q", p.ifNoneMatch, want)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a copy the platform said was current was written again")
	}
}

// A copy the platform has moved past is replaced.
func TestRefresh_ACopyThePlatformHasMovedPastIsReplaced(t *testing.T) {
	p := withFlowPlatform(t, strings.Replace(aFlowSchema, `"type":"object"`, `"type":"object","title":"newer"`, 1))
	storeFlowSchema([]byte(aFlowSchema))

	RefreshDriftfileSchema()

	got, _ := LocalFlowSchema()
	if string(got) != string(p.flowDoc) {
		t.Errorf("the machine still holds %q after the platform served %q", got, p.flowDoc)
	}
}

// Whatever answers is not necessarily the platform. A page that states no flow
// format is not a flow schema, and replacing a good copy with it would turn
// "offline" into "corrupted".
func TestRefresh_APageThatIsNotAFlowSchemaIsNeverKept(t *testing.T) {
	withFlowPlatform(t, `<html>sign in to the network</html>`)

	RefreshDriftfileSchema()
	if _, err := LocalFlowSchema(); err == nil {
		t.Error("a page that is not a flow schema was kept as one")
	}

	// And a good copy survives it.
	ResetDriftfileSchemaRefresh()
	storeFlowSchema([]byte(aFlowSchema))
	RefreshDriftfileSchema()
	if got, _ := LocalFlowSchema(); string(got) != aFlowSchema {
		t.Errorf("a good copy was replaced by a page: %q", got)
	}
}

// A platform that predates flows serves nothing at that path. That is the
// platform's business and no failure of a command that asked for something else.
func TestRefresh_APlatformThatServesNoFlowFormatLeavesTheMachineWithNone(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	withAPIBase(t, srv.URL)

	RefreshDriftfileSchema()

	if _, err := LocalFlowSchema(); err == nil {
		t.Error("a machine whose platform serves no flow format holds one")
	}
	if n := FlowSchemaFormat(); n != 0 {
		t.Errorf("FlowSchemaFormat() = %d with no copy, want 0", n)
	}
}

// Offline, the copy on the machine is what a flow is checked against: nothing in
// reading it reaches the network.
func TestLocalFlowSchema_IsReadFromTheMachineAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeFlowSchema([]byte(aFlowSchema))
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	withAPIBase(t, down.URL)

	got, err := LocalFlowSchema()
	if err != nil || string(got) != aFlowSchema {
		t.Fatalf("LocalFlowSchema() = %q, %v; want the stored copy", got, err)
	}
}

// With HOME unset there is nowhere to keep a copy, and the answer says so rather
// than writing into the working directory.
func TestFlowSchemaPath_NeedsAHome(t *testing.T) {
	t.Setenv("HOME", "")
	if _, err := FlowSchemaPath(); err == nil {
		t.Error("a path was made with no HOME")
	}
}
