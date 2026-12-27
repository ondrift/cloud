// unnamed.go — what the slice holds that this Driftfile does not name.
//
// A renamed `sql` block or a dropped `domain` block leaves the live resource in
// place, since no apply removes one, so without this it is invisible from the
// terminal that stopped naming it.
//
// THE PLAN'S LIST IS THE ONLY LIST. The platform joins what the slice holds (its
// domains, SQL databases and sites) to what the file declares, once. `drift plan`
// prints the databases and domains of it under "Held, not in the file", and `drift
// apply` closes with the same list through reportUnnamedResources, so the person
// sees it before the slice changes and after.
//
// IT REPORTS. It does not refuse and it does not delete: nothing records which
// project owns a resource, so two Driftfiles can legitimately share one slice,
// and an apply that cannot tell "not mine" from "deleted" must do neither.
package project

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/ondrift/cloud/cli/common"
)

// unnamedResources is what is live on the slice and unnamed by the manifest,
// one list per class, each sorted.
type unnamedResources struct {
	Databases   []string
	Domains     []string
	CanvasSites []string
}

func (u unnamedResources) empty() bool {
	return len(u.Databases) == 0 && len(u.Domains) == 0 && len(u.CanvasSites) == 0
}

// unnamedClass is one class of what the slice holds, with the command that
// removes one of it.
type unnamedClass struct {
	label string
	names []string
	// remove is the command that removes one name, or nil for a class no `drift`
	// verb removes one of. Canvas is the only one: the slice takes a keep list
	// rather than a name, and no command sends it. Saying so beats naming a
	// command that does not exist.
	remove func(string) string
	// inPlanLines is whether the plan's own lines say each of the class (a site
	// the file does not name is a "-" line), so its section leaves it out.
	inPlanLines bool
}

// classes is the three classes in the order they are reported.
func (u unnamedResources) classes() []unnamedClass {
	return []unnamedClass{
		{"sql database", u.Databases, func(n string) string { return "drift backbone sql drop " + n }, false},
		{"domain", u.Domains, func(n string) string { return "drift slice domain remove " + n }, false},
		{"canvas site", u.CanvasSites, nil, true},
	}
}

// printHeld prints the plan's section for the databases and domains the slice
// holds and the file does not name, each with the command that removes it. It
// prints nothing when there are none.
func (u unnamedResources) printHeld(out io.Writer) {
	type row struct{ what, remove string }
	var rows []row
	width := 0
	for _, c := range u.classes() {
		if c.inPlanLines {
			continue
		}
		for _, name := range c.names {
			r := row{c.label + " " + name, c.remove(name)}
			rows = append(rows, r)
			width = max(width, len(r.what))
		}
	}
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(out, "  Held, not in the file: apply removes none of these, because a slice can serve more than one project\n")
	for _, r := range rows {
		fmt.Fprintf(out, "    %s %-*s  remove it with: %s\n", markKept, width, r.what, r.remove)
	}
	fmt.Fprintln(out)
}

// liveCanvasSite is one entry of the slice's canvas registry. Digest is the
// common.FolderDigest the site was deployed with; it is empty when the platform
// does not list one (an older platform) or the site was deployed without one.
type liveCanvasSite struct {
	Slug   string `json:"slug"`
	Route  string `json:"route"`
	Digest string `json:"digest"`
}

func fetchLiveCanvasSites() ([]liveCanvasSite, error) {
	resp, err := common.DoRequest(http.MethodGet, common.APIBaseURL+"/ops/canvas", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := common.CheckResponse(resp, "list canvas sites")
	if err != nil {
		return nil, err
	}
	// The registry arrives wrapped: `deployed` answers "is there anything at
	// all", `sites` is the list. Decoding straight into a slice yields nothing
	// and no error, which is how the list read as absent for a long time.
	var out struct {
		Sites []liveCanvasSite `json:"sites"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out.Sites, nil
}

// reportUnnamedResources prints one section naming every live resource the
// manifest does not, with the command that removes each: the closing report of
// `drift apply`, from the plan's list.
//
// A class whose live set could not be read contributes nothing here. That is
// not a silent all-clear: the plan records the list as unread, and the plan
// `drift apply` prints first says so.
func reportUnnamedResources(u unnamedResources, out io.Writer) {
	if u.empty() {
		return
	}

	fmt.Fprintf(out, "\n  %s Live on this slice, and not named in this Driftfile:\n", common.Hint("·"))
	for _, c := range u.classes() {
		for _, name := range c.names {
			fmt.Fprintf(out, "      %s %s\n", c.label, name)
			if c.remove == nil {
				fmt.Fprintf(out, "        still served — no drift command removes a site\n")
				continue
			}
			fmt.Fprintf(out, "        remove it with: %s\n", c.remove(name))
		}
	}
	fmt.Fprintf(out, "    Nothing was removed: a slice can serve more than one project, and a\n"+
		"    deploy cannot tell a resource that is not yours from one you deleted.\n")
}
