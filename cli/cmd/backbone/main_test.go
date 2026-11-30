package backbone

import (
	"os"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// TestMain marks the CLI's schema refresh as done before any test runs. It runs
// on a process's first API contact, and the tests' stub APIs count the requests
// a command makes, so without this the test that happens to run first meets it
// and fails alone while passing in the package's full run.
func TestMain(m *testing.M) {
	common.ConsumeDriftfileSchemaRefresh()
	os.Exit(m.Run())
}
