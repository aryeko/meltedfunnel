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

	"github.com/aryeko/meltedfunnel/internal/api"
)

// Where the names of events and properties are served, to offer them in lists, and people. They follow
// PostHog's API, but give all results at once.
const (
	EventDefinitionsPath    = "/api/projects/{project_id}/event_definitions/{$}"
	PropertyDefinitionsPath = "/api/projects/{project_id}/property_definitions/{$}"
	PersonsPath             = "/api/projects/{project_id}/persons/{$}"
)

// maxNames keeps a list readable if someone puts IDs in names.
const maxNames = 1000

type listResponse[T any] struct {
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
	projectID, err := h.access.Reader(r)
	if err != nil {
		api.WriteError(w, err)
		return
	}
	if _, err := parameters(r); err != nil {
		api.WriteError(w, api.Invalid(err.Error()))
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		if h.postgres.Answering() {
			return nil, errUpgrading
		}
		names, err := h.events.EventNames(ctx, projectID, maxNames)
		response := listResponse[eventDefinition]{Count: len(names), Results: []eventDefinition{}}
		for _, n := range names {
			response.Results = append(response.Results, eventDefinition{n.Name, n.LastSeen.UTC()})
		}
		return response, err
	})
}

// PropertyDefinitions lists the names of properties, the most common first. The parameter
// event_names is a JSON list, as in PostHog, and keeps those of these events.
func (h *Handler) PropertyDefinitions(w http.ResponseWriter, r *http.Request) {
	projectID, err := h.access.Reader(r)
	if err != nil {
		api.WriteError(w, err)
		return
	}
	events, err := eventNames(r)
	if err != nil {
		api.WriteError(w, api.Invalid(err.Error()))
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		if h.postgres.Answering() {
			return nil, errUpgrading
		}
		names, err := h.events.PropertyNames(ctx, projectID, events, maxNames)
		response := listResponse[propertyDefinition]{Count: len(names), Results: []propertyDefinition{}}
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

type person struct {
	// The first one is the person's own: the known ID, if they have logged in.
	DistinctIDs []string  `json:"distinct_ids"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
	EventCount  uint64    `json:"event_count"`
}

// Persons finds the person that an ID belongs to. The list has one person or none.
func (h *Handler) Persons(w http.ResponseWriter, r *http.Request) {
	projectID, err := h.access.Reader(r)
	if err != nil {
		api.WriteError(w, err)
		return
	}
	values, err := parameters(r, "distinct_id")
	id := values.Get("distinct_id")
	if err == nil && (id == "" || hasNUL(id)) {
		err = errors.New("distinct_id must be any ID of the person")
	}
	if err != nil {
		api.WriteError(w, api.Invalid(err.Error()))
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		if h.postgres.Answering() {
			return nil, errUpgrading
		}
		ids, err := h.events.PersonIDs(ctx, projectID, id)
		response := listResponse[person]{Results: []person{}}
		if err != nil || len(ids) == 0 {
			return response, err
		}
		p := person{FirstSeenAt: ids[0].FirstSeen, LastSeenAt: ids[0].LastSeen}
		for _, i := range ids {
			p.DistinctIDs = append(p.DistinctIDs, i.DistinctID)
			p.EventCount += i.Events
			if i.FirstSeen.Before(p.FirstSeenAt) {
				p.FirstSeenAt = i.FirstSeen
			}
			if i.LastSeen.After(p.LastSeenAt) {
				p.LastSeenAt = i.LastSeen
			}
		}
		response.Count, response.Results = 1, append(response.Results, p)
		return response, nil
	})
}
