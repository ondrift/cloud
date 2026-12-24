package project

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This file holds the slice the seed tests talk to, and what apply does with a
// seeded collection. The plan's lines for a seed and a cache entry are in
// plan_seed_test.go.

// menuDriftfile declares one seeded collection and nothing else.
const menuDriftfile = `slice "demo" {}

backbone {
  nosql "menu" {
    size = "10MiB"
    seed = "seeds/menu.jsonl"
  }
}
`

// The seed reader returns each record with the _id it is replaced by and the
// document as apply writes it: the record and the collection it goes to. Blank
// lines and the spaces around a record are not part of it.
func TestReadNoSQLSeed_ReturnsEachRecordWithItsIDAndTheDocumentApplyWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "menu.jsonl")
	mustWrite(t, path, "{\"_id\":\"pizza\",\"price\":9}\r\n\r\n  {\"_id\":\"soup\",\"tags\":[\"hot\"]}  \n")

	docs, errs := readNoSQLSeed("menu", path)
	if len(errs) > 0 {
		t.Fatalf("a seed of two records is refused: %v", errs)
	}
	if len(docs) != 2 {
		t.Fatalf("the reader returned %d records, want 2: %v", len(docs), docs)
	}
	for i, want := range []string{"pizza", "soup"} {
		if docs[i].ID != want {
			t.Errorf("record %d is %q, want %q", i, docs[i].ID, want)
		}
		if docs[i].Doc["collection"] != "menu" || docs[i].Doc["_id"] != want {
			t.Errorf("record %d is written as %v, want its _id and the collection menu", i, docs[i].Doc)
		}
	}
}

// Every record that cannot be written is named at its file and line, and the
// ones that can are still returned.
func TestReadNoSQLSeed_ReportsEveryBadRecordAtItsFileAndLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "menu.jsonl")
	mustWrite(t, path, strings.Join([]string{
		`{"_id":"ok","n":1}`, // 1
		`{"n":2}`,            // 2: no _id
		`{"_id":null}`,       // 3: null
		`{"_id":""}`,         // 4: empty
		`{"_id":true}`,       // 5: a boolean
		`{"_id":["a"]}`,      // 6: an array
		`{"_id":{"a":1}}`,    // 7: an object
		`{"_id":"` + strings.Repeat("z", 256) + `"}`, // 8: 256 bytes
		`{"_id":"` + strings.Repeat("z", 255) + `"}`, // 9: 255 bytes, the longest replaced
		`[1,2]`, // 10: not an object
	}, "\n")+"\n")

	docs, errs := readNoSQLSeed("menu", path)
	for line, want := range map[int]string{
		2:  "missing _id",
		3:  "empty _id",
		4:  "empty _id",
		5:  "_id must be a string, not a boolean",
		6:  "_id must be a string, not an array",
		7:  "_id must be a string, not an object",
		8:  "_id is 256 bytes",
		10: "invalid JSON",
	} {
		at := fmt.Sprintf("%s:%d: %s", path, line, want)
		if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, at) }) {
			t.Errorf("no refusal says %q:\n%v", at, errs)
		}
	}
	if len(errs) != 8 {
		t.Errorf("the reader reports %d problems, want the 8 above:\n%v", len(errs), errs)
	}
	if len(docs) != 2 || docs[0].ID != "ok" || docs[1].ID != strings.Repeat("z", 255) {
		t.Errorf("the reader returned %v, want the records on lines 1 and 9", docs)
	}
}

// A file that cannot be opened is a refusal that names it.
func TestReadNoSQLSeed_AFileThatCannotBeOpenedIsNamed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone.jsonl")
	if _, errs := readNoSQLSeed("menu", path); len(errs) != 1 || !strings.Contains(errs[0], path) {
		t.Errorf("a seed file that is not there is reported as %v, want one refusal that names %s", errs, path)
	}
}

// The platform replaces a document by its _id only when the _id is a string of at
// most 255 bytes; any other _id is added again by every write. A seed is written
// on every apply and drops nothing, so such a record would add a copy at each one.
// It is refused where the file is read, at the file and the line.
func TestParseDriftfile_ASeedIDThePlatformCannotReplaceOnIsRefused(t *testing.T) {
	withRealSchema(t)
	tmp := t.TempDir()
	mustWrite(t, filepath.Join(tmp, "Driftfile"), menuDriftfile)
	mustWrite(t, filepath.Join(tmp, "seeds", "menu.jsonl"),
		`{"_id":"pizza","price":9}`+"\n"+
			`{"_id":7,"price":11}`+"\n"+ // a number
			`{"_id":"`+strings.Repeat("x", 256)+`","price":12}`+"\n"+ // 256 bytes
			`{"_id":"`+strings.Repeat("y", 255)+`","price":13}`+"\n") // 255 bytes: the longest that is replaced

	_, err := ParseDriftfile(filepath.Join(tmp, "Driftfile"))
	if err == nil {
		t.Fatal("a seed whose _ids the platform cannot replace on must not parse")
	}
	for _, want := range []string{":2: _id must be a string", ":3: _id is 256 bytes"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q\ngot: %v", want, err)
		}
	}
	for _, not := range []string{":1:", ":4:"} {
		if strings.Contains(err.Error(), not) {
			t.Errorf("a record the platform replaces by its _id is refused (%q)\ngot: %v", not, err)
		}
	}
}
