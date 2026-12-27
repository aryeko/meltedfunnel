package capture

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	maxNameBytes       = 200
	maxDistinctIDBytes = 200
	maxPropertiesBytes = 1 << 20
)

// requestError rejects a whole request; nothing in it is stored.
type requestError struct {
	status      int
	code        string
	description string
}

func badRequest(code, description string) *requestError {
	return &requestError{http.StatusBadRequest, code, description}
}

func parseError(format string, args ...any) *requestError {
	return badRequest("request_parsing_error", "Failed to parse request body: "+fmt.Sprintf(format, args...))
}

// Fields are pointers so that a missing or null field can be told from an empty
// one. PostHog fields that are not listed here are ignored.
type wireRequest struct {
	CreatedAt *string      `json:"created_at"`
	Batch     *[]wireEvent `json:"batch"`
}

type wireEvent struct {
	Event      *string        `json:"event"`
	UUID       *string        `json:"uuid"`
	DistinctID *string        `json:"distinct_id"`
	Timestamp  *string        `json:"timestamp"`
	Options    jsontext.Value `json:"options"`
	Properties jsontext.Value `json:"properties"`
}

// batch is a parsed request: a result for every UUID in it, and the valid events
// that still have to be stored.
type batch struct {
	results map[uuid.UUID]*result
	events  []postgres.Event
}

func parse(body []byte) (*batch, *requestError) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, badRequest("empty_body", "request body is empty")
	}
	var req wireRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, describeJSONError(err)
	}
	if req.CreatedAt == nil {
		return nil, parseError("created_at is missing.")
	}
	if req.Batch == nil {
		return nil, parseError("batch is missing.")
	}
	if _, err := time.Parse(time.RFC3339, *req.CreatedAt); err != nil {
		return nil, badRequest("invalid_batch", "created_at is not an RFC 3339 time")
	}
	if len(*req.Batch) == 0 {
		return nil, badRequest("empty_batch", "request batch is empty")
	}

	// Two events are the same if both match, as in the unique index on events.
	type identity struct {
		uuid      uuid.UUID
		timestamp string
	}
	seen := make(map[identity]bool, len(*req.Batch))
	b := &batch{results: make(map[uuid.UUID]*result, len(*req.Batch))}
	for i, e := range *req.Batch {
		id, reqErr := e.identify(i)
		if reqErr != nil {
			return nil, reqErr
		}
		if b.results[id] == nil {
			b.results[id] = &result{}
		}
		same := identity{id, *e.Timestamp}
		if seen[same] {
			b.results[id].DuplicatesDropped++
			continue
		}
		seen[same] = true
		event, problem := e.validate(id)
		if problem != "" {
			b.results[id].add(resultDrop, problem)
			continue
		}
		b.events = append(b.events, event)
	}
	return b, nil
}

// identify checks what every event needs for the request to be accepted at all.
func (e *wireEvent) identify(i int) (uuid.UUID, *requestError) {
	for _, f := range []struct {
		name  string
		value *string
	}{{"event", e.Event}, {"uuid", e.UUID}, {"distinct_id", e.DistinctID}, {"timestamp", e.Timestamp}} {
		if f.value == nil {
			return uuid.UUID{}, parseError("batch[%d].%s is missing.", i, f.name)
		}
	}
	if *e.UUID == "" {
		return uuid.UUID{}, badRequest("missing_event_uuid", fmt.Sprintf("batch[%d].uuid is empty", i))
	}
	id, err := uuid.Parse(*e.UUID)
	if err != nil {
		return uuid.UUID{}, badRequest("invalid_event_uuid", fmt.Sprintf("batch[%d].uuid is not a UUID", i))
	}
	return id, nil
}

// validate returns the event to store, or the detail to drop it with.
func (e *wireEvent) validate(id uuid.UUID) (event postgres.Event, problem string) {
	timestamp, timeErr := time.Parse(time.RFC3339, *e.Timestamp)
	properties := e.Properties
	if properties == nil {
		properties = jsontext.Value("{}")
	}
	switch {
	case *e.Event == "":
		return event, "missing_event_name"
	case len(*e.Event) > maxNameBytes:
		return event, "event_name_too_long"
	case strings.TrimSpace(*e.DistinctID) == "":
		return event, "missing_distinct_id"
	case len(*e.DistinctID) > maxDistinctIDBytes:
		return event, "distinct_id_too_large"
	// Not a PostHog detail: Postgres text cannot hold a NUL character.
	case strings.ContainsRune(*e.Event+*e.DistinctID, 0):
		return event, "invalid_characters"
	case timeErr != nil:
		return event, "invalid_event_timestamp"
	case e.Options != nil && e.Options.Kind() != '{' && e.Options.Kind() != 'n':
		return event, "invalid_options"
	case properties.Kind() != '{':
		return event, "malformed_event_properties"
	case len(properties) > maxPropertiesBytes:
		return event, "event_too_big"
	}
	return postgres.Event{UUID: id, Name: *e.Event, DistinctID: *e.DistinctID,
		Timestamp: timestamp, Properties: properties}, ""
}

// describeJSONError says where the problem is without repeating the data sent.
func describeJSONError(err error) *requestError {
	if semantic, ok := errors.AsType[*json.SemanticError](err); ok {
		want := "an object"
		if semantic.GoType != nil {
			switch semantic.GoType.Kind().String() {
			case "string":
				want = "a string"
			case "slice":
				want = "an array"
			}
		}
		return parseError("%s must be %s, got %s.", fieldPath(semantic.JSONPointer), want, kindName(semantic.JSONKind))
	}
	if syntactic, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		problem := "invalid JSON"
		if errors.Is(err, jsontext.ErrDuplicateName) {
			problem = "a field appears twice"
		}
		return parseError("%s at byte %d.", problem, syntactic.ByteOffset)
	}
	return parseError("invalid JSON.")
}

// fieldPath turns /batch/3/uuid into batch[3].uuid.
func fieldPath(pointer jsontext.Pointer) string {
	var path strings.Builder
	for token := range pointer.Tokens() {
		switch {
		case strings.Trim(token, "0123456789") == "":
			path.WriteString("[" + token + "]")
		case path.Len() > 0:
			path.WriteString("." + token)
		default:
			path.WriteString(token)
		}
	}
	if path.Len() == 0 {
		return "the body"
	}
	return path.String()
}

func kindName(kind jsontext.Kind) string {
	switch kind {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case '0':
		return "number"
	case 't', 'f':
		return "boolean"
	}
	return "null"
}
