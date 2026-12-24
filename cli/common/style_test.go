package common

import (
	"testing"
)

func TestStyleFunction(t *testing.T) {
	// Direct test of the style() function behavior.
	// In test context (not a TTY), it should return the input unchanged.
	got := style(atomic, "test")
	if IsStyleEnabled() {
		// If somehow in a TTY, it should contain ANSI codes.
		if got == "test" {
			t.Fatal("style should add ANSI when enabled")
		}
	} else {
		if got != "test" {
			t.Fatalf("style should be passthrough when disabled: got %q", got)
		}
	}
}

func TestStyleEnabledRespectsNOCOLOR(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	if IsStyleEnabled() {
		t.Fatal("styleEnabled should return false when NO_COLOR is set")
	}
}

func TestStyleEnabledRespectsDumbTerminal(t *testing.T) {
	t.Setenv("TERM", "dumb")
	if IsStyleEnabled() {
		t.Fatal("styleEnabled should return false for TERM=dumb")
	}
}
