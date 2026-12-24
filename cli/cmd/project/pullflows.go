package project

// pullflows.go: the flow files a pulled Driftfile names and the project lacks.
//
// A flow made in the Portal is in the slice's Driftfile, which names a file for
// it, and the flow itself is on the slice. Without that file the project could
// not be applied, so pull writes it from what the slice runs. A flow file the
// project has is the person's own and is never written.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/ondrift/cloud/cli/common"
	"github.com/zclconf/go-cty/cty"
)

// namedFlow is a flow a Driftfile declares, with the file it names for it.
type namedFlow struct {
	label, method, route, file string
}

// flowsNamed is each flow of a Driftfile whose label and file are written out. It
// reads the text and evaluates nothing, as the comparison of blocks does.
func flowsNamed(data []byte) []namedFlow {
	parsed, diags := hclsyntax.ParseConfig(data, driftfileName, hcl.InitialPos)
	if diags.HasErrors() {
		return nil
	}
	var out []namedFlow
	inner := func(body *hclsyntax.Body, typ string, each func(*hclsyntax.Block)) {
		for _, b := range body.Blocks {
			if b.Type == typ {
				each(b)
			}
		}
	}
	inner(parsed.Body.(*hclsyntax.Body), "atomic", func(atomic *hclsyntax.Block) {
		inner(atomic.Body, "backend", func(backend *hclsyntax.Block) {
			inner(backend.Body, "flow", func(b *hclsyntax.Block) {
				file := b.Body.Attributes["file"]
				if len(b.Labels) != 1 || file == nil {
					return
				}
				method, route, ok := strings.Cut(b.Labels[0], " ")
				v, diags := file.Expr.Value(nil)
				if !ok || diags.HasErrors() || v.IsNull() || !v.IsKnown() || v.Type() != cty.String {
					return
				}
				out = append(out, namedFlow{
					label: b.Labels[0], method: strings.ToLower(method),
					route: strings.TrimLeft(strings.TrimSpace(route), "/"), file: v.AsString(),
				})
			})
		})
	})
	return out
}

// writeMissingFlows writes each flow file data names that dir does not hold, from
// the flow the slice runs. A flow that cannot be read or written is said and stops
// nothing: the Driftfile is pulled all the same.
func writeMissingFlows(out io.Writer, dir string, data []byte) {
	for _, f := range flowsNamed(data) {
		if flowPathProblem(f.file) != "" {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(f.file))
		if _, err := os.Lstat(full); !os.IsNotExist(err) {
			continue
		}
		if err := writeFlow(full, f); err != nil {
			fmt.Fprintf(out, "  ! %s names %s, which is not in this project, and it could not be written: %v\n", driftfileName, f.file, err)
			continue
		}
		fmt.Fprintf(out, "  %s wrote %s, the flow %s as the slice runs it\n", common.Check(), f.file, f.label)
	}
}

// writeFlow writes the flow the slice runs for f to full, laid out as `drift flow
// show` lays one out. The folder is made where there is none, and one that is a
// link is not followed.
func writeFlow(full string, f namedFlow) error {
	read, err := common.ReadFlowFromPlatform(f.route, f.method, 0)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, read.Flow, "", "  "); err != nil {
		return fmt.Errorf("the platform sent a flow that is not JSON: %w", err)
	}
	pretty.WriteByte('\n')
	folder := filepath.Dir(full)
	if err := os.MkdirAll(folder, 0o755); err != nil { // #nosec G301 -- a folder of the person's project, as git makes one
		return err
	}
	if st, err := os.Lstat(folder); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder of this project", filepath.Base(folder))
	}
	return replaceFile(full, pretty.Bytes(), 0o644)
}
