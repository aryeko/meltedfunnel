// Package api has what the JSON endpoints share: reading bodies and writing answers and
// errors in the form that PostHog's API has.
package api

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
)

const maxBodyBytes = 1 << 20

// Error is an answer that says what is wrong with a request.
type Error struct {
	Status             int
	Kind, Code, Detail string
}

func (e *Error) Error() string { return e.Detail }

// Invalid is the error for a request that can never work.
func Invalid(detail string) *Error {
	return &Error{http.StatusBadRequest, "validation_error", "invalid_input", detail}
}

// NotFound is the error for a thing that does not exist.
func NotFound(what string) *Error {
	return &Error{http.StatusNotFound, "invalid_request", "not_found", "there is no such " + what}
}

// WriteError answers with an error. One that is not an *Error is logged, not shown.
func WriteError(w http.ResponseWriter, err error) {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		slog.Error("request failed", "error", err)
		e = &Error{http.StatusInternalServerError, "server_error", "error", "the request failed"}
	}
	Write(w, e.Status, map[string]any{"type": e.Kind, "code": e.Code, "detail": e.Detail, "attr": nil})
}

// Write answers with JSON.
func Write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.MarshalWrite(w, body); err != nil {
		slog.Debug("response not sent", "error", err)
	}
}

// Body reads the body of a request.
func Body(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		return nil, Invalid("the body could not be read, or is over 1 MB")
	}
	return body, nil
}

// Read decodes the body of a request.
func Read(w http.ResponseWriter, r *http.Request, into any) error {
	body, err := Body(w, r)
	if err != nil {
		return err
	}
	if err := Decode(body, into); err != nil {
		return Invalid(err.Error())
	}
	return nil
}

// Decode rejects fields that are not known, because ignoring one would hide a mistake.
func Decode(data []byte, into any) error {
	return Describe(json.Unmarshal(data, into, json.RejectUnknownMembers(true)))
}

// Describe turns a decoding error into one that names the field, not the Go type.
func Describe(err error) error {
	if err == nil {
		return nil
	}
	semantic, ok := errors.AsType[*json.SemanticError](err)
	if !ok {
		return errors.New("the body is not valid JSON")
	}
	field := strings.ReplaceAll(strings.TrimPrefix(string(semantic.JSONPointer), "/"), "/", ".")
	if errors.Is(err, json.ErrUnknownName) {
		return fmt.Errorf("field %s is not supported", field)
	}
	if field == "" {
		return errors.New("the body must be an object")
	}
	return fmt.Errorf("field %s has the wrong type", field)
}
