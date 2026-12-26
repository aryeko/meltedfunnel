package query

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxDays         = 3660 // ten years, so one request cannot ask for millions of buckets
	maxBreakdown    = 100
	maxEvents       = 100
	defaultInterval = "day"
	displayTotals   = "ActionsBarValue"
)

// The accepted part of PostHog's query schema. Any other field is rejected:
// ignoring a filter would return a wrong number that looks right.
type (
	trendsQuery struct {
		Kind      string `json:"kind"`
		Interval  string `json:"interval"`
		DateRange struct {
			From string `json:"date_from"`
			To   string `json:"date_to"`
		} `json:"dateRange"`
		Series []struct {
			Kind  string  `json:"kind"`
			Event *string `json:"event"`
			Math  string  `json:"math"`
		} `json:"series"`
		TrendsFilter struct {
			Display string `json:"display"`
		} `json:"trendsFilter"`
		Breakdown *struct {
			Property  string `json:"breakdown"`
			Type      string `json:"breakdown_type"`
			Limit     int    `json:"breakdown_limit"`
			HideOther bool   `json:"breakdown_hide_other_aggregation"`
		} `json:"breakdownFilter"`
	}

	eventsQuery struct {
		Kind       string   `json:"kind"`
		Select     []string `json:"select"`
		Properties []struct {
			Key      string `json:"key"`
			Type     string `json:"type"`
			Operator string `json:"operator"`
			Value    string `json:"value"`
		} `json:"properties"`
		After   string   `json:"after"`
		Before  string   `json:"before"`
		OrderBy []string `json:"orderBy"`
		Limit   *int     `json:"limit"`
	}
)

// trend is a checked TrendsQuery. Exactly one of its three forms applies:
// a property is set for a breakdown, users for weekly users, neither for a trend.
type trend struct {
	event    string
	users    bool
	property string
	limit    int
	from, to time.Time // from <= timestamp < to
}

// timeline is a checked EventsQuery.
type timeline struct {
	columns       []string
	distinctID    string
	after, before time.Time // after < timestamp < before
	limit         int
}

// parse returns a trend or a timeline.
func parse(body []byte) (any, error) {
	var envelope struct {
		Query jsontext.Value `json:"query"`
	}
	if err := decode(body, &envelope); err != nil {
		return nil, err
	}
	var node struct {
		Kind string `json:"kind"`
	}
	if envelope.Query.Kind() != '{' {
		return nil, errors.New("query must be an object")
	}
	if err := json.Unmarshal(envelope.Query, &node); err != nil {
		return nil, describe(err)
	}
	switch node.Kind {
	case "TrendsQuery":
		var q trendsQuery
		if err := decode(envelope.Query, &q); err != nil {
			return nil, err
		}
		return q.check()
	case "EventsQuery":
		var q eventsQuery
		if err := decode(envelope.Query, &q); err != nil {
			return nil, err
		}
		return q.check()
	}
	return nil, errors.New("query.kind must be TrendsQuery or EventsQuery")
}

func (q *trendsQuery) check() (trend, error) {
	var t trend
	if len(q.Series) != 1 || q.Series[0].Kind != "EventsNode" {
		return t, errors.New("series must hold exactly one EventsNode")
	}
	series := q.Series[0]
	if series.Event != nil {
		t.event = *series.Event
	}
	if q.Interval == "" {
		q.Interval = defaultInterval
	}
	switch {
	case q.Breakdown != nil:
		b := q.Breakdown
		if q.TrendsFilter.Display != displayTotals {
			return t, fmt.Errorf("a breakdown needs trendsFilter.display %s", displayTotals)
		}
		if b.Property == "" || b.Type != "" && b.Type != "event" {
			return t, errors.New("breakdownFilter must name one event property")
		}
		if b.Limit < 1 || b.Limit > maxBreakdown {
			return t, fmt.Errorf("breakdown_limit must be from 1 to %d", maxBreakdown)
		}
		// PostHog adds an "other" row unless told not to. There is none here.
		if !b.HideOther {
			return t, errors.New("breakdown_hide_other_aggregation must be true")
		}
		if !isTotal(series.Math) || t.event == "" {
			return t, errors.New("a breakdown needs math total and an event name")
		}
		t.property, t.limit = b.Property, b.Limit
	case q.TrendsFilter.Display != "" && q.TrendsFilter.Display != "ActionsLineGraph":
		return t, errors.New("trendsFilter.display must be ActionsLineGraph without a breakdown")
	case series.Math == "dau":
		if q.Interval != "week" || series.Event != nil {
			return t, errors.New("math dau needs interval week and event null")
		}
		t.users = true
	case isTotal(series.Math):
		if q.Interval != "day" || t.event == "" {
			return t, errors.New("math total needs interval day and an event name")
		}
	default:
		return t, errors.New("math must be total or dau")
	}
	if hasNUL(t.event, t.property) {
		return t, errors.New("names cannot hold a NUL character")
	}

	from, errFrom := time.Parse(time.DateOnly, q.DateRange.From)
	to, errTo := time.Parse(time.DateOnly, q.DateRange.To)
	if errFrom != nil || errTo != nil {
		return t, errors.New("dateRange needs date_from and date_to as YYYY-MM-DD, in UTC")
	}
	t.from, t.to = from, to.AddDate(0, 0, 1) // date_to includes its whole day
	if !t.from.Before(t.to) || t.to.Sub(t.from) > maxDays*24*time.Hour {
		return t, fmt.Errorf("dateRange must cover 1 to %d days", maxDays)
	}
	return t, nil
}

func isTotal(math string) bool { return math == "" || math == "total" }

var columns = []string{"uuid", "event", "distinct_id", "timestamp", "properties"}

func (q *eventsQuery) check() (timeline, error) {
	t := timeline{columns: q.Select, limit: maxEvents}
	if len(q.Select) == 0 {
		return t, errors.New("select must list at least one column")
	}
	for _, c := range q.Select {
		if !slices.Contains(columns, c) {
			return t, fmt.Errorf("select accepts only %s", strings.Join(columns, ", "))
		}
	}
	if len(q.Properties) != 1 {
		return t, errors.New("properties must hold exactly one filter, on distinct_id")
	}
	f := q.Properties[0]
	if f.Key != "distinct_id" || f.Type != "event_metadata" || f.Operator != "exact" || f.Value == "" || hasNUL(f.Value) {
		return t, errors.New("the filter must be an event_metadata filter: distinct_id exact <value>")
	}
	t.distinctID = f.Value
	if q.OrderBy != nil && !slices.Equal(q.OrderBy, []string{"timestamp DESC"}) {
		return t, errors.New(`orderBy must be ["timestamp DESC"]`)
	}
	if q.Limit != nil {
		t.limit = *q.Limit
	}
	if t.limit < 1 || t.limit > maxEvents {
		return t, fmt.Errorf("limit must be from 1 to %d", maxEvents)
	}
	// PostHog defaults to the last 24 hours. Asking for both keeps an answer from
	// depending on when the query ran.
	var errAfter, errBefore error
	t.after, errAfter = time.Parse(time.RFC3339, q.After)
	t.before, errBefore = time.Parse(time.RFC3339, q.Before)
	if errAfter != nil || errBefore != nil || !t.after.Before(t.before) {
		return t, errors.New("after and before must be RFC 3339 timestamps, in that order")
	}
	return t, nil
}

func hasNUL(values ...string) bool {
	return slices.ContainsFunc(values, func(s string) bool { return strings.Contains(s, "\x00") })
}

func decode(data []byte, into any) error {
	return describe(json.Unmarshal(data, into, json.RejectUnknownMembers(true)))
}

// describe turns a decoding error into one that names the field, not the Go type.
func describe(err error) error {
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
