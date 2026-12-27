package localreply

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
)

// The cases are conformance/reply_cases.json, which every SDK is held to.
func TestWrite_TheDeclaredResponseFormat(t *testing.T) {
	data, err := os.ReadFile("../../../conformance/reply_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Name     string `json:"name"`
			Response string `json:"response"`
			Reply    struct {
				Status  int               `json:"status"`
				Message string            `json:"message"`
				Payload json.RawMessage   `json:"payload"`
				Headers map[string]string `json:"headers"`
			} `json:"reply"`
			Status      int     `json:"status"`
			ContentType *string `json:"content_type"`
			JSON        any     `json:"json"`
			Text        *string `json:"text"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Setenv("DRIFT_RESPONSE", c.Response)
			w := httptest.NewRecorder()
			Write(w, c.Reply.Status, c.Reply.Message, c.Reply.Payload, c.Reply.Headers)

			if w.Code != c.Status {
				t.Errorf("status = %d, want %d", w.Code, c.Status)
			}
			want := ""
			if c.ContentType != nil {
				want = *c.ContentType
			}
			if got := w.Header().Get("Content-Type"); got != want {
				t.Errorf("Content-Type = %q, want %q", got, want)
			}
			if c.Text != nil {
				if got := w.Body.String(); got != *c.Text {
					t.Errorf("body = %q, want %q", got, *c.Text)
				}
				return
			}
			var got any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body %q: %v", w.Body, err)
			}
			if !reflect.DeepEqual(got, c.JSON) {
				t.Errorf("body = %s, want %v", w.Body, c.JSON)
			}
		})
	}
}
