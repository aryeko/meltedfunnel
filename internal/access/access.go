package access

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/aryeko/meltedfunnel/internal/api"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Access checks requests to the API.
type Access struct {
	Keys  *Keys
	Login *Login // may be nil, then only keys work
}

// Reader returns the project in the path if the request may ask questions about it: with
// a read key of the project, or with a session.
func (a *Access) Reader(r *http.Request) (projectID int64, err error) {
	return a.with(r, postgres.ReadKey)
}

// Deleter returns the project in the path if the request may delete people from it: with a
// delete key of the project, or with a session.
func (a *Access) Deleter(r *http.Request) (projectID int64, err error) {
	return a.with(r, postgres.DeleteKey)
}

func (a *Access) with(r *http.Request, kind postgres.KeyKind) (projectID int64, err error) {
	header := r.Header.Get("Authorization")
	if header == "" && a.Login != nil && a.Login.Active(r) {
		return pathID(r, "project_id", "project")
	}
	key, _ := strings.CutPrefix(header, "Bearer ")
	projectID, ok := a.Keys.Project(kind, key)
	if !ok {
		return 0, unauthorized("Authorization must be Bearer <" + string(kind) + " key>")
	}
	if r.PathValue("project_id") != strconv.FormatInt(projectID, 10) {
		return 0, &api.Error{Status: http.StatusForbidden, Kind: "authentication_error", Code: "permission_denied",
			Detail: "the " + string(kind) + " key is for another project"}
	}
	return projectID, nil
}

// Admin passes requests with a session on, and answers all others with an error.
func (a *Access) Admin(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.Login == nil || !a.Login.Active(r) {
			api.WriteError(w, unauthorized("log in first"))
			return
		}
		next(w, r)
	})
}

func unauthorized(detail string) error {
	return &api.Error{Status: http.StatusUnauthorized, Kind: "authentication_error", Code: "authentication_failed", Detail: detail}
}

func pathID(r *http.Request, name, what string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id < 1 {
		return 0, api.NotFound(what)
	}
	return id, nil
}
