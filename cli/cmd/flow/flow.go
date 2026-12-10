// Package flow is `drift flow`: working on the flows of a project.
//
// A flow is a function built from steps, with no code: a JSON file, one step that
// starts it and the steps that follow. A backend declares it with a `flow` block
// beside its `function` blocks (`flow "POST /orders" { file = "flows/orders.flow.json" }`),
// and `drift apply` ships it like any other function. This package is what a person
// does with the file before and after: write one, check it, run it once, and read
// back what is deployed.
//
// It holds no knowledge of what the steps are. The shape of the file is the
// platform's format, which this machine caches (common/flowschema.go), and every
// other rule about a flow is the platform's, answered with the platform's words by
// the routes of common/flowapi.go.
package flow

import (
	"github.com/spf13/cobra"
)

// GetCmd returns the `drift flow` command group.
func GetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "flow",
		Short: "Work on flows: functions built from steps",
		Long: "A flow is a function built from steps instead of code: a file in flows/ that one step starts " +
			"and the steps after it carry out. A backend declares it in the Driftfile with a `flow` block " +
			"beside its `function` blocks, and `drift apply` ships it.\n\n" +
			"`drift flow new` writes one to start from, `drift flow check` checks a file, " +
			"`drift flow test` runs a flow once on the slice, and `drift flow show` reads back what is deployed.",
		Example: "  drift flow new orders --trigger http\n  drift flow check flows/orders.flow.json\n" +
			"  drift flow test orders --input order.json\n  drift flow show orders",
		GroupID: "services",
	}
	cmd.AddCommand(getNewCmd(), getCheckCmd(), getTestCmd(), getShowCmd())
	return cmd
}
