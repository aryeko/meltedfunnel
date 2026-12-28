// Package query answers product questions over HTTP. It follows a subset of
// PostHog's query API: https://posthog.com/docs/api/query
package query

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Path is where the handler is served.
const Path = "/api/projects/{project_id}/query/{$}"

const (
	maxBodyBytes = 1 << 20
	timeout      = 60 * time.Second
)

// store answers the questions that Postgres can answer too.
type store interface {
	EventsPerDay(ctx context.Context, projectID int64, event string, from, to time.Time, filters []clickhouse.Filter) ([]postgres.Bucket, error)
	UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time, filters []clickhouse.Filter) ([]postgres.Bucket, error)
	TopValues(ctx context.Context, projectID int64, event, property string, from, to time.Time, filters []clickhouse.Filter, limit int) ([]postgres.ValueCount, error)
	UserTimeline(ctx context.Context, projectID int64, distinctID string, after, before time.Time, limit int) ([]postgres.Event, error)
}

// Handler answers query requests.
type Handler struct {
	postgres *postgres.Store
	events   *clickhouse.Store
	projects map[[sha256.Size]byte]int64
	running  chan struct{} // holds one value for each query that runs now
}

// NewHandler loads the projects once, so checking a key costs no query. Queries go to events,
// or to Postgres while that has events that are not copied yet. At most maxQueries run at
// once, which leaves CPU for storing events. Others wait.
func NewHandler(ctx context.Context, pg *postgres.Store, events *clickhouse.Store, maxQueries int) (*Handler, error) {
	projects, err := pg.ProjectsByReadKey(ctx)
	if err != nil {
		return nil, err
	}
	return &Handler{postgres: pg, events: events, projects: projects, running: make(chan struct{}, maxQueries)}, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid_input",
			"the body could not be read, or is over 1 MB")
		return
	}
	parsed, err := parse(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "invalid_input", err.Error())
		return
	}
	h.answer(w, r, func(ctx context.Context) (any, error) {
		switch q := parsed.(type) {
		case trend:
			return h.trend(ctx, projectID, q)
		case timeline:
			return h.timeline(ctx, projectID, q)
		case funnel:
			return h.funnel(ctx, projectID, q)
		case retention:
			return h.retention(ctx, projectID, q)
		}
		return nil, fmt.Errorf("no answer for a %T", parsed)
	})
}

// authorize returns the project in the path if the read key belongs to it. If not, it
// writes an error and returns false.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) (projectID int64, ok bool) {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	projectID, ok = h.projects[sha256.Sum256([]byte(key))]
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_error", "authentication_failed",
			"Authorization must be Bearer <read key>")
		return 0, false
	}
	if r.PathValue("project_id") != strconv.FormatInt(projectID, 10) {
		writeError(w, http.StatusForbidden, "authentication_error", "permission_denied",
			"the read key is for another project")
		return 0, false
	}
	return projectID, true
}

// answer runs a query when it is its turn, and writes the response or an error.
func (h *Handler) answer(w http.ResponseWriter, r *http.Request, query func(context.Context) (any, error)) {
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	var response any
	var err error
	select {
	case h.running <- struct{}{}:
		response, err = query(ctx)
		<-h.running
	case <-ctx.Done():
		err = ctx.Err()
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, response)
	// A database reports a cancelled query with its own error, so ask the context.
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "server_error", "query_timeout",
			"the query was stopped after "+timeout.String())
	case errors.Is(err, errUpgrading):
		writeError(w, http.StatusServiceUnavailable, "server_error", "upgrading",
			"this query works once all events from before the upgrade are copied")
	case errors.Is(err, clickhouse.ErrTooMuchMemory):
		slog.Warn("query stopped", "error", err)
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "query_memory_limit",
			"the query needs too much memory: try a shorter dateRange, or fewer or rarer events")
	default:
		slog.Error("query failed", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "error", "the query failed")
	}
}

// errUpgrading means that only ClickHouse can answer, and it does not have all events yet.
var errUpgrading = errors.New("events from before the upgrade are still being copied")

func (h *Handler) store() store {
	if h.postgres.Answering() {
		return beforeUpgrade{h.postgres}
	}
	return h.events
}

// beforeUpgrade is Postgres while it answers. It only has totals, which no filter can use.
type beforeUpgrade struct{ *postgres.Store }

func (s beforeUpgrade) EventsPerDay(ctx context.Context, projectID int64, event string, from, to time.Time, filters []clickhouse.Filter) ([]postgres.Bucket, error) {
	if len(filters) > 0 {
		return nil, errUpgrading
	}
	return s.Store.EventsPerDay(ctx, projectID, event, from, to)
}

func (s beforeUpgrade) UsersPerWeek(ctx context.Context, projectID int64, from, to time.Time, filters []clickhouse.Filter) ([]postgres.Bucket, error) {
	if len(filters) > 0 {
		return nil, errUpgrading
	}
	return s.Store.UsersPerWeek(ctx, projectID, from, to)
}

func (s beforeUpgrade) TopValues(ctx context.Context, projectID int64, event, property string, from, to time.Time, filters []clickhouse.Filter, limit int) ([]postgres.ValueCount, error) {
	if len(filters) > 0 {
		return nil, errUpgrading
	}
	return s.Store.TopValues(ctx, projectID, event, property, from, to, limit)
}

type trendResponse struct {
	Results []any `json:"results"`
	HasMore bool  `json:"hasMore"`
}

// series is a line: one number for each day or week.
type series struct {
	Label string   `json:"label"`
	Count int64    `json:"count"` // the sum of Data, as in PostHog, even for users
	Data  []int64  `json:"data"`
	Days  []string `json:"days"`
}

// total is one value of a breakdown. PostHog leaves its series fields empty.
type total struct {
	Label           string   `json:"label"`
	BreakdownValue  string   `json:"breakdown_value"`
	AggregatedValue int64    `json:"aggregated_value"`
	Count           int64    `json:"count"`
	Data            []int64  `json:"data"`
	Days            []string `json:"days"`
}

func (h *Handler) trend(ctx context.Context, projectID int64, q trend) (trendResponse, error) {
	if q.property != "" {
		return h.breakdown(ctx, projectID, q)
	}
	if q.users {
		buckets, err := h.store().UsersPerWeek(ctx, projectID, q.from, q.to, q.filters)
		daysSinceMonday := (int(q.from.Weekday()) + 6) % 7
		s := fill("All events", buckets, q.from.AddDate(0, 0, -daysSinceMonday), q.to, 7)
		return trendResponse{Results: []any{s}}, err
	}
	buckets, err := h.store().EventsPerDay(ctx, projectID, q.event, q.from, q.to, q.filters)
	return trendResponse{Results: []any{fill(q.event, buckets, q.from, q.to, 1)}}, err
}

// fill turns buckets into a series with a zero where there were no events.
func fill(label string, buckets []postgres.Bucket, from, to time.Time, stepDays int) series {
	counts := make(map[string]int64, len(buckets))
	for _, b := range buckets {
		counts[b.Start.UTC().Format(time.DateOnly)] = b.Count
	}
	s := series{Label: label}
	for day := from; day.Before(to); day = day.AddDate(0, 0, stepDays) {
		key := day.Format(time.DateOnly)
		s.Days = append(s.Days, key)
		s.Data = append(s.Data, counts[key])
		s.Count += counts[key]
	}
	return s
}

func (h *Handler) breakdown(ctx context.Context, projectID int64, q trend) (trendResponse, error) {
	// One extra row shows whether there are more.
	values, err := h.store().TopValues(ctx, projectID, q.event, q.property, q.from, q.to, q.filters, q.limit+1)
	response := trendResponse{Results: []any{}, HasMore: len(values) > q.limit}
	for _, v := range values[:min(len(values), q.limit)] {
		response.Results = append(response.Results,
			total{Label: v.Value, BreakdownValue: v.Value, AggregatedValue: v.Count})
	}
	return response, err
}

type timelineResponse struct {
	Columns []string `json:"columns"`
	Results [][]any  `json:"results"`
	HasMore bool     `json:"hasMore"`
	Limit   int      `json:"limit"`
	Offset  int      `json:"offset"`
}

func (h *Handler) timeline(ctx context.Context, projectID int64, q timeline) (timelineResponse, error) {
	ask := h.store().UserTimeline
	if q.person {
		if h.postgres.Answering() {
			return timelineResponse{}, errUpgrading
		}
		ask = h.events.PersonTimeline
	}
	events, err := ask(ctx, projectID, q.distinctID, q.after, q.before, q.limit+1)
	response := timelineResponse{Columns: q.columns, Results: [][]any{}, HasMore: len(events) > q.limit, Limit: q.limit}
	for _, e := range events[:min(len(events), q.limit)] {
		values := map[string]any{
			"uuid":        e.UUID,
			"event":       e.Name,
			"distinct_id": e.DistinctID,
			"timestamp":   e.Timestamp.UTC(),
			"properties":  jsontext.Value(e.Properties),
		}
		row := make([]any, len(q.columns))
		for i, column := range q.columns {
			row[i] = values[column]
		}
		response.Results = append(response.Results, row)
	}
	return response, err
}

type funnelResponse struct {
	Results []funnelStep `json:"results"`
}

// funnelStep says how many people did this step and all steps before it.
type funnelStep struct {
	ActionID string `json:"action_id"` // the event, as in PostHog
	Name     string `json:"name"`
	Order    int    `json:"order"`
	Count    int64  `json:"count"`
	Type     string `json:"type"`
}

func (h *Handler) funnel(ctx context.Context, projectID int64, q funnel) (funnelResponse, error) {
	if h.postgres.Answering() {
		return funnelResponse{}, errUpgrading
	}
	reached, err := h.events.Funnel(ctx, projectID, q.steps, q.window, q.from, q.to, q.filters)
	response := funnelResponse{}
	for i, people := range reached {
		response.Results = append(response.Results,
			funnelStep{ActionID: q.steps[i], Name: q.steps[i], Order: i, Count: people, Type: "events"})
	}
	return response, err
}

type retentionResponse struct {
	Results []cohort `json:"results"`
}

// cohort is the people who did an event for the first time in one week. The first value is
// their number, and the next ones say how many of them came back one week later, and so on.
type cohort struct {
	Label  string        `json:"label"`
	Date   time.Time     `json:"date"`
	Values []cohortValue `json:"values"`
}

type cohortValue struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

func (h *Handler) retention(ctx context.Context, projectID int64, q retention) (retentionResponse, error) {
	if h.postgres.Answering() {
		return retentionResponse{}, errUpgrading
	}
	table, err := h.events.Retention(ctx, projectID, q.event, q.from, q.to, q.filters)
	response := retentionResponse{}
	for i, counts := range table {
		c := cohort{Label: week(i), Date: q.from.AddDate(0, 0, 7*i)}
		for k, people := range counts[:min(len(counts), q.weeks)] {
			c.Values = append(c.Values, cohortValue{Label: week(k), Count: people})
		}
		response.Results = append(response.Results, c)
	}
	return response, err
}

func week(i int) string { return "Week " + strconv.Itoa(i) }

func writeError(w http.ResponseWriter, status int, kind, code, detail string) {
	writeJSON(w, status, map[string]any{"type": kind, "code": code, "detail": detail, "attr": nil})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.MarshalWrite(w, body); err != nil {
		slog.Debug("response not sent", "error", err)
	}
}
