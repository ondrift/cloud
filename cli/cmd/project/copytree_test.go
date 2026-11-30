package project

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// copyTree copies the directory src into dst, so a test works on a copy of a
// fixture rather than on the fixture itself.
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("fixture dir %s: %w", src, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("fixture path %s is not a directory", src)
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(path) // #nosec G304 -- a test fixture
		if err != nil {
			return err
		}
		defer in.Close() // #nosec G307
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.Create(target) // #nosec G304 -- a test's temporary directory
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close() // #nosec G104
			return err
		}
		return out.Close()
	})
}
