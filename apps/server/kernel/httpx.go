// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// APIError is the one error format of every JSON endpoint:
// {"error": {"code": "...", "message": "...", "fields": {"name": "is required"}}}.
type APIError struct {
	Status  int               `json:"-"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"` // per-field validation messages, shown next to the field
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

func Errorf(status int, code, format string, a ...any) *APIError {
	return &APIError{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

// Invalid is a 422 with per-field messages.
func Invalid(fields map[string]string) *APIError {
	return &APIError{Status: http.StatusUnprocessableEntity, Code: "invalid", Message: "Some fields are invalid.", Fields: fields}
}

// WriteJSON writes v with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes err in the APIError format. Unknown errors become a 500 without details.
func WriteError(w http.ResponseWriter, err error) {
	var e *APIError
	if !errors.As(err, &e) {
		e = &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: "Something went wrong."}
	}
	WriteJSON(w, e.Status, map[string]*APIError{"error": e})
}

// MaxBody is the default request body limit for JSON endpoints.
const MaxBody = 1 << 20

// BodyTimeout makes the request body arrive within 30 seconds, so a client that stalls cannot hold the
// connection open. The returned function ends the limit once the body is read, before slow work.
func BodyTimeout(w http.ResponseWriter, r *http.Request) (done func()) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(30 * time.Second)) // unsupported only by test recorders
	return func() {
		// The rest first: the server would wait for it without a limit. On an error the deadline stays.
		if _, err := io.CopyN(io.Discard, r.Body, MaxBody); err == nil || errors.Is(err, io.EOF) {
			_ = rc.SetReadDeadline(time.Time{})
		}
	}
}

// DecodeJSON reads a JSON body into v: size-limited, unknown fields rejected.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	defer BodyTimeout(w, r)()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Errorf(http.StatusBadRequest, "bad_json", "Request body is not valid JSON: %v", err)
	}
	return nil
}

// HandlerFunc is a handler that returns an error; the Router writes it with WriteError.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error
