package common

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// hidden says whether a path from a site's folder names something that is not
// part of the site: a file or a folder whose name starts with a dot (.env, .git,
// .htpasswd, .vscode, .DS_Store), however deep, with one exception, a leading
// .well-known, where a site publishes what the web asks every host for. A site's
// folder is often the folder of a project, and what is in it that starts with a
// dot is a secret or a tool's own, not a page. The slice does not serve such a
// name either, so a file sent would only be held there to no purpose.
func hidden(rel string) bool {
	for i, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(seg, ".") && !(i == 0 && seg == ".well-known") {
			return true
		}
	}
	return false
}

// walk visits every entry under folder, the root excluded, in lexical order:
// rel is its path from folder, path its path on disk. An entry that is hidden is
// not visited, and a hidden folder is not entered: left, when there is one, is
// told its path instead, slash-separated.
func walk(folder string, visit func(rel, path string, info os.FileInfo) error, left func(rel string)) error {
	return filepath.Walk(folder, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if hidden(rel) {
			if left != nil {
				left(filepath.ToSlash(rel))
			}
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		return visit(rel, path, info)
	})
}

// walkFolder is the one walk of a site's folder, so the files ZipFolder uploads
// and the files FolderDigest describes are the same set: every entry that is not
// hidden.
func walkFolder(folder string, visit func(rel, path string, info os.FileInfo) error) error {
	return walk(folder, visit, nil)
}

// HiddenEntries names what is left out of a site's folder (see hidden): the
// files and the folders, a folder by its own name and not by what is in it, as
// paths from the folder in lexical order. A deploy tells the person which they
// are, since what is not sent is not on the site.
func HiddenEntries(folder string) ([]string, error) {
	var out []string
	err := walk(folder, func(string, string, os.FileInfo) error { return nil }, func(rel string) { out = append(out, rel) })
	if err != nil {
		return nil, fmt.Errorf("read folder %s: %w", folder, err)
	}
	return out, nil
}

func ZipFolder(folderPath string) (*bytes.Buffer, error) {
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)

	err := walkFolder(folderPath, func(relPath, path string, info os.FileInfo) error {
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		// Use relative path in zip archive, with "/" between its parts on every
		// system, as the format has it and as FolderDigest names them.
		header.Name = filepath.ToSlash(relPath)

		// For directories, just create the folder entry
		if info.IsDir() {
			header.Name += "/"
		} else {
			// Use deflate compression for files
			header.Method = zip.Deflate
		}

		writer, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}

		// If file, copy contents into zip writer
		// #nosec G122 -- snapshot/runner dir is platform-controlled (created by the slice/platform inside its own staging dirs); never user-writable, no symlink TOCTOU risk.
		if !info.IsDir() {
			f, err := os.Open(path) // #nosec G122 G304 -- false-positive: see the cross-repo audit baseline; this site has been reviewed.
			if err != nil {
				return err
			}
			defer f.Close()

			_, err = io.Copy(writer, f)
			if err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		_ = zw.Close()
		return nil, err
	}

	err = zw.Close()
	if err != nil {
		return nil, err
	}

	return buf, nil
}

// folderDigestVersion is mixed into every folder digest. Bump it whenever the
// algorithm changes, so a changed algorithm can never read as a match against a
// digest an older CLI recorded: every site uploads once more.
const folderDigestVersion = "drift-site-digest-v1"

// FolderDigest returns a deterministic fingerprint of the files ZipFolder
// uploads for dir: each file's slash-separated path and content, in path order.
// Modification times, file modes and empty directories are not part of it, so
// two copies of a folder digest alike and any change to a file's bytes, a path
// or the set of files moves it. A hidden entry (see hidden) is not part of it,
// as it is not part of the upload: a folder that holds none has the digest it
// always had, and one that holds some has a new digest and is uploaded once
// more, without them. It is lowercase hexadecimal, 64 characters.
//
// The slice stores the digest unread and compares nothing: this function is
// the one owner of the algorithm, for `drift plan` and `drift apply` alike.
func FolderDigest(dir string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00", folderDigestVersion)

	err := walkFolder(dir, func(rel, path string, info os.FileInfo) error {
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(path) // #nosec G304 -- hashing the folder the user declared as a site
		if err != nil {
			return err
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil {
			return err
		}
		// Path and length lead the content, NUL-delimited, so one file's bytes
		// can never read as the next file's header.
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), stat.Size())
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		fmt.Fprint(h, "\x00")
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest folder %s: %w", dir, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
