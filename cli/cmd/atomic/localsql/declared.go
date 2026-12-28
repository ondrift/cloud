package localsql

import "sync"

// The databases the Driftfile declares, recorded by the path that reads it
// for a local run, as the declared queues are.
var (
	declaredMu sync.RWMutex
	declared   []Database
)

// Declare records the Driftfile's databases. A nil list clears it.
func Declare(databases []Database) {
	declaredMu.Lock()
	defer declaredMu.Unlock()
	declared = append([]Database(nil), databases...)
}

// Declared returns the recorded databases.
func Declared() []Database {
	declaredMu.RLock()
	defer declaredMu.RUnlock()
	return append([]Database(nil), declared...)
}
