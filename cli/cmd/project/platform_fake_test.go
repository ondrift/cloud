package project

// The platform's plan and apply routes, stood in for.
//
// The fake makes a plan the way the platform does from what a stub serves: it
// compiles the Driftfile in the working directory and compares it with the reads
// the test's handler answers. So a test says what the slice holds, and asserts
// what `drift plan` prints of the answer.

import (
	"errors"
	"io"
	"os"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
)

// The tests build nothing: each function's built code is the few bytes of its
// name.
func init() {
	buildBackend = func(el atomic_cmd.Backend, _ string, keep atomic_cmd.SlotSink) error {
		for _, f := range el.Funcs {
			method, name := f.Spec.Wire()
			file, err := os.CreateTemp("", "built-*")
			if err != nil {
				return err
			}
			_, werr := io.WriteString(file, "built "+f.Spec.Name)
			if err := errors.Join(werr, file.Close()); err != nil {
				return err
			}
			err = keep(atomic_cmd.FuncArtifact{Name: name, Method: method, Language: el.Lang, SourcePath: file.Name()})
			_ = os.Remove(file.Name())
			if err != nil {
				return err
			}
		}
		return nil
	}
}
