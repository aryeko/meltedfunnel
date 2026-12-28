package query

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/api"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	maxDays         = 3660 // ten years, so one request cannot ask for millions of buckets
	maxBreakdown    = 100
	maxEvents       = 100
	maxOffset       = 100_000
	maxFilters      = 20
	defaultInterval = "day"
	displayTotals   = "ActionsBarValue"

	defaultWindow     = 14 // days, as in PostHog
	maxWindow         = 366 * 24 * time.Hour
	defaultWeeks      = 8 // of retention, as in PostHog
	maxRetentionWeeks = 53
)

// The accepted part of PostHog's query schema. Any other field is rejected:
// ignoring a filter would return a wrong number that looks right.
type (
	dateRange struct {
		From string `json:"date_from"`
		To   string `json:"date_to"`
	}

	// propertyFilter keeps events by a property or, in an EventsQuery, by their distinct_id.
	propertyFilter struct {
		Key      string `json:"key"`
		Type     string `json:"type"`
		Operator string `json:"operator"`
		Value    string `json:"value"`
	}

	trendsQuery struct {
		Kind      string    `json:"kind"`
		Interval  string    `json:"interval"`
		DateRange dateRange `json:"dateRange"`
		Series    []struct {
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
		Properties []propertyFilter `json:"properties"`
	}

	eventsQuery struct {
		Kind       string           `json:"kind"`
		Select     []string         `json:"select"`
		Properties []propertyFilter `json:"properties"`
		After      string           `json:"after"`
		Before     string           `json:"before"`
		OrderBy    []string         `json:"orderBy"`
		Limit      *int             `json:"limit"`
		Offset     int              `json:"offset"`
		PersonID   string           `json:"personId"`
		Event      string           `json:"event"`
	}

	funnelsQuery struct {
		Kind      string    `json:"kind"`
		DateRange dateRange `json:"dateRange"`
		Series    []struct {
			Kind  string `json:"kind"`
			Event string `json:"event"`
		} `json:"series"`
		Filter struct {
			Window    *int   `json:"funnelWindowInterval"`
			Unit      string `json:"funnelWindowIntervalUnit"`
			OrderType string `json:"funnelOrderType"`
			VizType   string `json:"funnelVizType"`
		} `json:"funnelsFilter"`
		Properties []propertyFilter `json:"properties"`
	}

	retentionQuery struct {
		Kind      string    `json:"kind"`
		DateRange dateRange `json:"dateRange"`
		Filter    struct {
			Period    string          `json:"period"`
			Intervals *int            `json:"totalIntervals"`
			Type      string          `json:"retentionType"`
			Target    retentionEntity `json:"targetEntity"`
			Returning retentionEntity `json:"returningEntity"`
		} `json:"retentionFilter"`
		Properties []propertyFilter `json:"properties"`
	}

	retentionEntity struct {
		ID   *string `json:"id"`
		Type string  `json:"type"`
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
	filters  []clickhouse.Filter
}

// timeline is a checked EventsQuery.
type timeline struct {
	columns []string
	clickhouse.Timeline
}

// funnel is a checked FunnelsQuery.
type funnel struct {
	steps    []string
	window   time.Duration
	from, to time.Time // from <= timestamp < to
	filters  []clickhouse.Filter
}

// retention is a checked RetentionQuery.
type retention struct {
	event    string
	weeks    int       // the most weeks to return for each row
	from, to time.Time // Mondays
	filters  []clickhouse.Filter
}

// parse returns one of the checked queries, and whether its answer must not come from the cache.
func parse(body []byte) (query any, fresh bool, err error) {
	var envelope struct {
		Query   jsontext.Value `json:"query"`
		Refresh string         `json:"refresh"`
	}
	if err := api.Decode(body, &envelope); err != nil {
		return nil, false, err
	}
	switch envelope.Refresh {
	case "", "blocking":
	case "force_blocking":
		fresh = true
	default:
		return nil, false, errors.New("refresh must be blocking or force_blocking")
	}
	query, err = parseQuery(envelope.Query)
	return query, fresh, err
}

func parseQuery(body jsontext.Value) (any, error) {
	var node struct {
		Kind string `json:"kind"`
	}
	if body.Kind() != '{' {
		return nil, errors.New("query must be an object")
	}
	if err := json.Unmarshal(body, &node); err != nil {
		return nil, api.Describe(err)
	}
	switch node.Kind {
	case "TrendsQuery":
		var q trendsQuery
		if err := api.Decode(body, &q); err != nil {
			return nil, err
		}
		return q.check()
	case "EventsQuery":
		var q eventsQuery
		if err := api.Decode(body, &q); err != nil {
			return nil, err
		}
		return q.check()
	case "FunnelsQuery":
		var q funnelsQuery
		if err := api.Decode(body, &q); err != nil {
			return nil, err
		}
		return q.check()
	case "RetentionQuery":
		var q retentionQuery
		if err := api.Decode(body, &q); err != nil {
			return nil, err
		}
		return q.check()
	}
	return nil, errors.New("query.kind must be TrendsQuery, EventsQuery, FunnelsQuery or RetentionQuery")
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

	var err error
	if t.filters, err = checkFilters(q.Properties); err != nil {
		return t, err
	}
	t.from, t.to, err = q.DateRange.check()
	return t, err
}

func checkFilters(properties []propertyFilter) ([]clickhouse.Filter, error) {
	if len(properties) > maxFilters {
		return nil, fmt.Errorf("properties can hold at most %d filters", maxFilters)
	}
	var filters []clickhouse.Filter
	for _, p := range properties {
		if p.Type != "event" || p.Key == "" || p.Value == "" || hasNUL(p.Key, p.Value) {
			return nil, errors.New("each filter in properties needs type event, a key and a value")
		}
		if p.Operator != "exact" && p.Operator != "is_not" {
			return nil, errors.New("the operator of a filter must be exact or is_not")
		}
		filters = append(filters, clickhouse.Filter{Property: p.Key, Value: p.Value, Not: p.Operator == "is_not"})
	}
	return filters, nil
}

// check returns the first midnight of the range and the one after its last day.
func (r *dateRange) check() (from, to time.Time, err error) {
	from, errFrom := time.Parse(time.DateOnly, r.From)
	to, errTo := time.Parse(time.DateOnly, r.To)
	if errFrom != nil || errTo != nil {
		return from, to, errors.New("dateRange needs date_from and date_to as YYYY-MM-DD, in UTC")
	}
	to = to.AddDate(0, 0, 1) // date_to includes its whole day
	if !from.Before(to) || to.Sub(from) > maxDays*24*time.Hour {
		return from, to, fmt.Errorf("dateRange must cover 1 to %d days", maxDays)
	}
	return from, to, nil
}

var windowUnits = map[string]time.Duration{"second": time.Second, "minute": time.Minute, "hour": time.Hour,
	"day": 24 * time.Hour, "week": 7 * 24 * time.Hour}

func (q *funnelsQuery) check() (funnel, error) {
	var f funnel
	if len(q.Series) < 2 || len(q.Series) > clickhouse.MaxFunnelSteps {
		return f, fmt.Errorf("series must hold 2 to %d steps", clickhouse.MaxFunnelSteps)
	}
	for _, step := range q.Series {
		if step.Kind != "EventsNode" || step.Event == "" || hasNUL(step.Event) {
			return f, errors.New("each step must be an EventsNode with an event name")
		}
		f.steps = append(f.steps, step.Event)
	}
	if t := q.Filter.OrderType; t != "" && t != "ordered" {
		return f, errors.New("funnelOrderType must be ordered")
	}
	if t := q.Filter.VizType; t != "" && t != "steps" {
		return f, errors.New("funnelVizType must be steps")
	}
	n, unit := defaultWindow, cmp.Or(q.Filter.Unit, "day")
	if q.Filter.Window != nil {
		n = *q.Filter.Window
	}
	size, ok := windowUnits[unit]
	if !ok {
		return f, errors.New("funnelWindowIntervalUnit must be second, minute, hour, day or week")
	}
	if n < 1 || n > int(maxWindow/size) {
		return f, errors.New("funnelWindowInterval must be at least 1 and at most 366 days")
	}
	f.window = time.Duration(n) * size
	var err error
	if f.filters, err = checkFilters(q.Properties); err != nil {
		return f, err
	}
	f.from, f.to, err = q.DateRange.check()
	return f, err
}

func (q *retentionQuery) check() (retention, error) {
	r := retention{weeks: defaultWeeks}
	f := q.Filter
	if f.Period != "Week" {
		return r, errors.New("retentionFilter.period must be Week")
	}
	if f.Type != "retention_first_ever_occurrence" {
		return r, errors.New("retentionType must be retention_first_ever_occurrence")
	}
	if f.Target.Type != "events" || f.Target.ID == nil || *f.Target.ID == "" || hasNUL(*f.Target.ID) {
		return r, errors.New("targetEntity needs type events and an event name as id")
	}
	r.event = *f.Target.ID
	if f.Returning.Type != "events" || f.Returning.ID != nil {
		return r, errors.New("returningEntity needs type events and id null, for any event")
	}
	if f.Intervals != nil {
		r.weeks = *f.Intervals
	}
	if r.weeks < 1 || r.weeks > maxRetentionWeeks {
		return r, fmt.Errorf("totalIntervals must be from 1 to %d", maxRetentionWeeks)
	}
	var err error
	if r.filters, err = checkFilters(q.Properties); err != nil {
		return r, err
	}
	from, to, err := q.DateRange.check()
	if err != nil {
		return r, err
	}
	// The whole first week counts, but not a last week that date_to cuts short.
	r.from, r.to = postgres.WeekOf(from), postgres.WeekOf(to)
	if !r.from.Before(r.to) {
		return r, errors.New("dateRange must include the end of a week, a Sunday")
	}
	return r, nil
}

func isTotal(math string) bool { return math == "" || math == "total" }

var columns = []string{"uuid", "event", "distinct_id", "timestamp", "properties"}

func (q *eventsQuery) check() (timeline, error) {
	t := timeline{q.Select, clickhouse.Timeline{Event: q.Event, Limit: maxEvents}}
	if len(q.Select) == 0 {
		return t, errors.New("select must list at least one column")
	}
	for _, c := range q.Select {
		if !slices.Contains(columns, c) {
			return t, fmt.Errorf("select accepts only %s", strings.Join(columns, ", "))
		}
	}
	switch {
	case q.PersonID != "":
		if len(q.Properties) > 0 || hasNUL(q.PersonID) {
			return t, errors.New("personId is any distinct_id of the person, and takes no other filter")
		}
		t.ID, t.Person = q.PersonID, true
	case len(q.Properties) > 1:
		return t, errors.New("properties can hold only one filter, on distinct_id")
	case len(q.Properties) == 1:
		f := q.Properties[0]
		if f.Key != "distinct_id" || f.Type != "event_metadata" || f.Operator != "exact" || f.Value == "" || hasNUL(f.Value) {
			return t, errors.New("the filter must be an event_metadata filter: distinct_id exact <value>")
		}
		t.ID = f.Value
	}
	if hasNUL(q.Event) {
		return t, errors.New("names cannot hold a NUL character")
	}
	if q.OrderBy != nil {
		t.OldestFirst = slices.Equal(q.OrderBy, []string{"timestamp ASC"})
		if !t.OldestFirst && !slices.Equal(q.OrderBy, []string{"timestamp DESC"}) {
			return t, errors.New(`orderBy must be ["timestamp DESC"] or ["timestamp ASC"]`)
		}
	}
	if q.Limit != nil {
		t.Limit = *q.Limit
	}
	if t.Limit < 1 || t.Limit > maxEvents {
		return t, fmt.Errorf("limit must be from 1 to %d", maxEvents)
	}
	if t.Offset = q.Offset; t.Offset < 0 || t.Offset > maxOffset {
		return t, fmt.Errorf("offset must be from 0 to %d; to go on from there, move before or after", maxOffset)
	}
	// PostHog defaults to the last 24 hours. Asking for both keeps an answer from
	// depending on when the query ran.
	var errAfter, errBefore error
	t.After, errAfter = time.Parse(time.RFC3339, q.After)
	t.Before, errBefore = time.Parse(time.RFC3339, q.Before)
	if errAfter != nil || errBefore != nil || !t.After.Before(t.Before) {
		return t, errors.New("after and before must be RFC 3339 timestamps, in that order")
	}
	return t, nil
}

func hasNUL(values ...string) bool {
	return slices.ContainsFunc(values, func(s string) bool { return strings.Contains(s, "\x00") })
}
