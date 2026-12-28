package query

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// Where the names of events and properties are served, to offer them in lists. They follow
// PostHog's API, but give all results at once.
const (
	EventDefinitionsPath    = "/api/projects/{project_id}/event_definitions/{$}"
	PropertyDefinitionsPath = "/api/projects/{project_id}/property_definitions/{$}"
)

// maxNames keeps a list readable if someone puts IDs in names.
const maxNames = 1000

type definitionsResponse[T any] struct {
	Count   int `json:"count"`
	Results []T `json:"results"`
	// There is one page only.
	Next     *string `json:"next"`
	Previous *string `json:"previous"`
}

type eventDefinition struct {
	Name       string    `json:"name"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

type propertyDefinition struct {
	Name string `json:"name"`
}

// EventDefinitions lists the names of a project's events, the most common first.
func (h *Handler) EventDefinitions(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	if _, err := parameters(r); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid_input", err.Error())
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		if h.postgres.Answering() {
			return nil, errUpgrading
		}
		names, err := h.events.EventNames(ctx, projectID, maxNames)
		response := definitionsResponse[eventDefinition]{Count: len(names), Results: []eventDefinition{}}
		for _, n := range names {
			response.Results = append(response.Results, eventDefinition{n.Name, n.LastSeen.UTC()})
		}
		return response, err
	})
}

// PropertyDefinitions lists the names of properties, the most common first. The parameter
// event_names is a JSON list, as in PostHog, and keeps those of these events.
func (h *Handler) PropertyDefinitions(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	events, err := eventNames(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid_input", err.Error())
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		if h.postgres.Answering() {
			return nil, errUpgrading
		}
		names, err := h.events.PropertyNames(ctx, projectID, events, maxNames)
		response := definitionsResponse[propertyDefinition]{Count: len(names), Results: []propertyDefinition{}}
		for _, n := range names {
			response.Results = append(response.Results, propertyDefinition{n})
		}
		return response, err
	})
}

func eventNames(r *http.Request) ([]string, error) {
	values, err := parameters(r, "event_names")
	if err != nil || !values.Has("event_names") {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal([]byte(values.Get("event_names")), &names); err != nil || len(names) == 0 || hasNUL(names...) {
		return nil, errors.New(`event_names must be a JSON list of names, such as ["signed_up"]`)
	}
	return names, nil
}

// parameters returns those in the URL, and an error if one is not known. Ignoring it would
// give a wrong list that looks right.
func parameters(r *http.Request, known ...string) (url.Values, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errors.New("the parameters in the URL are not valid")
	}
	for name := range values {
		if !slices.Contains(known, name) {
			return nil, fmt.Errorf("parameter %s is not supported", name)
		}
	}
	return values, nil
}
