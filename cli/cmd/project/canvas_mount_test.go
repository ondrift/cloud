package project

import (
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// The empty string is not a route. Defaulting it to "/" is what turns an
// unreadable value into agreement on the slug `default`.
func TestCanonicalRoute_EmptyValueIsRefused(t *testing.T) {
	if _, err := common.CanonicalRoute(""); err == nil {
		t.Errorf("an empty mount path must be refused rather than read as the root")
	}
	got, err := common.CanonicalRoute("/admin/")
	if err != nil {
		t.Fatalf("a trailing slash is legal: %v", err)
	}
	if got != "/admin" {
		t.Errorf("canonical form of /admin/ is /admin, got %q", got)
	}
}
