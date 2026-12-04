// Package jsonreply writes the functions' JSON answers.
package jsonreply

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// Write answers status with v as JSON. Without a Content-Length the client
// would wait for the handler to return, after the telemetry is sent.
func Write(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		status, body = http.StatusInternalServerError, []byte(`{"error":"encoding the answer failed"}`)
	}
	body = append(body, '\n')
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
