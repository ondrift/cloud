package project

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// withCommittedSchema gives the test the format committed in this repository, which
// holds the keys the compiler writes before the platform serves them.
func withCommittedSchema(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/driftfile.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(home+"/.drift", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+"/.drift/driftfile.schema.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	compiledSchema = nil
	t.Cleanup(func() { compiledSchema = nil })
}

// A site's headers blocks reach the document by path, in the shape the format takes.
func TestCompile_ASiteCarriesItsHeadersByPath(t *testing.T) {
	withCommittedSchema(t)
	m := planManifest(t, `slice "demo" {}
canvas {
  site "/" {
    dir = "site"
    headers "*" {
      Strict-Transport-Security = "max-age=31536000"
    }
    headers "/drafts" {
      X-Robots-Tag  = "noindex"
      Cache-Control = "no-store"
    }
  }
  site "/docs" {
    dir = "docs"
  }
}
`, "site/", "docs/")
	sites := m.Slice().Entries("dir", "canvas", "sites")
	if len(sites) != 2 {
		t.Fatalf("%d sites, want 2", len(sites))
	}
	got, err := json.Marshal(sites[0]["headers"])
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"*":{"Strict-Transport-Security":"max-age=31536000"},` +
		`"/drafts":{"Cache-Control":"no-store","X-Robots-Tag":"noindex"}}`
	if string(got) != want {
		t.Errorf("headers: %s, want %s", got, want)
	}
	if sites[1].Has("headers") {
		t.Errorf("a site without headers carries %v", sites[1]["headers"])
	}
}

// Everything the blocks may not say is refused at its line, every refusal at once.
func TestCompile_RefusesWhatASitesHeadersMayNotSay(t *testing.T) {
	withCommittedSchema(t)
	_, err := CompileDriftfile(writeDriftfile(t, `slice "demo" {}
canvas {
  site "/" {
    dir = "site"
    headers "*" {
      X-Frame-Options = "ALLOW"
      Strict-Transport-Security = "max-age=1; preload"
    }
    headers "drafts/" {
      Cache-Control = "no-store"
    }
    headers "*" {
      Cache-Control = "a\r\nSet-Cookie: b"
    }
    headers "/e" {}
    headers "/f" {
      inner {}
    }
  }
}
`, "site/"))
	if err == nil {
		t.Fatal("the file compiled")
	}
	for _, want := range []string{
		`Driftfile:6:7: Invalid header: site "/": headers "*": X-Frame-Options: a site sets Strict-Transport-Security`,
		`Driftfile:7:7: Invalid header: site "/": headers "*": Strict-Transport-Security: includeSubDomains and preload`,
		`Driftfile:9:13: Invalid path: site "/": headers "drafts/"`,
		`Driftfile:12:13: Duplicate headers block`,
		`Driftfile:13:7: Invalid header: site "/": headers "*": Cache-Control: the value is one line`,
		`Driftfile:15:5: Empty headers block`,
		`Driftfile:17:7: Invalid headers: site "/": headers "/f"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no refusal starts %q in:\n%v", want, err)
		}
	}
}

// A site takes headers on a bounded number of paths.
func TestCompile_RefusesHeadersOnTooManyPaths(t *testing.T) {
	withCommittedSchema(t)
	var b strings.Builder
	b.WriteString("slice \"demo\" {}\ncanvas {\n  site \"/\" {\n    dir = \"site\"\n")
	for i := range siteHeaderRulesMax + 1 {
		b.WriteString("    headers \"/" + strings.Repeat("a", i+1) + "\" {\n      Cache-Control = \"no-store\"\n    }\n")
	}
	b.WriteString("  }\n}\n")
	_, err := CompileDriftfile(writeDriftfile(t, b.String(), "site/"))
	if err == nil || !strings.Contains(err.Error(), "at most 32 paths") {
		t.Errorf("want a refusal of the 33rd path, got %v", err)
	}
}

// Each of the three takes its own values and no other.
func TestCheckSiteHeader(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{headerHSTS, "max-age=0"},
		{headerHSTS, "max-age=63072000"},
		{headerRobots, "noindex, nofollow, max-snippet:-1, max-image-preview:large"},
		{headerCache, "private, max-age=0, must-revalidate"},
		{headerCache, "max-age=600,stale-while-revalidate=30, immutable"},
	} {
		if err := checkSiteHeader(tc.name, tc.value); err != nil {
			t.Errorf("%s: %q was refused: %v", tc.name, tc.value, err)
		}
	}
	for _, tc := range []struct{ name, value, why string }{
		{"Set-Cookie", "a=b", "no other header"},
		{"cache-control", "no-store", "write it as Cache-Control"},
		{headerCache, "", "empty"},
		{headerRobots, "noindex\t", "one line"},
		{headerRobots, strings.Repeat("noindex,", 40), "at most 256"},
		{headerRobots, "googlebot: noindex", "not a rule"},
		{headerHSTS, "max-age=31536000; includeSubDomains", "other hosts"},
		{headerHSTS, "max-age=63072001", "max-age=<seconds>"},
		{headerCache, "public, max-age=60", "others share"},
		{headerCache, "no-store, no-store", "twice"},
		{headerCache, "max-age", "not taken"},
	} {
		err := checkSiteHeader(tc.name, tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %q: want a refusal saying %q, got %v", tc.name, tc.value, tc.why, err)
		}
	}
	for _, p := range []string{"*", "/drafts", "/files/report.pdf", "/a%20b"} {
		if err := checkSiteHeaderPath(p); err != nil {
			t.Errorf("%q was refused: %v", p, err)
		}
	}
	for _, p := range []string{"", "/", "drafts", "/drafts/", "//a", "/a/../b", "/a b", "/a?x", "/é"} {
		if checkSiteHeaderPath(p) == nil {
			t.Errorf("%q was taken", p)
		}
	}
}
