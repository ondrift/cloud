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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// FlowKind is the deploy metadata `kind` of a function whose program is a flow.
const FlowKind = "flow"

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
