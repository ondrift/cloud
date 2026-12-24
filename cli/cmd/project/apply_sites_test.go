package project

import (
	"testing"
)

// `drift apply` uploads a site only when the slice does not already hold it as
// the folder is: the slug, the route and the digest of the files all match. What
// it uploads carries the digest, so the next apply, and `drift plan`, can tell.

func TestLeftOutNote(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{[]string{".env"}, "left out 1 hidden entry (a name that starts with a dot is not part of a site, except .well-known): .env"},
		{[]string{".env", ".git"}, "left out 2 hidden entries (a name that starts with a dot is not part of a site, except .well-known): .env, .git"},
		{[]string{"a", "b", "c", "d", "e", "f"}, "left out 6 hidden entries (a name that starts with a dot is not part of a site, except .well-known): a, b, c, d and 2 more"},
	} {
		if got := leftOutNote(c.names); got != c.want {
			t.Errorf("leftOutNote(%v) = %q, want %q", c.names, got, c.want)
		}
	}
}
