// Package workspace is the API for what the admin sets up: projects, keys, boards and
// charts. It follows a subset of PostHog's API, where boards are dashboards and charts are
// insights.
package workspace

import (
	"crypto/rand"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aryeko/meltedfunnel/internal/access"
	"github.com/aryeko/meltedfunnel/internal/api"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/query"
)

const (
	maxNameLength = 200
	maxCharts     = 50 // on one board
)

// Handler answers requests from the admin, and those that delete people.
type Handler struct {
	store  *postgres.Store
	access *access.Access
}

// NewHandler returns a handler. New and revoked keys count at once in the keys of a.
func NewHandler(store *postgres.Store, a *access.Access) *Handler { return &Handler{store, a} }

// answer returns the status and the body of a response, which may be nil.
type answer func(h *Handler, r *http.Request, body func(any) error) (int, any, error)

// Register adds all paths to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	const project = "/api/projects/{project_id}"
	for pattern, f := range map[string]answer{
		"GET /api/projects/{$}":  listProjects,
		"POST /api/projects/{$}": createProject,

		"GET " + project + "/keys/{$}":         listKeys,
		"POST " + project + "/keys/{$}":        createKey,
		"DELETE " + project + "/keys/{id}/{$}": revokeKey,

		"GET " + project + "/dashboards/{$}":         listBoards,
		"POST " + project + "/dashboards/{$}":        createBoard,
		"GET " + project + "/dashboards/{id}/{$}":    getBoard,
		"PATCH " + project + "/dashboards/{id}/{$}":  updateBoard,
		"DELETE " + project + "/dashboards/{id}/{$}": deleteBoard,

		"POST " + project + "/insights/{$}":        createChart,
		"GET " + project + "/insights/{id}/{$}":    getChart,
		"PATCH " + project + "/insights/{id}/{$}":  updateChart,
		"DELETE " + project + "/insights/{id}/{$}": deleteChart,
	} {
		mux.Handle(pattern, h.access.Admin(h.serve(f)))
	}
	for pattern, f := range map[string]answer{
		"POST " + project + "/persons/bulk_delete/{$}":    deletePeople,
		"GET " + project + "/persons/deletion_status/{$}": listDeletions,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if _, err := h.access.Deleter(r); err != nil {
				api.WriteError(w, err)
				return
			}
			h.serve(f)(w, r)
		})
	}
}

func (h *Handler) serve(f answer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, body, err := f(h, r, func(into any) error { return api.Read(w, r, into) })
		switch {
		case errors.Is(err, postgres.ErrNotFound):
			api.WriteError(w, api.NotFound("project, key, board or chart"))
		case err != nil:
			api.WriteError(w, err)
		case body == nil:
			w.WriteHeader(status)
		default:
			api.Write(w, status, body)
		}
	}
}

type list[T any] struct {
	Count   int `json:"count"`
	Results []T `json:"results"`
	// There is one page only.
	Next     *string `json:"next"`
	Previous *string `json:"previous"`
}

func listOf[From, To any](from []From, convert func(From) To) list[To] {
	l := list[To]{Count: len(from), Results: make([]To, len(from))}
	for i, f := range from {
		l.Results[i] = convert(f)
	}
	return l
}

type project struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	IsDemo bool   `json:"is_demo"`
	// The first day that is kept, only if older events were deleted.
	EventsFrom string `json:"events_from,omitempty"`
	APIToken   string `json:"api_token,omitempty"` // the write key, only when it is new
}

func listProjects(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	from, err := h.store.EventsFrom(r.Context())
	if err != nil {
		return 0, nil, err
	}
	first := ""
	if from.Year() > 1 {
		first = from.Format(time.DateOnly)
	}
	projects, err := h.store.Projects(r.Context())
	return http.StatusOK, listOf(projects, func(p postgres.Project) project {
		return project{ID: p.ID, Name: p.Name, IsDemo: p.Demo, EventsFrom: first}
	}), err
}

func createProject(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	name, err := checkName(in.Name)
	if err != nil {
		return 0, nil, err
	}
	token := newKey(postgres.WriteKey)
	p, err := h.store.CreateProject(r.Context(), name, token)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusCreated, project{ID: p.ID, Name: p.Name, APIToken: token}, h.access.Keys.Changed(r.Context())
}

func newKey(kind postgres.KeyKind) string { return "mf_" + string(kind) + "_" + rand.Text() }

type key struct {
	ID        int64            `json:"id"`
	Kind      postgres.KeyKind `json:"kind"`
	Name      string           `json:"name"`
	Hint      string           `json:"hint"` // the last characters of the key
	CreatedAt time.Time        `json:"created_at"`
	Value     string           `json:"value,omitempty"` // only when it is new
}

func showKey(k postgres.Key) key {
	return key{ID: k.ID, Kind: k.Kind, Name: k.Name, Hint: k.Hint, CreatedAt: k.CreatedAt.UTC()}
}

func listKeys(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	keys, err := h.store.Keys(r.Context(), id(r, "project_id"))
	return http.StatusOK, listOf(keys, showKey), err
}

func createKey(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in struct {
		Kind postgres.KeyKind `json:"kind"`
		Name string           `json:"name"`
	}
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	name, err := checkName(in.Name)
	if err != nil {
		return 0, nil, err
	}
	if in.Kind != postgres.WriteKey && in.Kind != postgres.ReadKey && in.Kind != postgres.DeleteKey {
		return 0, nil, api.Invalid("kind must be write, read or delete")
	}
	p, err := h.store.Project(r.Context(), id(r, "project_id"))
	if err != nil {
		return 0, nil, err
	}
	if p.Demo && in.Kind == postgres.WriteKey {
		return 0, nil, api.Invalid("the demo project takes no events, so it has no write keys")
	}
	value := newKey(in.Kind)
	k, err := h.store.CreateKey(r.Context(), p.ID, in.Kind, name, value)
	if err != nil {
		return 0, nil, err
	}
	created := showKey(k)
	created.Value = value
	return http.StatusCreated, created, h.access.Keys.Changed(r.Context())
}

func revokeKey(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	revoked := h.store.RevokeKey(r.Context(), id(r, "project_id"), id(r, "id"))
	// Also after an error: the key may be revoked by now, or by an earlier try that got no further.
	if err := h.access.Keys.Changed(r.Context()); err != nil {
		return 0, nil, err
	}
	return http.StatusNoContent, nil, revoked
}

type (
	board struct {
		ID      int64          `json:"id"`
		Name    string         `json:"name"`
		Filters jsontext.Value `json:"filters"`
		Tiles   []tile         `json:"tiles,omitzero"` // not in lists
	}
	tile struct {
		Insight chart `json:"insight"`
	}
	chart struct {
		ID         int64          `json:"id,omitzero"`
		Name       string         `json:"name"`
		Query      jsontext.Value `json:"query"`
		Dashboards []int64        `json:"dashboards,omitzero"` // always one
	}
)

func showBoard(b postgres.Board) board {
	return board{ID: b.ID, Name: b.Name, Filters: b.Filters}
}

func showChart(c postgres.Chart) chart {
	return chart{ID: c.ID, Name: c.Name, Query: c.Query, Dashboards: []int64{c.BoardID}}
}

// check returns the board to store.
func (b *board) check() (stored postgres.Board, err error) {
	if stored.Name, err = checkName(b.Name); err != nil {
		return stored, err
	}
	if stored.Filters, err = query.CheckFilters(b.Filters); err != nil {
		return stored, api.Invalid("filters: " + err.Error())
	}
	if len(b.Tiles) > maxCharts {
		return stored, tooManyCharts()
	}
	for _, t := range b.Tiles {
		c, err := t.Insight.check()
		if err != nil {
			return stored, err
		}
		stored.Charts = append(stored.Charts, c)
	}
	return stored, nil
}

func (c *chart) check() (stored postgres.Chart, err error) {
	if stored.Name, err = checkName(c.Name); err != nil {
		return stored, err
	}
	if err := query.CheckSaved(c.Query); err != nil {
		return stored, api.Invalid(err.Error())
	}
	stored.Query = c.Query
	return stored, nil
}

func tooManyCharts() error {
	return api.Invalid(fmt.Sprintf("a board can have at most %d charts", maxCharts))
}

func listBoards(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	boards, err := h.store.Boards(r.Context(), id(r, "project_id"))
	return http.StatusOK, listOf(boards, showBoard), err
}

func getBoard(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	return h.board(r, http.StatusOK, id(r, "id"))
}

func (h *Handler) board(r *http.Request, status int, boardID int64) (int, any, error) {
	b, err := h.store.Board(r.Context(), id(r, "project_id"), boardID)
	if err != nil {
		return 0, nil, err
	}
	shown := showBoard(b)
	shown.Tiles = []tile{}
	for _, c := range b.Charts {
		shown.Tiles = append(shown.Tiles, tile{showChart(c)})
	}
	return status, shown, nil
}

func createBoard(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in board
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	b, err := in.check()
	if err != nil {
		return 0, nil, err
	}
	p, err := h.store.Project(r.Context(), id(r, "project_id"))
	if err != nil {
		return 0, nil, err
	}
	created, err := h.store.CreateBoard(r.Context(), p.ID, b)
	if err != nil {
		return 0, nil, err
	}
	return h.board(r, http.StatusCreated, created)
}

func updateBoard(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in struct {
		Name    *string        `json:"name"`
		Filters jsontext.Value `json:"filters"`
	}
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	b := postgres.Board{ID: id(r, "id")}
	var err error
	if in.Name != nil {
		if b.Name, err = checkName(*in.Name); err != nil {
			return 0, nil, err
		}
	}
	if in.Filters != nil {
		if b.Filters, err = query.CheckFilters(in.Filters); err != nil {
			return 0, nil, api.Invalid("filters: " + err.Error())
		}
	}
	if err := h.store.UpdateBoard(r.Context(), id(r, "project_id"), b); err != nil {
		return 0, nil, err
	}
	return h.board(r, http.StatusOK, b.ID)
}

func deleteBoard(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	return http.StatusNoContent, nil, h.store.DeleteBoard(r.Context(), id(r, "project_id"), id(r, "id"))
}

func getChart(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	return h.chart(r, http.StatusOK, id(r, "id"))
}

func (h *Handler) chart(r *http.Request, status int, chartID int64) (int, any, error) {
	c, err := h.store.Chart(r.Context(), id(r, "project_id"), chartID)
	return status, showChart(c), err
}

func createChart(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in chart
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	c, err := in.check()
	if err != nil {
		return 0, nil, err
	}
	if len(in.Dashboards) != 1 {
		return 0, nil, api.Invalid("dashboards must hold the ID of exactly one board")
	}
	c.BoardID = in.Dashboards[0]
	b, err := h.store.Board(r.Context(), id(r, "project_id"), c.BoardID)
	if err != nil {
		return 0, nil, err
	}
	if len(b.Charts) >= maxCharts {
		return 0, nil, tooManyCharts()
	}
	created, err := h.store.CreateChart(r.Context(), id(r, "project_id"), c)
	if err != nil {
		return 0, nil, err
	}
	return h.chart(r, http.StatusCreated, created)
}

func updateChart(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in struct {
		Name  *string        `json:"name"`
		Query jsontext.Value `json:"query"`
	}
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	c := postgres.Chart{ID: id(r, "id")}
	var err error
	if in.Name != nil {
		if c.Name, err = checkName(*in.Name); err != nil {
			return 0, nil, err
		}
	}
	if in.Query != nil {
		if err := query.CheckSaved(in.Query); err != nil {
			return 0, nil, api.Invalid(err.Error())
		}
		c.Query = in.Query
	}
	if err := h.store.UpdateChart(r.Context(), id(r, "project_id"), c); err != nil {
		return 0, nil, err
	}
	return h.chart(r, http.StatusOK, c.ID)
}

func deleteChart(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	return http.StatusNoContent, nil, h.store.DeleteChart(r.Context(), id(r, "project_id"), id(r, "id"))
}

// id returns an ID from the path. For text that is not an ID it returns 0, which nothing has.
func id(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n
}

func checkName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength || strings.Contains(name, "\x00") {
		return "", api.Invalid(fmt.Sprintf("name must have 1 to %d characters", maxNameLength))
	}
	return name, nil
}
