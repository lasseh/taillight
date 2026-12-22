// Package handler provides HTTP handlers for the srvlog SSE API.
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/lasseh/taillight/internal/httputil"
)

// listResponse wraps a slice result with a data envelope.
type listResponse struct {
	Data    any     `json:"data"`
	Cursor  *string `json:"cursor,omitempty"`
	HasMore bool    `json:"has_more"`
}

// itemResponse wraps a single item with a data envelope.
type itemResponse struct {
	Data any `json:"data"`
}

// writeJSON sends v as a 200 JSON response. It encodes into a buffer first, so
// a value that fails to encode gets a 500 error instead of an empty 200.
func writeJSON(w http.ResponseWriter, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		slog.Default().Error("writeJSON encode failed", "err", err)
		writeError(w, http.StatusInternalServerError, "encode_failed", "failed to encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(buf.Bytes()); err != nil {
		slog.Default().Error("writeJSON write failed", "err", err)
	}
}

// writeJSONStatus sends a JSON response with a specific HTTP status code.
// Content-Type is set before WriteHeader to ensure it appears in the response.
func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("writeJSONStatus encode failed", "err", err)
	}
}

// writeError sends a JSON error response. Content-Type must be set before
// WriteHeader because WriteHeader locks the header map.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	httputil.WriteError(w, status, code, msg)
}

// mustJSON marshals v to JSON. Returns nil, false on error.
// Callers should handle the error case (e.g., skip the event).
func mustJSON(v any) ([]byte, bool) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return data, true
}

// isClientGone returns true if the request context has ended: the client
// disconnected, or the route's timeout passed and middleware.Timeout answers
// 504. Callers should return early without logging or responding. A timeout is
// logged here, since the failed query is not.
func isClientGone(r *http.Request) bool {
	err := r.Context().Err()
	if errors.Is(err, context.DeadlineExceeded) {
		LoggerFromContext(r.Context()).Warn("request timed out", "path", r.URL.Path)
	}
	return err != nil
}

// emptySlice ensures nil slices are returned as [] in JSON.
func emptySlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
