package project

// siteheaders.go — the `headers` blocks of a `site`: the headers an owner sets on
// a site's pages, by path. Which there are and what each takes is the platform's
// decision, and it refuses the same things in the same words; they are refused
// here as well so that a file is judged before it is sent, at its line.

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
)

// The three headers a site may set.
const (
	headerHSTS   = "Strict-Transport-Security"
	headerRobots = "X-Robots-Tag"
	headerCache  = "Cache-Control"
)

var siteHeaderNames = []string{headerHSTS, headerRobots, headerCache}

const (
	// siteHeaderRulesMax is how many paths one site may set headers on.
	siteHeaderRulesMax = 32
	siteHeaderMaxLen   = 256
	// siteHeaderMaxAge is the longest time, in seconds, a header may name: two years.
	siteHeaderMaxAge = 63072000
)

// siteHeaders is a site's `headers` blocks as the document holds them, by path,
// with every one it cannot take refused where it is written.
func (c *compiler) siteHeaders(s dfSite, what string) map[string]any {
	out := map[string]any{}
	if len(s.Headers) > siteHeaderRulesMax {
		c.ev.errorf(s.Headers[siteHeaderRulesMax].DefRange, "Too many headers blocks",
			"%s: a site sets headers on at most %d paths.", what, siteHeaderRulesMax)
	}
	seen := map[string]bool{}
	for _, h := range s.Headers {
		in := fmt.Sprintf("%s: headers %q", what, h.Path)
		if err := checkSiteHeaderPath(h.Path); err != nil {
			c.ev.errorf(h.PathRange, "Invalid path", "%s: %s.", in, err)
		}
		if seen[h.Path] {
			c.ev.errorf(h.PathRange, "Duplicate headers block", "%s is written twice: put its headers in one block.", in)
		}
		seen[h.Path] = true

		attrs, diags := h.Body.JustAttributes()
		for _, d := range diags {
			c.ev.errorf(*d.Subject, "Invalid headers", "%s holds lines of the form Cache-Control = \"no-store\" and nothing else.", in)
		}
		byPlace := slices.SortedFunc(maps.Values(attrs), func(a, b *hcl.Attribute) int {
			return cmp.Compare(a.NameRange.Start.Byte, b.NameRange.Start.Byte)
		})
		if len(byPlace) == 0 && len(diags) == 0 {
			c.ev.errorf(h.DefRange, "Empty headers block", "%s sets no header: remove the block, or set one.", in)
		}
		set := map[string]any{}
		for _, a := range byPlace {
			value, ok := c.ev.str(a.Expr, in+": "+a.Name)
			if !ok {
				continue
			}
			if err := checkSiteHeader(a.Name, value); err != nil {
				c.ev.errorf(a.Range, "Invalid header", "%s: %s: %s.", in, a.Name, err)
				continue
			}
			set[a.Name] = value
		}
		out[h.Path] = set
	}
	return out
}

// checkSiteHeaderPath is why a rule cannot name path, or nil.
func checkSiteHeaderPath(path string) error {
	if path == "*" {
		return nil
	}
	switch {
	case !strings.HasPrefix(path, "/") || path == "/":
		return errors.New(`write "*" for the whole site, or a path in the site such as "/drafts"`)
	case len(path) > siteHeaderMaxLen:
		return fmt.Errorf("a path may hold at most %d characters", siteHeaderMaxLen)
	}
	for _, c := range []byte(path) {
		if c <= ' ' || c > '~' || c == '?' || c == '#' || c == '\\' {
			return errors.New("a path is written as a browser sends it: no spaces, no ?, # or \\, and other characters percent-encoded")
		}
	}
	for _, part := range strings.Split(path[1:], "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New(`a path has no empty, "." or ".." part and does not end in "/"`)
		}
	}
	return nil
}

// checkSiteHeader is why a site cannot set name to value, or nil.
func checkSiteHeader(name, value string) error {
	if !slices.Contains(siteHeaderNames, name) {
		for _, n := range siteHeaderNames {
			if strings.EqualFold(n, name) {
				return fmt.Errorf("write it as %s", n)
			}
		}
		return errors.New("a site sets Strict-Transport-Security, X-Robots-Tag and Cache-Control, and no other header")
	}
	switch {
	case value == "":
		return errors.New("the value is empty: remove the line to leave the header as it is")
	case len(value) > siteHeaderMaxLen:
		return fmt.Errorf("the value may hold at most %d characters", siteHeaderMaxLen)
	}
	for _, c := range []byte(value) {
		if c < ' ' || c > '~' {
			return errors.New("the value is one line of plain ASCII text, with no control characters")
		}
	}
	switch name {
	case headerHSTS:
		return checkHSTS(value)
	case headerRobots:
		return checkRobots(value)
	}
	return checkCacheControl(value)
}

// headerSeconds is whether s is a whole number of seconds a header may name.
func headerSeconds(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n <= siteHeaderMaxAge && (s == "0" || s[0] != '0')
}

// checkHSTS takes an age and nothing else: includeSubDomains and preload reach
// past the site's own host.
func checkHSTS(value string) error {
	lower := strings.ToLower(value)
	if strings.Contains(lower, "includesubdomains") || strings.Contains(lower, "preload") {
		return errors.New("includeSubDomains and preload reach other hosts than the site's own: write max-age=<seconds> alone")
	}
	if n, ok := strings.CutPrefix(value, "max-age="); ok && headerSeconds(n) {
		return nil
	}
	return fmt.Errorf("write max-age=<seconds>, from 0 to %d, such as max-age=31536000", siteHeaderMaxAge)
}

func checkRobots(value string) error {
	for _, part := range strings.Split(value, ",") {
		rule, arg, has := strings.Cut(strings.TrimSpace(part), ":")
		ok := false
		switch rule {
		case "all", "noindex", "nofollow", "none", "noarchive", "nosnippet", "noimageindex", "notranslate",
			"indexifembedded":
			ok = !has
		case "max-snippet", "max-video-preview":
			ok = arg == "-1" || headerSeconds(arg)
		case "max-image-preview":
			ok = arg == "none" || arg == "standard" || arg == "large"
		}
		if !ok {
			return fmt.Errorf("%q is not a rule for search engines: write a list such as noindex, nofollow, noarchive, "+
				"nosnippet, noimageindex, notranslate, none, all or max-snippet:50", strings.TrimSpace(part))
		}
	}
	return nil
}

// checkCacheControl takes what tells a browser how to keep a copy, and nothing
// that lets a cache others share keep one.
func checkCacheControl(value string) error {
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		directive, arg, has := strings.Cut(strings.TrimSpace(part), "=")
		ok := false
		switch directive {
		case "no-store", "no-cache", "private", "must-revalidate", "no-transform", "immutable":
			ok = !has
		case "max-age", "stale-while-revalidate", "stale-if-error":
			ok = headerSeconds(arg)
		case "public", "s-maxage", "proxy-revalidate":
			return fmt.Errorf("%s lets a cache that others share keep the page, and is not taken", directive)
		}
		if !ok {
			return fmt.Errorf("%q is not taken: write a list of no-store, no-cache, private, must-revalidate, "+
				"no-transform, immutable, max-age=<seconds>, stale-while-revalidate=<seconds> and stale-if-error=<seconds>",
				strings.TrimSpace(part))
		}
		if seen[directive] {
			return fmt.Errorf("%s is written twice", directive)
		}
		seen[directive] = true
	}
	return nil
}
