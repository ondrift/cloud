package project

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// A slice stores a host lowercased, so a declared one is compared lowercased, and
// a host the file declares twice is one domain.
func TestDeclaredDomains_AreLowercasedAndOnce(t *testing.T) {
	m := edgeManifest(map[string]any{"domains": []any{
		map[string]any{"host": "Shop.example.com", "wildcard": true},
		map[string]any{"host": "shop.example.com"},
		map[string]any{"host": "www.example.com"},
	}})
	want := []declaredDomain{{Host: "shop.example.com", Wildcard: true}, {Host: "www.example.com"}}
	if got := declaredDomains(m); !reflect.DeepEqual(got, want) {
		t.Errorf("declared %+v, want %+v", got, want)
	}
}

// After an apply, a person is told the DNS record of each domain it added, and
// nothing about one the slice already held or one it does not hold.
func TestReportAddedDomains_NamesTheRecordOfEachAddedOne(t *testing.T) {
	status, reply := http.StatusOK, `[{"host":"new.example.com","txt_token":"token-new"},{"host":"old.example.com","txt_token":"token-old"}]`
	rec := stubAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	})
	declared := []declaredDomain{{Host: "new.example.com"}, {Host: "old.example.com"}, {Host: "absent.example.com"}}
	had := map[string]bool{"old.example.com": true}

	var out bytes.Buffer
	reportAddedDomains(declared, had, &out)
	for _, want := range []string{"domain added: new.example.com", `_drift-challenge.new.example.com.  TXT  "drift-verify=token-new"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
	for _, no := range []string{"old.example.com", "absent.example.com"} {
		if strings.Contains(out.String(), no) {
			t.Errorf("the report names %s:\n%s", no, out.String())
		}
	}

	// The domains cannot be read after the apply: the report says where they are.
	status = http.StatusInternalServerError
	out.Reset()
	reportAddedDomains(declared, had, &out)
	if !strings.Contains(out.String(), "drift slice domain list") {
		t.Errorf("an unreadable list gave:\n%s", out.String())
	}

	// What the slice held before is not known, so nothing can be called added.
	asked := rec.count("GET /ops/slice/domain")
	out.Reset()
	reportAddedDomains(declared, nil, &out)
	if out.Len() != 0 || rec.count("GET /ops/slice/domain") != asked {
		t.Errorf("with the earlier domains unknown it printed:\n%s", out.String())
	}
}
