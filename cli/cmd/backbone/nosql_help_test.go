package backbone

import (
	"strings"
	"testing"
)

// The slice gives every document its own `_key` and keeps a `key` field as
// data, so an example that writes `{"key":"user-1"}` and reads `--key user-1`
// teaches a read that answers "not found". The examples write with `_id`, the
// field that makes a second write replace the first, and read by a `_key`.
func TestNoSQLExamplesUseTheKeysThePlatformKeeps(t *testing.T) {
	for name, example := range map[string]string{
		"nosql":       nosqlCmd().Example,
		"nosql write": nosqlWriteCmd().Example,
		"nosql read":  nosqlReadCmd().Example,
	} {
		if strings.Contains(example, `\"key\"`) || strings.Contains(example, `"key"`) {
			t.Errorf("drift backbone %s's example writes a `key` field, which the slice keeps as data:\n%s", name, example)
		}
		if strings.Contains(example, "--key user-") {
			t.Errorf("drift backbone %s's example reads a key no write produces:\n%s", name, example)
		}
	}
	if !strings.Contains(nosqlWriteCmd().Example, `"_id"`) {
		t.Errorf("drift backbone nosql write's example does not show `_id`:\n%s", nosqlWriteCmd().Example)
	}
	if !strings.Contains(nosqlWriteCmd().Long, "_id") || !strings.Contains(nosqlWriteCmd().Long, "_key") {
		t.Errorf("drift backbone nosql write's help does not say what `_id` and `_key` are:\n%s", nosqlWriteCmd().Long)
	}
}
