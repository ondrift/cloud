package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"

	"github.com/spf13/cobra"
)

// The earlier versions of a site are the slice's: it keeps them when a site is
// published, and these commands list them, put one back and delete them.

// noVersions is what the platform answers to a change of versions on a slice
// that keeps none, said here for a slice whose list does not offer them.
const noVersions = "this slice keeps no earlier versions yet: try again later"

// version is one earlier version of a site. Version is its own number, which a
// publish does not move.
type version struct {
	Version     int    `json:"version"`
	PublishedAt string `json:"published_at"`
	Bytes       int64  `json:"bytes"`
	Files       int    `json:"files"`
}

// site is a served site. Versions holds the one live before this one first.
type site struct {
	Slug        string    `json:"slug"`
	Route       string    `json:"route"`
	PublishedAt string    `json:"published_at"`
	Bytes       int64     `json:"bytes"`
	Files       int       `json:"files"`
	Versions    []version `json:"versions"`
}

// sites is what the slice says of every site it serves.
type sites struct {
	KeepsVersions bool   `json:"keeps_versions"`
	LimitBytes    int64  `json:"limit_bytes"`
	KeptBytes     int64  `json:"kept_bytes"`
	Sites         []site `json:"sites"`
}

func fetchSites(op string) (*sites, error) {
	if _, err := common.RequireActiveSlice(); err != nil {
		return nil, err
	}
	resp, err := common.DoRequest(http.MethodGet, common.APIBaseURL+"/ops/canvas", nil)
	if err != nil {
		return nil, common.TransportError(op, err)
	}
	defer resp.Body.Close()
	body, err := common.CheckResponse(resp, op)
	if err != nil {
		return nil, err
	}
	var out sites
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("couldn't %s: the answer could not be read: %w", op, err)
	}
	return &out, nil
}

// routeOf is the path a person typed, as the slice writes a site's route.
func routeOf(path string) string {
	return "/" + strings.Trim(path, "/")
}

func (s *sites) at(route string) *site {
	for i := range s.Sites {
		if s.Sites[i].Route == route {
			return &s.Sites[i]
		}
	}
	return nil
}

func noSite(route string) error {
	return fmt.Errorf("there is no site at %s: run drift canvas history", route)
}

// noneKept says why a site has no earlier version: the sites alone fill the room
// the slice has for them, or none has been replaced.
func (s *sites) noneKept(route string) string {
	var live int64
	for _, one := range s.Sites {
		live += one.Bytes
	}
	if s.LimitBytes > 0 && live >= s.LimitBytes {
		return fmt.Sprintf("No earlier version is kept: the sites take %s of the slice's %s.",
			common.FormatBytes(live), common.FormatBytes(s.LimitBytes))
	}
	return fmt.Sprintf("No earlier version of the site at %s is kept.", route)
}

// when is a time of the platform's, as `drift atomic history` prints one.
func when(stamp string) string {
	if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
		return t.Format("2006-01-02 15:04:05")
	}
	return stamp
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func historyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "history [path]",
		Short: "Show the earlier versions of a site",
		Long: "Show the live version of the site at a path (/ when none is given) and the\n" +
			"earlier versions the slice keeps of it. The # of a version is what\n" +
			"`drift canvas rollback` takes: 1 is the one live before this one.",
		Example: "  drift canvas history\n  drift canvas history /blog",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			route := "/"
			if len(args) == 1 {
				route = routeOf(args[0])
			}
			all, err := fetchSites("list the versions of a site")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			held := all.at(route)
			if held == nil {
				if len(all.Sites) == 0 {
					return fmt.Errorf("there is no site at %s: this slice serves no site", route)
				}
				routes := make([]string, len(all.Sites))
				for i, one := range all.Sites {
					routes[i] = one.Route
				}
				return fmt.Errorf("there is no site at %s: this slice serves %s", route, strings.Join(routes, ", "))
			}
			if !all.KeepsVersions {
				fmt.Fprintln(out, "This slice keeps no earlier versions yet: try again later.")
				return nil
			}
			if len(held.Versions) == 0 {
				fmt.Fprintln(out, all.noneKept(route))
				return nil
			}

			fmt.Fprintf(out, "Versions of the site at %s (%d earlier):\n\n", common.Highlight(route), len(held.Versions))
			row := func(position string, files int, size int64, published string) {
				fmt.Fprintf(out, "%-4s  %-5d  %-9s  %s\n", position, files, common.FormatBytes(size), when(published))
			}
			fmt.Fprintf(out, "%-4s  %-5s  %-9s  %s\n", "#", "FILES", "SIZE", "PUBLISHED")
			row("live", held.Files, held.Bytes, held.PublishedAt)
			for i, v := range held.Versions {
				row(strconv.Itoa(i+1), v.Files, v.Bytes, v.PublishedAt)
			}
			room := ""
			if all.LimitBytes > 0 {
				room = " of the slice's " + common.FormatBytes(all.LimitBytes)
			}
			fmt.Fprintf(out, "\nEarlier versions of all sites take %s%s.\n", common.FormatBytes(all.KeptBytes), room)
			fmt.Fprintf(out, "Put one back:  drift canvas rollback %s <#>\n", route)
			return nil
		},
	}
}

func rollbackCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rollback <path> <#>",
		Short: "Put an earlier version of a site back (see drift canvas history)",
		Long: "Put an earlier version of the site at a path back. Every visitor gets it at\n" +
			"once, and the version live until then is kept. The files come back; the\n" +
			"site's headers stay as they are.\n\n" +
			"The Driftfile still says the folder is the site, so the next `drift apply`\n" +
			"publishes the folder again.",
		Example: "  drift canvas rollback / 1\n  drift canvas rollback /blog 2",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			route := routeOf(args[0])
			position, err := strconv.Atoi(args[1])
			if err != nil || position < 1 {
				return fmt.Errorf("position must be a positive integer (1 = the version live before this one)")
			}
			all, err := fetchSites("roll back")
			if err != nil {
				return err
			}
			held := all.at(route)
			switch {
			case held == nil:
				return noSite(route)
			case !all.KeepsVersions:
				return fmt.Errorf("%s", noVersions)
			case len(held.Versions) == 0:
				return fmt.Errorf("%s", all.noneKept(route))
			case position > len(held.Versions):
				return fmt.Errorf("position %d out of range (%d %s)",
					position, len(held.Versions), plural(len(held.Versions), "entry", "entries"))
			}

			payload, _ := json.Marshal(map[string]any{
				"site":    held.Slug,
				"version": held.Versions[position-1].Version,
			})
			s := common.StartSpinner("", fmt.Sprintf("Rolling back the site at %s to position %d...", route, position))
			resp, err := common.DoJSONRequest(http.MethodPost, common.APIBaseURL+"/ops/canvas/rollback", bytes.NewReader(payload))
			if err != nil {
				s.Stop()
				return common.TransportError("roll back", err)
			}
			defer resp.Body.Close()
			body, err := common.CheckResponse(resp, "roll back")
			s.Stop()
			if err != nil {
				return err
			}

			var result struct {
				PublishedAt string `json:"published_at"`
			}
			_ = json.Unmarshal(body, &result)
			fmt.Fprintf(cmd.OutOrStdout(), "The site at %s is back to the version published on %s.\n"+
				"The next drift apply publishes the folder again.\n", common.Highlight(route), when(result.PublishedAt))
			return nil
		},
	}
}

func forgetCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "forget <path>",
		Short: "Delete the earlier versions of a site",
		Long: "Delete every earlier version the slice keeps of the site at a path. None of\n" +
			"them can be put back afterwards, and a file that only they had is answered\n" +
			"no more. The live site stays.\n\n" +
			"To remove something for good, apply without it first, then run this.",
		Example: "  drift canvas forget /\n  drift canvas forget /blog --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			route := routeOf(args[0])
			all, err := fetchSites("delete the earlier versions")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			held := all.at(route)
			switch {
			case held == nil:
				return noSite(route)
			case !all.KeepsVersions:
				return fmt.Errorf("%s", noVersions)
			case len(held.Versions) == 0:
				fmt.Fprintln(out, all.noneKept(route))
				return nil
			}

			if !yes {
				n := len(held.Versions)
				fmt.Fprintf(out, "Delete %d earlier %s of the site at %s? %s cannot be put back. [y/N] ",
					n, plural(n, "version", "versions"), route, plural(n, "It", "They"))
				line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
					fmt.Fprintln(out, "Cancelled.")
					return nil
				}
			}

			resp, err := common.DoRequest(http.MethodDelete,
				common.APIBaseURL+"/ops/canvas/versions?site="+url.QueryEscape(held.Slug), nil)
			if err != nil {
				return common.TransportError("delete the earlier versions", err)
			}
			defer resp.Body.Close()
			body, err := common.CheckResponse(resp, "delete the earlier versions")
			if err != nil {
				return err
			}

			var result struct {
				Removed int   `json:"removed"`
				Bytes   int64 `json:"bytes"`
			}
			_ = json.Unmarshal(body, &result)
			fmt.Fprintf(out, "Deleted %d earlier %s of the site at %s, %s. Files only %s had are no longer answered.\n",
				result.Removed, plural(result.Removed, "version", "versions"), common.Highlight(route),
				common.FormatBytes(result.Bytes), plural(result.Removed, "it", "they"))
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "Delete without asking")
	return cmd
}
