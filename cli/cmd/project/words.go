package project

// words.go — the small pieces the messages of this package are put together from.

import (
	"sort"
	"strings"
)

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func pluralS(n int) string { return plural(n, "", "s") }

func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// firstLine is the first line of a message, for a note that has one line to give.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}
