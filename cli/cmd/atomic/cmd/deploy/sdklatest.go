package atomic_cmd

// sdklatest.go: which SDK release is the newest, remembered between runs.
//
// GitHub answers 60 questions an hour to one address that has no account. An
// apply asks which SDK release is the newest, so an afternoon of applies, or an
// office behind one address, reaches the limit, and a deploy that needs nothing
// else from GitHub is refused.
//
// So the answer is kept for an hour, in a file beside the SDK it names. When
// GitHub does not answer, the last answer stands for the next hour as well: an
// SDK that was the newest a while ago deploys, and no answer deploys nothing. A
// machine that never had an answer reports the refusal.
//
// The price is that a new SDK release reaches a machine within the hour rather
// than at once. DRIFT_SDK_TAG names one for whoever cannot wait.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const sdkTagKeptFor = time.Hour

// sdkAskForTag is the question itself, a variable so a test can answer it.
var sdkAskForTag = askGitHubForSDKTag

// sdkLatest is the file: the release, and when GitHub was last asked.
type sdkLatest struct {
	Tag   string    `json:"tag"`
	Asked time.Time `json:"asked"`
}

func rememberedSDKTag(now time.Time) (string, error) {
	path := sdkLatestPath()
	kept := readSDKLatest(path)
	// A time ahead of this machine's clock says nothing about how old the answer is.
	if age := now.Sub(kept.Asked); kept.Tag != "" && age >= 0 && age < sdkTagKeptFor {
		return kept.Tag, nil
	}
	tag, err := sdkAskForTag()
	if err != nil {
		if kept.Tag == "" {
			return "", err
		}
		tag = kept.Tag
	}
	writeSDKLatest(path, sdkLatest{Tag: tag, Asked: now})
	return tag, nil
}

func sdkLatestPath() string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "drift", "sdk-cache", "latest.json")
}

// readSDKLatest is the kept answer, or nothing when there is none to trust. The
// tag names a directory and a download, so only a release tag is taken.
func readSDKLatest(path string) sdkLatest {
	var kept sdkLatest
	data, err := os.ReadFile(path) // #nosec G304 -- a fixed name in this user's own cache directory
	if err != nil || json.Unmarshal(data, &kept) != nil {
		return sdkLatest{}
	}
	version, ok := strings.CutPrefix(kept.Tag, sdkTagPrefix)
	if _, parses := parseSemverTag(version); !ok || !parses {
		return sdkLatest{}
	}
	return kept
}

// writeSDKLatest keeps an answer. It never fails a deploy: a cache that cannot be
// written only means that the next run asks again. The file is renamed into place,
// so two runs at once leave one whole answer.
func writeSDKLatest(path string, latest sdkLatest) {
	data, err := json.Marshal(latest)
	if err != nil || path == "" || os.MkdirAll(filepath.Dir(path), 0o750) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "latest-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name()) // #nosec G104 -- gone already once it was renamed
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr != nil || cerr != nil {
		return
	}
	_ = os.Rename(tmp.Name(), path)
}
