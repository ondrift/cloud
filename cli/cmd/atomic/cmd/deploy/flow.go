// flow.go — a flow function: what is shipped for it, how an unchanged one is
// recognised, and its deploy.
//
// A flow is an Atomic function whose program is a flow file, JSON that the
// platform's own runtime interprets. There is nothing to build: no source, no
// language, no dependencies. What is shipped is two small archives made from the
// one file, and the platform reads everything else about the function out of the
// file's trigger step.
//
//   - the SOURCE is a tar.gz holding exactly one entry, flow.json, the flow as the
//     person wrote it. The platform stores it and replays it for a redeploy and a
//     rollback, and a flow's revision there is the digest of these bytes, so the
//     file is never parsed and written out again;
//   - the USER SOURCE is the portable copy a snapshot keeps: a tar.gz holding
//     exactly one entry, the same bytes under the name the Driftfile gives the file,
//     flows/<name>.flow.json.
//
// The function is sent as a Node function with `kind: "flow"` and the file's own
// format. Its gate, reply shape and triggers are the platform's to derive, so none
// is sent beyond what the entry itself declares: its secrets, its variables, its
// schedule and its queue's tuning.
package atomic_cmd

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
)

// FlowKind is the deploy metadata `kind` of a function whose program is a flow.
const FlowKind = "flow"

// flowArtifactFile is the one entry of a flow's source archive.
const flowArtifactFile = "flow.json"

// flowLanguage is the language a flow's function is deployed as: the platform's
// runtime is Node, and the slice renders the entry point itself.
const flowLanguage = "node"

// writeFlowArchive packs a flow file as the one entry of a tar.gz named name, in a
// temporary file, and returns its path. The caller removes it. The same bytes make
// the same archive: nothing in it depends on the clock or the machine.
func writeFlowArchive(name string, raw []byte) (string, error) {
	f, err := os.CreateTemp("", "drift-flow-*.tar.gz")
	if err != nil {
		return "", fmt.Errorf("create flow archive: %w", err)
	}
	path := f.Name()
	fail := func(err error) (string, error) {
		f.Close()       // #nosec G104 -- the write already failed
		os.Remove(path) // #nosec G104 -- nothing worth keeping
		return "", fmt.Errorf("pack the flow: %w", err)
	}

	zw := gzip.NewWriter(f)
	tw := tar.NewWriter(zw)
	hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(raw)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return fail(err)
	}
	if _, err := tw.Write(raw); err != nil {
		return fail(err)
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	if err := zw.Close(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path) // #nosec G104
		return "", fmt.Errorf("pack the flow: %w", err)
	}
	return path, nil
}

// FlowDeployDigest is what is recorded against a deployed flow and what a later
// apply compares with to leave an unchanged one alone: the bytes of the file and
// everything the entry tells the operator. It is the digest of a function that is
// code (DeployDigest) in the one way a flow differs: the SDK's release is no input,
// because a flow runs the platform's runtime and never the SDK.
//
// ONE function computes it, called by the plan and by the deploy alike, so the two
// sides cannot disagree by a field.
func FlowDeployDigest(raw []byte, spec FunctionSpec) string {
	sum := sha256.Sum256(raw)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00flow\x00%s\x00%s\x00", digestVersion, hex.EncodeToString(sum[:]), DeclarationDigest(spec))
	return hex.EncodeToString(h.Sum(nil))
}

// flowFormatOf reads the `v` of a flow file: the format it is written in. A file
// that states none reads as 0, which is not sent, and the platform reads the format
// out of the file itself.
func flowFormatOf(raw []byte) int {
	var doc struct {
		V int `json:"v"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return 0
	}
	return doc.V
}

// DeployFlow ships one flow function: spec names it (its method and route, or its
// queue, its declaration and the flow file's name), and raw is the file as read
// from the project.
func DeployFlow(spec FunctionSpec, raw []byte) error {
	method, name := spec.Wire()

	source, err := writeFlowArchive(flowArtifactFile, raw)
	if err != nil {
		return err
	}
	defer os.Remove(source) // #nosec G104

	userSource, err := writeFlowArchive(spec.Flow, raw)
	if err != nil {
		return err
	}
	defer os.Remove(userSource) // #nosec G104

	return sendSourceToOperator(FuncArtifact{
		Name: name, Method: method, Language: flowLanguage,
		Kind: FlowKind, FlowFormat: flowFormatOf(raw),
		Secrets: spec.Secrets, Env: spec.Env,
		Triggers: triggersFor(BackendFunc{Spec: spec}), Digest: FlowDeployDigest(raw, spec),
		SourcePath: source, UserSourcePath: userSource,
	})
}
