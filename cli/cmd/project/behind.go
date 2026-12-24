package project

// behind.go: a Driftfile based on an older version than the slice's.
//
// A plan and an apply send the version the local file is based on
// (baseversion.go). Where the slice is ahead, the platform's plan says what
// changed since and who changed it, and it refuses an apply that does not say to
// go ahead: the file would undo those changes. `drift file pull` brings the file
// up to date, and --force applies it over them.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"
)

// sliceBehind is what the platform says of a base that is behind the slice's
// current version.
type sliceBehind struct {
	Base    int `json:"base"`
	Current int `json:"current"`
	// ComparedFrom is the oldest version kept, where the base is not kept and what
	// changed right after it cannot be told.
	ComparedFrom int `json:"compared_from"`
	Changes      []struct {
		Address string `json:"address"`
		Change  string `json:"change"`
		Version int    `json:"version"`
		// Actor is "" where this session may not see who applied a version.
		Actor string    `json:"actor"`
		At    time.Time `json:"at"`
	} `json:"changes"`
	// Unreadable is each version that is not a Driftfile the platform can read.
	// With one, Changes is empty.
	Unreadable []int `json:"unreadable"`
}

// lines is what the slice has that the local file is not based on, a line for
// each block.
func (b *sliceBehind) lines() []string {
	var out []string
	if b.ComparedFrom > 0 {
		out = append(out, fmt.Sprintf("version %d is not kept, so these are the changes since version %d", b.Base, b.ComparedFrom))
	}
	if len(b.Unreadable) > 0 {
		return append(out, fmt.Sprintf("which blocks changed cannot be told: version %s cannot be read as a Driftfile",
			strings.Trim(strings.ReplaceAll(fmt.Sprint(b.Unreadable), " ", ", "), "[]")))
	}
	width := 0
	for _, c := range b.Changes {
		width = max(width, len(c.Address))
	}
	for _, c := range b.Changes {
		out = append(out, fmt.Sprintf("%-*s  %s, %s", width, c.Address, c.Change,
			storedVersion{Version: c.Version, Actor: c.Actor, At: c.At}.who()))
	}
	if len(b.Changes) == 0 {
		out = append(out, "only comments or layout differ")
	}
	return out
}

// refusal is why a file that is behind is not applied.
func (b *sliceBehind) refusal() error {
	return fmt.Errorf("nothing was applied: the slice's Driftfile is at version %d, and yours is based on version %d. "+
		"Applying it would undo what changed since:\n    %s\n"+
		"  Run `drift file pull` to bring your file up to date, or `drift apply --force` to apply it over these changes",
		b.Current, b.Base, strings.Join(b.lines(), "\n    "))
}

// behindOf is the refusal of an apply whose file is behind, or nil for any other
// error: the slice can move on between the plan and the apply.
func behindOf(err error) error {
	var api *common.APIError
	if !errors.As(err, &api) || api.Status != http.StatusConflict {
		return nil
	}
	var said struct {
		Behind *sliceBehind `json:"behind"`
	}
	if json.Unmarshal([]byte(api.Raw), &said) != nil || said.Behind == nil {
		return nil
	}
	return said.Behind.refusal()
}
