package atomic_cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// gitHubSays answers the question for one test, in a cache of its own, and
// returns how often it was asked.
func gitHubSays(t *testing.T, answer func() (string, error)) *int {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DRIFT_SDK_TAG", "")
	t.Setenv("DRIFT_SDK_SOURCE", "")
	asked := 0
	previous := sdkAskForTag
	sdkAskForTag = func() (string, error) { asked++; return answer() }
	t.Cleanup(func() { sdkAskForTag = previous })
	return &asked
}

func wantTag(t *testing.T, now time.Time, want string) {
	t.Helper()
	got, err := rememberedSDKTag(now)
	if err != nil || got != want {
		t.Fatalf("the newest SDK is %q (%v), want %q", got, err, want)
	}
}

var noon = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

// Applies in a row ask GitHub once, and the next hour asks again and learns of a
// release that came out since.
func TestTheNewestSDKIsAskedForOnceAnHour(t *testing.T) {
	newest := "sdk/v0.1.0"
	asked := gitHubSays(t, func() (string, error) { return newest, nil })

	for minute := range 60 {
		wantTag(t, noon.Add(time.Duration(minute)*time.Minute), "sdk/v0.1.0")
	}
	if *asked != 1 {
		t.Errorf("GitHub was asked %d times in one hour, want once", *asked)
	}
	newest = "sdk/v0.2.0"
	wantTag(t, noon.Add(time.Hour), "sdk/v0.2.0")
}

// A refusal, which is what the 61st question of an hour gets, leaves the last
// known release standing, and is not met again on every apply.
func TestWhenGitHubDoesNotAnswerTheLastKnownSDKStands(t *testing.T) {
	var refusal error
	asked := gitHubSays(t, func() (string, error) { return "sdk/v0.1.0", refusal })
	wantTag(t, noon, "sdk/v0.1.0")

	refusal = errors.New("GitHub returned 403")
	wantTag(t, noon.Add(3*time.Hour), "sdk/v0.1.0")
	wantTag(t, noon.Add(3*time.Hour+time.Minute), "sdk/v0.1.0")
	if *asked != 2 {
		t.Errorf("GitHub was asked %d times, want twice: a refusal waits an hour too", *asked)
	}
}

// With nothing to fall back on, the refusal is the answer, and it is not kept.
func TestAMachineThatNeverLearnedOfAnSDKReportsTheRefusal(t *testing.T) {
	refusal := errors.New("GitHub returned 403")
	gitHubSays(t, func() (string, error) { return "", refusal })
	if _, err := rememberedSDKTag(noon); !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if _, err := os.Stat(sdkLatestPath()); !os.IsNotExist(err) {
		t.Errorf("a refusal was kept as an answer (%v)", err)
	}
}

// What the file says is taken only when it is a release's tag and its time is not
// ahead of the clock.
func TestAnAnswerThatCannotBeTrustedIsAskedForAgain(t *testing.T) {
	for name, text := range map[string]string{
		"not JSON":          `{"tag":`,
		"no tag":            `{"asked":"2026-01-02T12:00:00Z"}`,
		"a path":            `{"tag":"sdk/../../x","asked":"2026-01-02T12:00:00Z"}`,
		"another module's":  `{"tag":"cli/v0.3.0","asked":"2026-01-02T12:00:00Z"}`,
		"from after today":  `{"tag":"sdk/v0.1.0","asked":"2027-01-02T12:00:00Z"}`,
		"older than it may": `{"tag":"sdk/v0.1.0","asked":"2026-01-02T10:59:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			asked := gitHubSays(t, func() (string, error) { return "sdk/v0.2.0", nil })
			if err := os.MkdirAll(filepath.Dir(sdkLatestPath()), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sdkLatestPath(), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			wantTag(t, noon, "sdk/v0.2.0")
			if *asked != 1 {
				t.Errorf("GitHub was asked %d times, want once", *asked)
			}
		})
	}
}
