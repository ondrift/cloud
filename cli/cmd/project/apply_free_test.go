package project

import (
	"net/http"
	"testing"
)

func TestFreeSlots_QuestionAndOrdinals(t *testing.T) {
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 21: "21st"} {
		if got := ordinal(n); got != want {
			t.Errorf("ordinal(%d) = %q, want %q", n, got, want)
		}
	}
	f := FreeSlots{Limit: 4, Held: []FreeSliceRef{{Name: "a"}, {Name: "b"}}}
	if f.Open() != 2 || f.Full() {
		t.Errorf("4 allowed, 2 held: open %d, full %v", f.Open(), f.Full())
	}
	if got := f.freeQuestion(); got != "You have 2 of 4 free slices — make this the 3rd?" {
		t.Errorf("question = %q", got)
	}
}

// How many free slices an account may hold is the platform's answer. One that
// cannot be read is an error, never an account that may hold none.
func TestFetchFreeSlots_IsThePlatformsAnswer(t *testing.T) {
	reply := `{"limit":2,"slices":[{"name":"shop","slot":1},{"name":"blog","slot":2,"failed":true}]}`
	stubAPI(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) })
	f, err := FetchFreeSlots()
	if err != nil || !f.Full() || len(f.Held) != 2 || !f.Held[1].Failed {
		t.Errorf("read %+v, %v", f, err)
	}
	reply = `not json`
	if f, err := FetchFreeSlots(); err == nil {
		t.Errorf("an unreadable reply gave %+v", f)
	}
}
