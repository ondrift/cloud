package slice

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// recordBody is GET /ops/slice?name= for a configured slice, in the platform's
// wire shape: parent fields under lowercase keys, leaf limits under their Go
// names. Every figure the shape section prints is in it.
const recordBody = `{
  "name": "app",
  "tier": "custom",
  "monthly_cost_cents": 768,
  "config": {
    "atomic": {
      "MaxStorageBytes": 1073741824,
      "MaxNumberOfHoursForLogRetention": 24,
      "MaxNumberOfRequestsPerMinute": 600,
      "functions": [
        {"name": "get:ping", "memory_bytes": 33554432},
        {"name": "post:rpc", "memory_bytes": 67108864},
        {"name": "worker:sequencer", "memory_bytes": 33554432}
      ]
    },
    "backbone": {
      "blobs": {"buckets": {"uploads": 268435456}},
      "nosql": {"collections": {"sessions": 33554432}},
      "sql": {"MaxDatabases": 1, "databases": {"ledger": 10485760}},
      "queues": {"MaxDepthEach": 100, "queues": {"orders": 0, "notify": 200}},
      "realtime": {"MaxConcurrentConnections": 50}
    }
  }
}`

// shapeFromRecord decodes recordBody as fetchSliceRecord does and reads its
// shape.
func shapeFromRecord(t *testing.T) Shape {
	t.Helper()
	var rec sliceRecord
	if err := json.Unmarshal([]byte(recordBody), &rec); err != nil {
		t.Fatalf("the record must decode: %v", err)
	}
	return shapeOf(rec.Config)
}

func TestShape_IsReadFromTheSlicesRecord(t *testing.T) {
	s := shapeFromRecord(t)
	if len(s.Slots) != 3 || s.Slots[1] != 67108864 {
		t.Errorf("slots read wrong: %v", s.Slots)
	}
	if s.Buckets["uploads"] != 268435456 || s.Collections["sessions"] != 33554432 || s.Databases["ledger"] != 10485760 {
		t.Errorf("stores read wrong: %+v", s)
	}
	if s.Queues["orders"] != 0 || s.Queues["notify"] != 200 || s.QueueDepth != 100 {
		t.Errorf("queues read wrong: %+v", s)
	}
	if s.RealtimeConnections != 50 || s.AtomicStorageBytes != 1073741824 || s.LogRetentionHours != 24 {
		t.Errorf("slice-wide figures read wrong: %+v", s)
	}
}

// `drift slice info` prints the slice's shape from its record. It read a quota
// envelope the platform no longer serves to a client, so on alpha every run
// printed "shape couldn't be read: not found".
func TestInfo_PrintsTheShapeFromTheSlicesRecord(t *testing.T) {
	doc := actionsDocument(t, nil, nil)
	out, err := runInfo(t, platformStub{actionsStatus: 200, actionsBody: doc, record: recordBody})
	if err != nil {
		t.Fatalf("info: %v\n%s", err, out)
	}
	if strings.Contains(out, "couldn't be read") {
		t.Fatalf("the shape was not read:\n%s", out)
	}
	for _, want := range []string{"3 booked, 128 MiB", "ledger 10 MiB", "notify 200 messages", "50 connections"} {
		if !strings.Contains(out, want) {
			t.Errorf("the shape section lacks %q:\n%s", want, out)
		}
	}
}

func renderShape(t *testing.T, price string) string {
	t.Helper()
	s := shapeFromRecord(t)
	var out bytes.Buffer
	printShapeSection(&out, &s, price)
	return out.String()
}

// The section answers what the card asked: what the slice holds, what each part
// is allowed, and what it costs.
func TestShapeSection_SaysWhatTheSliceHoldsAndCosts(t *testing.T) {
	got := renderShape(t, "EUR 7.68/mo")
	for _, want := range []string{
		"EUR 7.68/mo",
		"3 booked, 128 MiB",
		"ledger",
		"10 MiB",
		"sessions",
		"32 MiB",
		"uploads",
		"256 MiB",
		"orders",
		"the slice's depth, 100 messages",
		"notify",
		"200 messages",
		"50 connections",
		"1024 MiB",
		"24h",
		"600 requests a minute, for all callers together",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the shape section lacks %q:\n%s", want, got)
		}
	}
}

// A queue with no depth of its own is the slice's depth, and a slice with no
// price recorded says so: zero is a figure that was never recorded, and printing
// it as a price would be a billing claim the CLI has no basis to make.
func TestShapeSection_DoesNotInventAPrice(t *testing.T) {
	got := renderShape(t, "")
	if strings.Contains(got, "EUR") || strings.Contains(got, "free") {
		t.Errorf("a slice with no recorded price was given one:\n%s", got)
	}
	if !strings.Contains(got, "price") || !strings.Contains(got, "not recorded") {
		t.Errorf("the section does not say the price is not recorded:\n%s", got)
	}
}

// A slice that declares nothing of a kind prints nothing of that kind.
func TestShapeSection_OmitsWhatTheSliceDoesNotHold(t *testing.T) {
	var out bytes.Buffer
	printShapeSection(&out, &Shape{}, "free")
	got := out.String()
	for _, absent := range []string{"databases", "collections", "buckets", "queues", "slots"} {
		if strings.Contains(got, absent) {
			t.Errorf("an empty shape printed a %s line:\n%s", absent, got)
		}
	}
	if !strings.Contains(got, "free") {
		t.Errorf("the price line is missing:\n%s", got)
	}
}
