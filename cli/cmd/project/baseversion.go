package project

// baseversion.go: which version of the slice's Driftfile a local Driftfile is
// based on.
//
// `drift file pull` and `drift apply` record it in ~/.drift, never in the
// project: the version, and the SHA-256 of the file as it was at that version.
// A record is of one Driftfile (its path) and one slice of one account of one
// platform. `drift apply` sends the version as base_version, and `drift file
// pull` reads that version to tell the person's own edits from what changed on
// the slice since.
//
// A record that is missing, cannot be read or is of another file says the base
// is not known, which is never an error.

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/ondrift/cloud/cli/common"
)

const baseVersionsFile = "driftfile-versions.json"

type baseVersion struct {
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
}

func baseVersionsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".drift", baseVersionsFile), nil
}

// baseVersionKey names the record of the Driftfile at path for a slice. The
// folder's links are resolved, so one file has one record however it is reached.
func baseVersionKey(sliceName, path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(dir, filepath.Base(path))
	}
	key, _ := json.Marshal([]string{common.APIBaseURL, common.GetUsername(), sliceName, path})
	return string(key)
}

func readBaseVersions() map[string]baseVersion {
	records := map[string]baseVersion{}
	path, err := baseVersionsPath()
	if err != nil {
		return records
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- the CLI's own file
	if err != nil || json.Unmarshal(raw, &records) != nil || records == nil {
		return map[string]baseVersion{}
	}
	return records
}

// readBaseVersion is the record of the Driftfile at path for a slice, and
// whether there is one.
func readBaseVersion(sliceName, path string) (baseVersion, bool) {
	rec, ok := readBaseVersions()[baseVersionKey(sliceName, path)]
	if !ok || rec.Version < 1 || rec.SHA256 == "" {
		return baseVersion{}, false
	}
	return rec, true
}

// writeBaseVersion records that the Driftfile at path is based on a version of
// the slice's Driftfile, whose file is data.
func writeBaseVersion(sliceName, path string, version int, data []byte) error {
	file, err := baseVersionsPath()
	if err != nil {
		return err
	}
	records := readBaseVersions()
	records[baseVersionKey(sliceName, path)] = baseVersion{Version: version, SHA256: fileHash(data)}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return replaceFile(file, append(raw, '\n'), 0o600)
}

// replaceFile writes data to a temporary file beside path and renames it over
// path, so path holds all of the old content or all of the new.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone once it is renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
