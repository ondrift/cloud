package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

// GetCmd builds `drift canvas`: the earlier versions of a site. A site is declared
// in the Driftfile (`site "/" { dir = "..." }` inside `canvas`) and `drift apply`
// uploads its files, so anything else typed here, such as `drift canvas deploy
// <dir>`, is refused with what to type instead.
func GetCmd() *cobra.Command {
	group := &cobra.Command{
		Use:   "canvas",
		Short: "Manage your sites' earlier versions",
		Long: "A site is declared in the Driftfile and uploaded by `drift apply`. The slice keeps\n" +
			"earlier versions of it: these commands list them, put one back and delete them.",
		Example: "  drift canvas history\n  drift canvas rollback / 1\n  drift canvas forget /blog",
		GroupID: "services",
		// Any verb and any flag, so `drift canvas deploy ./dist --route /admin` is
		// answered with what replaced it and not with a complaint about --route.
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// No flag is parsed here, so help is asked for by hand.
			if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
				return cmd.Help()
			}
			return fmt.Errorf("`drift canvas` does not publish a site: it is declared in the Driftfile " +
				"(`canvas { site \"/\" { dir = \"./site\" } }`, a `path` for any mount but the root), " +
				"and `drift apply` uploads its files. `drift plan` shows what it would change")
		},
	}
	group.AddCommand(historyCmd(), rollbackCmd(), forgetCmd())
	return group
}
