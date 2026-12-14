package httpx

import (
	"encoding/json"
	"errors"
	"net/http"
)

// MaxJSONBody is the body limit of every JSON endpoint.
const MaxJSONBody = 1 << 20

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// Error writes the uniform error body:
//
//	{"error": {"code": "quota_exceeded", "message": "Human readable"}}
func Error(w http.ResponseWriter, status int, code, message string) {
	type body struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	WriteJSON(w, status, map[string]body{"error": {code, message}})
}

// DecodeJSON reads a JSON request body into v. It enforces the size limit,
// rejects unknown fields and trailing data. On failure it has already written
// the error response and returns false.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.More() {
		err = errors.New("unexpected data after the JSON value")
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			Error(w, http.StatusRequestEntityTooLarge, "body_too_large", "Request body is too large.")
		} else {
			Error(w, http.StatusBadRequest, "bad_request", "Invalid JSON request body.")
		}
		return false
	}
	return true
}
