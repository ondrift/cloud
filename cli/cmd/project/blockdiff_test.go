package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Each folder of testdata/blockdiff is two Driftfiles and the changes between
// them.
func TestDiffBlocks(t *testing.T) {
	cases, err := os.ReadDir(filepath.Join("testdata", "blockdiff"))
	if err != nil || len(cases) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, c := range cases {
		t.Run(c.Name(), func(t *testing.T) {
			read := func(name string) []byte {
				data, err := os.ReadFile(filepath.Join("testdata", "blockdiff", c.Name(), name))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			blocks := func(name string) fileBlocks {
				b, err := readBlocks(read(name))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return b
			}
			want := []blockChange{}
			if err := json.Unmarshal(read("changes.json"), &want); err != nil {
				t.Fatal(err)
			}
			from, to := blocks("old.Driftfile"), blocks("new.Driftfile")
			if got := diffBlocks(from, to); !reflect.DeepEqual(got, want) {
				t.Errorf("changes:\n got %v\nwant %v", got, want)
			}
			if got := diffBlocks(to, to); len(got) != 0 {
				t.Errorf("a file differs from itself: %v", got)
			}
		})
	}
}
