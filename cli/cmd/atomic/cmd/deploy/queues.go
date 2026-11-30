// queues.go — the Driftfile's declared queues, made to exist wherever a
// function runs against a local Backbone.
//
// On a slice, `drift apply` creates every declared queue before any slot is
// deployed, so a consumer polling a declared queue that nothing has pushed
// to yet reads it empty. A queue nothing was ever pushed to and that nobody
// declared does not exist, and the slice answers 404. A local run has to
// answer the same way, or a Worker that polls its queue from its first tick
// works on a slice and fails on a laptop.
//
// `drift atomic run` runs the function with no BACKBONE_URL, so the SDK's
// in-process store answers it. The SDK has no Driftfile, so the CLI hands it the
// declared names in DeclaredQueuesEnvVar, and every SDK's local store creates
// those queues before its first queue call.
//
// A package-level registry for the same reason as schedules.go: the paths that
// need it already read the Driftfile through FunctionSpecsInDir or ParseDriftfile.

package atomic_cmd

import (
	"sort"
	"strings"
	"sync"
)

// DeclaredQueuesEnvVar names the declared queues, comma-separated, for an SDK's
// in-process local store. Every SDK reads it only when BACKBONE_URL is unset.
const DeclaredQueuesEnvVar = "DRIFT_DECLARED_QUEUES"

var (
	queuesMu       sync.RWMutex
	declaredQueues []string
)

// SetDeclaredQueues records the Driftfile's declared queue names. A nil or
// empty list clears it.
func SetDeclaredQueues(names []string) {
	queuesMu.Lock()
	defer queuesMu.Unlock()
	declaredQueues = normaliseQueueNames(names)
}

// DeclaredQueues returns the recorded names, sorted and without duplicates.
func DeclaredQueues() []string {
	queuesMu.RLock()
	defer queuesMu.RUnlock()
	return append([]string(nil), declaredQueues...)
}

// DeclaredQueuesEnv is the environment entry that hands the recorded names to
// an SDK's local store, or "" when none are declared.
func DeclaredQueuesEnv() string {
	names := DeclaredQueues()
	if len(names) == 0 {
		return ""
	}
	return DeclaredQueuesEnvVar + "=" + strings.Join(names, ",")
}

// normaliseQueueNames trims, drops empties and duplicates, and sorts.
func normaliseQueueNames(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
