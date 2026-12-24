// link.go — `drift slice link list`.
//
// Slice-to-slice linking: grant the ACTIVE slice permission to call another of
// your slices (e.g. an app slice → your own observability slice). The operator
// records the link on both ends and re-renders both: the caller reaches the
// target through its slice runtime, over an in-cluster path, and a function
// sees only a local URL for it. Nothing about the link widens the caller's
// egress to the public internet.
//
// A link carries no identity the target can trust. The X-Drift-Slice header a
// linked call arrives with is asserted by the caller, so the target
// authenticates a linked call exactly as it would any other.
//
// Same-user only (the target must be a slice you own). This widens to
// "same Drift Team" when Teams land — the CLI surface won't change.
//
// `links` in the Driftfile's edge block is the only way to change them: `drift
// apply` adds the links it names and removes the ones it does not. `drift slice
// link list` shows what is live.
package slice

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

// Link is one link as the platform reports it.
type Link struct {
	Target     string `json:"target"`
	TargetHost string `json:"target_host"`
	CreatedAt  string `json:"created_at,omitempty"`
}

// sliceHeaders names the slice a link call acts on. Empty leaves it to the
// active slice, which every request carries by default.
func sliceHeaders(sliceName string, extra map[string]string) map[string]string {
	h := map[string]string{}
	for k, v := range extra {
		h[k] = v
	}
	if sliceName != "" {
		h["X-Slice"] = sliceName
	}
	return h
}

// ListLinks returns the slices sliceName is linked to. A reply that cannot be
// read is an error rather than an empty list, which would say there are none.
func ListLinks(sliceName string) ([]Link, error) {
	resp, err := common.DoRequestWithHeaders(http.MethodGet,
		common.APIBaseURL+"/ops/slice/link", nil, sliceHeaders(sliceName, nil))
	if err != nil {
		return nil, common.TransportError("list links", err)
	}
	defer resp.Body.Close()
	respBody, err := common.CheckResponse(resp, "list links")
	if err != nil {
		return nil, err
	}
	var links []Link
	if err := json.Unmarshal(respBody, &links); err != nil {
		return nil, fmt.Errorf("Couldn't list links: the platform sent a reply we couldn't read") //nolint:staticcheck // ST1005: user-facing copy.
	}
	return links, nil
}

func getLinkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "link",
		Short: "Link the active slice to another of your slices so it can call it",
		Long: "Grant the active slice permission to reach another slice you own " +
			"(e.g. an app → your own observability slice). The call travels " +
			"in-cluster through the slice runtime; it never crosses the public " +
			"internet, and everything else stays subject to your egress posture.\n\n" +
			"Links are declared as `links` in its edge block: `drift apply` " +
			"adds the links it names and removes the ones it does not. `list` shows " +
			"what is live.",
		Example: "  drift slice link list",
	}
	cmd.AddCommand(getLinkListCmd())
	return cmd
}

func getLinkListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the slices the active slice is linked to",
		RunE: func(cmd *cobra.Command, args []string) error {
			active, err := common.RequireActiveSlice()
			if err != nil {
				return err
			}
			links, err := ListLinks(active)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(links) == 0 {
				fmt.Fprintln(out, "This slice isn't linked to any other slice.")
				return nil
			}
			fmt.Fprintf(out, "%-30s  %s\n", "TARGET", "HOST")
			for _, l := range links {
				fmt.Fprintf(out, "%-30s  %s\n", l.Target, l.TargetHost)
			}
			return nil
		},
	}
}
