package flow

// show.go — `drift flow show`: the flow a function runs, read back from the platform.
//
// What is printed on standard output is the flow file and nothing else, so it can be
// redirected into a file; where it stands (its version, its revision, when it was
// deployed) is said on standard error.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
)

func getShowCmd() *cobra.Command {
	var method string
	var version int
	cmd := &cobra.Command{
		Use:   "show <function>",
		Short: "Print the flow a function runs, as the platform holds it",
		Long: "Reads the flow deployed for a function from the platform and prints it, as a JSON file on standard " +
			"output, so it can be redirected into flows/. Its version, its revision and when it was deployed are " +
			"said on standard error.\n\n" +
			"The function is its label (\"POST /orders\", \"QUEUE jobs\") or its name (orders), with --method when " +
			"a name is not enough. --version reads an earlier version of the flow, by the number the live one is " +
			"printed with.",
		Example: "  drift flow show orders\n  drift flow show \"POST /orders\" --version 2\n" +
			"  drift flow show orders > flows/orders.flow.json",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := parseTarget(args[0], method)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("version") && version < 1 {
				return fmt.Errorf("--version is a number from 1: the live version is the one printed without it")
			}
			return runShow(cmd.OutOrStdout(), cmd.ErrOrStderr(), t, version)
		},
	}
	cmd.Flags().StringVarP(&method, "method", "m", "", "The function's method, when its name is not enough")
	cmd.Flags().IntVar(&version, "version", 0, "An earlier version of the flow, by number (default: the live one)")
	return cmd
}

func runShow(out, info io.Writer, t target, version int) error {
	chosen, err := deployedTarget(t)
	if err != nil {
		return err
	}
	read, err := common.ReadFlowFromPlatform(chosen.name, chosen.method, 0)
	if err != nil {
		return err
	}
	if version > 0 && version != read.Version {
		if version > read.Version {
			return fmt.Errorf("%s has versions 1 to %d: there is no version %d", chosen.label(), read.Version, version)
		}
		// The platform counts deploys back from the live one, and the versions of a
		// flow are numbered from 1, so the version asked for is this many back. The
		// answer says which version it is, and is held to what was asked.
		read, err = common.ReadFlowFromPlatform(chosen.name, chosen.method, read.Version-version)
		if err != nil {
			return err
		}
		if read.Version != version {
			return fmt.Errorf("the platform holds no version %d of %s: the version %d back is version %d",
				version, chosen.label(), read.Position, read.Version)
		}
	}

	fmt.Fprintf(info, "%s: version %d%s, revision %s", chosen.label(), read.Version, positionWords(read.Position), read.Rev)
	if read.DeployedAt != "" {
		fmt.Fprintf(info, ", deployed %s", read.DeployedAt)
	}
	if read.Note != "" {
		fmt.Fprintf(info, ", %q", read.Note)
	}
	fmt.Fprintln(info)

	var pretty bytes.Buffer
	if err := json.Indent(&pretty, read.Flow, "", "  "); err != nil {
		return fmt.Errorf("the platform sent a flow that is not JSON: %w", err)
	}
	pretty.WriteByte('\n')
	_, err = out.Write(pretty.Bytes())
	return err
}

// positionWords says how far back a version is, for a version that is not live.
func positionWords(position int) string {
	if position == 0 {
		return " (live)"
	}
	return " (" + strconv.Itoa(position) + " back from the live one)"
}
