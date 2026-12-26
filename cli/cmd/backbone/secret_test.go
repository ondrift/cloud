package backbone

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// `secret set KEY` takes the value from standard input, whole and without its
// last line break, so it is never typed into a command line.
func TestSecretSet_ReadsTheValueFromStandardInput(t *testing.T) {
	var sent map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&sent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	seedSession(t, srv)

	run := func(input, arg string) error {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, input); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		previous := os.Stdin
		os.Stdin = r
		defer func() { os.Stdin = previous }()
		return secretSetCmd().RunE(nil, []string{arg})
	}

	if err := run("line one\nline two\n", "TLS_KEY"); err != nil {
		t.Fatal(err)
	}
	if sent["name"] != "TLS_KEY" || sent["value"] != "line one\nline two" {
		t.Errorf("sent name %q with %d bytes", sent["name"], len(sent["value"]))
	}
	sent = nil
	if err := run("", "TLS_KEY"); err == nil || sent != nil {
		t.Errorf("no value was stored: err %v, sent %v", err, sent != nil)
	}
	if err := run("", "A=b=c"); err != nil || sent["value"] != "b=c" {
		t.Errorf("KEY=VALUE: err %v", err)
	}
}
