// Package localreply writes a handler's reply for the SDK's local development
// servers, as a slice writes a deployed function's.
package localreply

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

// Write writes one reply. DRIFT_RESPONSE carries the response format the
// Driftfile declares, set by `drift atomic run`: "json" writes payload as the
// whole body, "raw" writes it as the bytes its base64 holds (anything else is
// answered 500), and unset writes the {status, message, payload} envelope.
func Write(w http.ResponseWriter, status int, message string, payload any, headers map[string]string) {
	if status == 0 {
		status = http.StatusOK
	}
	switch os.Getenv("DRIFT_RESPONSE") {
	case "json":
		body, err := json.Marshal(payload)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		set(w, headers)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	case "raw":
		body, ok := decode(payload)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"this function answers raw, so its payload must be a base64 string"}`))
			return
		}
		// A nil value keeps the server from guessing a type the slice would
		// not send.
		w.Header()["Content-Type"] = nil
		set(w, headers)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	default:
		w.Header().Set("Content-Type", "application/json")
		set(w, headers)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  status,
			"message": message,
			"payload": payload,
		})
	}
}

func set(w http.ResponseWriter, headers map[string]string) {
	for k, v := range headers {
		w.Header().Set(k, v)
	}
}

// decode reads payload as a slice reads a raw reply's: a string of standard
// base64, up to its padding, line breaks aside.
func decode(payload any) ([]byte, bool) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, false
	}
	var text *string
	if err := json.Unmarshal(encoded, &text); err != nil || text == nil {
		return nil, false
	}
	s := strings.NewReplacer("\r", "", "\n", "").Replace(*text)
	s, _, _ = strings.Cut(s, "=")
	body, err := base64.RawStdEncoding.DecodeString(s)
	return body, err == nil
}
