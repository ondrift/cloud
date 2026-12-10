// flowschema.go — keeping this machine's copy of the flow format in step with the
// platform's.
//
// A flow is a function a person builds from steps, stored as a JSON file. The
// platform owns the shape of that file and serves it from
// https://api.ondrift.eu/flow/schema, exactly as it serves the Driftfile's, and
// this CLI keeps the same kind of copy of it and for the same reason: a format
// compiled into the binary would be a second definition that goes stale the moment
// the platform moves. So the copy arrives on the first contact with the platform of
// each invocation, with the Driftfile's (driftfile.go), is kept at
// ~/.drift/flow.schema.json, and is what a flow file is checked against offline.
//
// The two refreshes are one: RefreshDriftfileSchema runs both, once per process,
// so a test that marks the Driftfile's refresh done has marked this one too.
//
// # What differs from the Driftfile's
//
// The Driftfile's ETag is derived from its version. The flow format's is derived
// from the document's bytes, because a new kind of step changes the document and
// leaves the format number where it was, so the copy's own bytes say which ETag to
// ask for. A wrong guess costs one full download and nothing else.
package common

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// ImplementedFlowFormat is the flow format this binary writes: the `v` of a flow
// file `drift flow new` makes. The platform runs every format up to the one its
// schema states, so a file in this format runs on any platform that serves flows.
const ImplementedFlowFormat = 1

// FlowSchemaPath is where this machine's copy of the flow format lives, beside the
// Driftfile's.
func FlowSchemaPath() (string, error) {
	home := os.Getenv("HOME")
	if home == "" {
		return "", errors.New("HOME is not set, so there is nowhere to keep the flow schema")
	}
	return filepath.Join(home, ".drift", "flow.schema.json"), nil
}

// LocalFlowSchema returns this machine's copy of the flow format, or an error when
// it has none.
func LocalFlowSchema() ([]byte, error) {
	p, err := FlowSchemaPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p) // #nosec G304 — a path this process wrote, under the user's own home
	if err != nil {
		return nil, fmt.Errorf("no flow schema on this machine yet")
	}
	return raw, nil
}

// FlowSchemaFormat reports the highest flow format the copy on this machine says
// the platform runs, or 0 when the machine holds none.
func FlowSchemaFormat() int {
	raw, err := LocalFlowSchema()
	if err != nil {
		return 0
	}
	return flowFormatOf(raw)
}

// flowFormatOf reads `x-flow.format` out of a flow schema document: the highest `v`
// the platform runs. A document that states none is not a flow schema, which is
// what lets a refresh refuse whatever a captive portal answered.
func flowFormatOf(raw []byte) int {
	var doc struct {
		XFlow struct {
			Format int `json:"format"`
		} `json:"x-flow"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return 0
	}
	return doc.XFlow.Format
}

// flowSchemaETag is the ETag the platform serves a document under: a short hash of
// its bytes. Asking for it with the copy already held is what turns a refresh into
// one empty 304.
func flowSchemaETag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return `"flow-` + hex.EncodeToString(sum[:])[:16] + `"`
}

// refreshFlowSchema brings the local copy up to date, best-effort and silent, as
// refreshDriftfileSchema does: it runs beside whatever the user asked for and is
// never the reason a command fails.
func refreshFlowSchema() {
	req, err := http.NewRequest(http.MethodGet, APIBaseURL+"/flow/schema", nil)
	if err != nil {
		return
	}
	if held, herr := LocalFlowSchema(); herr == nil && flowFormatOf(held) > 0 {
		req.Header.Set("If-None-Match", flowSchemaETag(held))
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return
	}
	// Only a document that states a format replaces the copy: a captive portal's
	// page must not turn "offline" into "corrupted".
	if flowFormatOf(raw) < 1 {
		return
	}
	storeFlowSchema(raw)
}

func storeFlowSchema(raw []byte) {
	p, err := FlowSchemaPath()
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	// Write then rename, so an interrupted command never leaves half a schema.
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, p)
}
