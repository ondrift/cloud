package project

// pull.go: `drift file pull`, bringing the local Driftfile up to the slice's.
//
// The platform keeps each Driftfile an apply stored as a numbered version, with
// who applied it and when. Pull compares the local file with the newest version
// block by block (blockdiff.go), says who last changed each block that differs,
// and on a yes writes the newest version over the file, byte for byte.
//
// With the version the local file is based on (baseversion.go) it tells the
// person's own edits from what changed on the slice, and refuses to overwrite
// them. Without it every difference may be the person's own. An edit is only
// ever replaced on --discard-local or on an answer to a question that names it.
//
// Beside the Driftfile it writes the flow files that one names and the project
// lacks (pullflows.go). It changes no file that is there, and runs nothing.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const (
	versionRoute  = "/ops/slice/driftfile"
	versionsRoute = "/ops/slice/driftfile/versions"
	// wholeFile is the one block of a comparison in which a file does not parse.
	wholeFile = "the whole file"
)

type pullOptions struct {
	// env is the environment whose slice is pulled, or "" for the default one.
	env string
	// name is the --name flag.
	name      string
	variables []string
	yes       bool
	// discardLocal is the person agreeing that their own edits are replaced.
	discardLocal bool
	// ask is whether there is someone at a terminal to put a question to.
	ask bool
	in  io.Reader
	out io.Writer
}

func getPullCmd() *cobra.Command {
	o := pullOptions{}
	cmd := &cobra.Command{
		Use:   "pull [environment]",
		Short: "Bring the Driftfile up to the slice's newest version",
		Long: `Bring the Driftfile in this folder up to the slice's newest version: the file
the last successful apply stored, from this machine, a teammate's or the Portal.

Pull shows each block that differs, by the address 'drift plan' prints for it,
with who last changed it and when. It writes the file only when you say yes, or
with --yes, byte for byte as the platform holds it. It edits no other file and
runs no git. A flow file the Driftfile names and this project does not have, as
for a flow made in the Portal, is written from what the slice runs.

Pull records in ~/.drift which version the file is now based on, as a successful
'drift apply' does, and the next apply sends it. With it, pull knows your own
edits from what changed on the slice, and stops instead of overwriting them,
naming the blocks. When it is not known, anything that differs may be your own.
--discard-local agrees to replace your edits with the slice's version.

With no Driftfile in this folder, pull writes the slice's, and the slice is named
with --name or DRIFT_SLICE. An environment's name pulls that environment's slice.`,
		Example: "  drift file pull\n" +
			"  drift file pull staging\n" +
			"  drift file pull --name my-app\n" +
			"  drift file pull --yes --discard-local",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.env = args[0]
			}
			o.ask = term.IsTerminal(int(os.Stdin.Fd()))
			o.in, o.out = cmd.InOrStdin(), cmd.OutOrStdout()
			return runPull(o)
		},
	}
	cmd.Flags().StringVar(&o.name, "name", "", "The slice, when there is no Driftfile here to name it")
	cmd.Flags().BoolVar(&o.yes, "yes", false, "Write the file without asking")
	cmd.Flags().BoolVar(&o.discardLocal, "discard-local", false, "Agree that your own edits to the Driftfile are replaced by the slice's version")
	cmd.Flags().StringArrayVar(&o.variables, "var", nil, "Set a variable an environment reads: KEY=value (repeatable)")
	return cmd
}

// storedVersion is one version of a slice's Driftfile, as the list answers it.
type storedVersion struct {
	Version int       `json:"version"`
	Actor   string    `json:"actor"`
	At      time.Time `json:"at"`
}

func (v storedVersion) who() string {
	if v.Actor == "" {
		return fmt.Sprintf("version %d, %s", v.Version, v.At.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return fmt.Sprintf("version %d, %s, %s", v.Version, v.Actor, v.At.UTC().Format("2006-01-02 15:04 UTC"))
}

// versionStore reads a slice's versions, each file once.
type versionStore struct {
	slice   string
	current int
	// kept is every version the platform holds, newest first.
	kept  []storedVersion
	files map[int][]byte
}

func (s *versionStore) get(route string, query url.Values) ([]byte, error) {
	query.Set("name", s.slice)
	resp, err := common.DoRequest(http.MethodGet, common.APIBaseURL+route+"?"+query.Encode(), nil)
	if err != nil {
		return nil, common.TransportError("read the slice's Driftfile", err)
	}
	defer resp.Body.Close() // #nosec G307
	raw, err := common.CheckResponse(resp, "read the slice's Driftfile")
	var api *common.APIError
	if errors.As(err, &api) && api.NoSuchRoute() {
		return nil, errors.New("the platform does not keep Driftfile versions yet, so there is nothing to pull. " +
			"It has to be upgraded before this drift can pull from it")
	}
	return raw, err
}

func readVersions(sliceName string) (*versionStore, error) {
	s := &versionStore{slice: sliceName, files: map[int][]byte{}}
	raw, err := s.get(versionsRoute, url.Values{})
	if err != nil {
		return nil, err
	}
	var list struct {
		Current  int             `json:"current"`
		Versions []storedVersion `json:"versions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list.Current < 0 || (list.Current > 0 && len(list.Versions) == 0) {
		return nil, errors.New("read the slice's Driftfile: the platform sent a reply this CLI cannot read")
	}
	s.current, s.kept = list.Current, list.Versions
	return s, nil
}

// file is the file of a version, byte for byte.
func (s *versionStore) file(version int) ([]byte, error) {
	if data, ok := s.files[version]; ok {
		return data, nil
	}
	data, err := s.get(versionRoute, url.Values{"version": {fmt.Sprint(version)}})
	if err != nil {
		return nil, err
	}
	s.files[version] = data
	return data, nil
}

// base is the file of the version a record names, or nil when the slice does not
// hold that version with that content: the record is then of something else.
func (s *versionStore) base(rec baseVersion) ([]byte, error) {
	if !slices.ContainsFunc(s.kept, func(v storedVersion) bool { return v.Version == rec.Version }) {
		return nil, nil
	}
	data, err := s.file(rec.Version)
	if err != nil || fileHash(data) != rec.SHA256 {
		return nil, err
	}
	return data, nil
}

// lastChanged says, for each of the blocks names, the newest version after floor
// that changed it. It reads the versions from the newest back, and no further
// than it takes.
func (s *versionStore) lastChanged(names []string, floor int) (map[string]string, error) {
	said := map[string]string{}
	left := slices.Clone(names)
	var newer fileBlocks
	for i, v := range s.kept {
		if len(left) == 0 || v.Version < floor {
			break
		}
		data, err := s.file(v.Version)
		if err != nil {
			return nil, err
		}
		older, err := readBlocks(data)
		if err != nil {
			for _, name := range left {
				said[name] = fmt.Sprintf("changed after version %d", v.Version)
			}
			return said, nil
		}
		if i > 0 {
			by := s.kept[i-1]
			left = slices.DeleteFunc(left, func(name string) bool {
				if sameBlock(older, newer, name) {
					return false
				}
				said[name] = by.who()
				return true
			})
		}
		newer = older
	}
	if len(s.kept) == 0 || floor > s.kept[len(s.kept)-1].Version {
		return said, nil
	}
	// The oldest version kept was reached: what it holds has been so since.
	oldest := s.kept[len(s.kept)-1]
	for _, name := range left {
		switch _, held := newer[name]; {
		case held && oldest.Version == 1:
			said[name] = oldest.who()
		case held:
			said[name] = fmt.Sprintf("unchanged since at least version %d", oldest.Version)
		default:
			said[name] = "in no version of the slice"
		}
	}
	return said, nil
}

// localDriftfile is the Driftfile in the working directory: its content, and
// whether there is one.
type localDriftfile struct {
	path  string
	data  []byte
	found bool
}

func readLocalDriftfile() (localDriftfile, error) {
	path, err := filepath.Abs(driftfileName)
	if err != nil {
		return localDriftfile{}, fmt.Errorf("resolve manifest path: %w", err)
	}
	l := localDriftfile{path: path}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return l, nil
	} else if err != nil {
		return l, fmt.Errorf("read %s: %w", path, err)
	}
	if l.data, err = os.ReadFile(path); err != nil { // #nosec G304 -- the user's own manifest
		return l, fmt.Errorf("read %s: %w", path, err)
	}
	l.found = true
	return l, nil
}

// write puts data in the Driftfile, unless the file is no longer what was read.
// A link is followed only to a file inside the Driftfile's folder.
func (l localDriftfile) write(data []byte) error {
	now, err := readLocalDriftfile()
	if err != nil {
		return err
	}
	if now.found != l.found || !bytes.Equal(now.data, l.data) {
		return errors.New("nothing was written: the Driftfile changed while this was waiting. Run `drift file pull` again")
	}
	target, mode := l.path, os.FileMode(0o644)
	if l.found {
		dir, err := filepath.EvalSymlinks(filepath.Dir(l.path))
		if err != nil {
			return err
		}
		if target, err = filepath.EvalSymlinks(l.path); err != nil {
			return err
		}
		if rel, err := filepath.Rel(dir, target); err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("nothing was written: the Driftfile is a link to %s, outside its folder", target)
		}
		st, err := os.Stat(target)
		if err != nil {
			return err
		}
		mode = st.Mode().Perm()
	}
	if err := replaceFile(target, data, mode); err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	return nil
}

// pullSlice is the slice pull reads: the one the Driftfile names, as plan and
// apply take it, and with no Driftfile the one --name or DRIFT_SLICE names.
func pullSlice(o pullOptions, l localDriftfile) (string, error) {
	if !l.found {
		if o.env != "" {
			return "", fmt.Errorf("there is no Driftfile here to declare environment %q. Leave the environment out "+
				"and name its slice with --name <slice>", o.env)
		}
		if o.name != "" {
			return o.name, nil
		}
		if s := strings.TrimSpace(os.Getenv(common.SliceEnv)); s != "" {
			return s, nil
		}
		if above, err := FindDriftfileFor("."); err == nil {
			return "", fmt.Errorf("there is no Driftfile in this folder, and the project's is at %s: run `drift file pull` there", above)
		}
		return "", fmt.Errorf("there is no Driftfile here to name the slice: pass --name <slice>, or set %s", common.SliceEnv)
	}

	var name string
	if o.env == "" {
		label, err := sliceLabel(l.path, l.data)
		switch {
		case err == nil:
			name = label
		case o.name != "":
			return o.name, nil
		default:
			return "", fmt.Errorf("the Driftfile names no slice (%w). Name it with --name <slice>", err)
		}
	} else {
		sum, err := applyVariableSources(filepath.Dir(l.path), o.variables, true, o.env)
		if err != nil {
			return "", err
		}
		sum.reportTo(o.out)
		file, ev, err := readDriftfileEnv(l.path, l.data, o.env)
		if err != nil {
			return "", err
		}
		if len(file.Slice) != 1 {
			return "", errors.New("the Driftfile names no slice: it needs one slice block")
		}
		name = ev.env.sliceName(file.Slice[0].Name)
	}
	if o.name != "" && o.name != name {
		return "", fmt.Errorf("the Driftfile is for slice %q, not %q. Pull in a folder with no Driftfile to read another slice's", name, o.name)
	}
	return name, nil
}

// comparedBlocks reads the blocks of each file. When one of them does not parse,
// each file is one block, and the reason is returned.
func comparedBlocks(files ...[]byte) ([]fileBlocks, error) {
	out := make([]fileBlocks, len(files))
	for i, data := range files {
		blocks, err := readBlocks(data)
		if err != nil {
			for j, whole := range files {
				out[j] = fileBlocks{wholeFile: {string(whole), strings.TrimSuffix(string(whole), "\n")}}
			}
			return out, err
		}
		out[i] = blocks
	}
	return out, nil
}

// runPull is `drift file pull`.
func runPull(o pullOptions) error {
	local, err := readLocalDriftfile()
	if err != nil {
		return err
	}
	name, err := pullSlice(o, local)
	if err != nil {
		return err
	}
	if err := os.Setenv(common.SliceEnv, name); err != nil {
		return err
	}
	store, err := readVersions(name)
	if err != nil {
		return err
	}
	if store.current == 0 {
		return fmt.Errorf("slice %q has no Driftfile version yet, so there is nothing to pull. "+
			"The next successful `drift apply` stores the first", name)
	}
	newest, err := store.file(store.current)
	if err != nil {
		return err
	}
	latest := store.kept[0]
	record := func() {
		if err := writeBaseVersion(name, local.path, store.current, newest); err != nil {
			fmt.Fprintf(o.out, "  ! the version the Driftfile is based on could not be recorded: %v\n", err)
		}
	}
	done := func() error {
		if err := local.write(newest); err != nil {
			return err
		}
		record()
		fmt.Fprintf(o.out, "  %s wrote version %d to %s\n", common.Check(), store.current, driftfileName)
		writeMissingFlows(o.out, filepath.Dir(local.path), newest)
		return nil
	}

	if local.found && bytes.Equal(local.data, newest) {
		record()
		fmt.Fprintf(o.out, "  %s %s is version %d of slice %s already\n", common.Check(), driftfileName, store.current, name)
		writeMissingFlows(o.out, filepath.Dir(local.path), newest)
		return nil
	}
	if !local.found {
		fmt.Fprintf(o.out, "\n  slice %s: %s\n  There is no Driftfile in this folder.\n\n", name, latest.who())
		if err := o.agree(fmt.Sprintf("Write version %d to %s?", store.current, driftfileName), "--yes"); err != nil {
			return err
		}
		return done()
	}

	var base []byte
	var recorded baseVersion
	if rec, ok := readBaseVersion(name, local.path); ok && rec.Version <= store.current {
		if base, err = store.base(rec); err != nil {
			return err
		}
		recorded = rec
	}
	known := base != nil

	files := [][]byte{local.data, newest}
	if known {
		files = append(files, base)
	}
	blocks, parseErr := comparedBlocks(files...)
	mine, theirs := blocks[0], blocks[1]
	shown := diffBlocks(mine, theirs)

	// Of the blocks that differ, the ones the slice has as the base does are the
	// person's own edits; the rest were changed by a version.
	var changedThere []string
	for _, c := range shown {
		if !known || !sameBlock(blocks[2], theirs, c.Block) {
			changedThere = append(changedThere, c.Block)
		}
	}
	floor := 0
	if known {
		floor = recorded.Version
	}
	who, err := store.lastChanged(changedThere, floor)
	if err != nil {
		return err
	}

	fmt.Fprintf(o.out, "\n  slice %s: %s\n", name, latest.who())
	if known {
		fmt.Fprintf(o.out, "  Your Driftfile is based on version %d.\n\n", recorded.Version)
	} else {
		fmt.Fprintf(o.out, "  Which version your Driftfile is based on is not known.\n\n")
	}
	if parseErr != nil {
		fmt.Fprintf(o.out, "  ! a file does not parse, so the two are compared as whole files: %s\n\n", firstLine(parseErr.Error()))
	}
	printBlockChanges(o.out, shown, mine, theirs, who)
	if len(shown) == 0 {
		fmt.Fprintf(o.out, "  Only comments or layout differ from version %d.\n\n", store.current)
	}

	question := fmt.Sprintf("Write version %d to %s?", store.current, driftfileName)
	switch {
	case !known:
		question = fmt.Sprintf("Write version %d over your %s? Whatever differs that is your own edit is lost.",
			store.current, driftfileName)
		if !o.discardLocal {
			if o.ask && !o.yes {
				break // the question names what is lost
			}
			return fmt.Errorf("nothing was written: which version your Driftfile is based on is not known, so what "+
				"differs may be your own edits, and --yes alone does not replace them. Add --discard-local to replace "+
				"them with version %d", store.current)
		}
	case !bytes.Equal(local.data, base):
		own := diffBlocks(blocks[2], mine)
		if bytes.Equal(base, newest) && !o.discardLocal {
			record() // the newest version holds what the base did, so the file is based on it too
			fmt.Fprintf(o.out, "  Nothing to pull: the slice's Driftfile has not changed since version %d, and yours has\n"+
				"  edits that are not applied yet. `drift apply` applies them.\n\n", recorded.Version)
			return nil
		}
		var overlap, lost []string
		for _, c := range own {
			switch {
			case sameBlock(mine, theirs, c.Block): // the slice has the same edit
			case sameBlock(blocks[2], theirs, c.Block):
				lost = append(lost, c.Block)
			default:
				overlap = append(overlap, c.Block)
			}
		}
		question = fmt.Sprintf("Write version %d over your %s, losing %s?", store.current, driftfileName, ownEdits(overlap, lost))
		if o.discardLocal {
			break
		}
		if len(overlap) > 0 || len(lost) > 0 {
			return pullStops(store.current, recorded.Version, overlap, lost)
		}
		if !o.ask || o.yes {
			return fmt.Errorf("nothing was written: you changed comments or layout in your Driftfile since version %d, "+
				"and version %d would replace them. Add --discard-local to replace them", recorded.Version, store.current)
		}
	}
	flags := "--yes"
	if o.discardLocal {
		flags = "--yes --discard-local"
	}
	if err := o.agree(question, flags); err != nil {
		return err
	}
	return done()
}

// ownEdits names what of the person's own a write replaces.
func ownEdits(overlap, lost []string) string {
	all := append(append([]string{}, overlap...), lost...)
	if len(all) == 0 {
		return "the comments and layout you changed"
	}
	return "your edits to " + strings.Join(all, ", ")
}

// pullStops is why a pull does not overwrite the person's edits.
func pullStops(current, base int, overlap, lost []string) error {
	var b strings.Builder
	b.WriteString("nothing was written.")
	if len(overlap) > 0 {
		fmt.Fprintf(&b, "\n  You and the slice both changed these since version %d:\n    %s", base, strings.Join(overlap, "\n    "))
	}
	if len(lost) > 0 {
		fmt.Fprintf(&b, "\n  Writing version %d would lose your edits to these, and `drift file pull` does not merge them:\n    %s",
			current, strings.Join(lost, "\n    "))
	}
	b.WriteString("\n  --discard-local replaces your Driftfile with the slice's version; keep a copy of your edits first")
	return errors.New(b.String())
}

// agree is the person's yes to writing the file: --yes, or an answer at a
// terminal. flags are what answers it where there is nobody to ask.
func (o pullOptions) agree(question, flags string) error {
	if o.yes {
		return nil
	}
	if !o.ask {
		return fmt.Errorf("nothing was written: there is nobody to ask. Run it again with %s", flags)
	}
	fmt.Fprintf(o.out, "  %s [y/N] ", question)
	answer, _ := readLine(o.in)
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		return errors.New("nothing was written")
	}
	return nil
}

// printBlockChanges prints each block that differs, who last changed it, and its
// lines: - as the local file writes them, + as the slice's version does.
func printBlockChanges(out io.Writer, changes []blockChange, mine, theirs fileBlocks, who map[string]string) {
	marks := map[string]string{blockAdded: "+", blockRemoved: "-", blockChanged: "~"}
	width := 24
	for _, c := range changes {
		width = max(width, len(c.Block))
	}
	for _, c := range changes {
		said, ok := who[c.Block]
		if !ok {
			said = "your edit, not applied"
		}
		fmt.Fprintf(out, "  %s %-*s  %s\n", marks[c.Change], width, c.Block, said)
		lines := func(b fileBlocks) []string {
			if block, held := b[c.Block]; held {
				return splitLines(block.text + "\n")
			}
			return nil
		}
		for _, op := range diffLines(lines(mine), lines(theirs)) {
			fmt.Fprintf(out, "      %c %s\n", op.kind, strings.TrimSuffix(op.text, "\n"))
		}
	}
	if len(changes) > 0 {
		fmt.Fprintln(out)
	}
}
