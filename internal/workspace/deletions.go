package workspace

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aryeko/meltedfunnel/internal/api"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	maxDeletedIDs = 1000 // in one request
	maxDeletions  = 100  // in the list
)

type deletion struct {
	ID        int64      `json:"id"`
	Status    string     `json:"status"` // pending, hidden or wiped
	IDs       int        `json:"distinct_ids"`
	Events    int64      `json:"events"`
	CreatedAt time.Time  `json:"created_at"`
	HiddenAt  *time.Time `json:"hidden_at"`
	WipedAt   *time.Time `json:"wiped_at"`
}

func showDeletion(d postgres.Deletion) deletion {
	shown := deletion{ID: d.ID, Status: "pending", IDs: d.IDs, Events: d.Events, CreatedAt: d.RequestedAt.UTC(), HiddenAt: d.HiddenAt, WipedAt: d.WipedAt}
	switch {
	case d.WipedAt != nil:
		shown.Status = "wiped"
	case d.HiddenAt != nil:
		shown.Status = "hidden"
	}
	return shown
}

func deletePeople(h *Handler, r *http.Request, body func(any) error) (int, any, error) {
	var in struct {
		DistinctIDs  []string `json:"distinct_ids"`
		DeleteEvents bool     `json:"delete_events"`
	}
	if err := body(&in); err != nil {
		return 0, nil, err
	}
	if !in.DeleteEvents {
		return 0, nil, api.Invalid("delete_events must be true: a person has nothing else that could be deleted")
	}
	if n := len(in.DistinctIDs); n == 0 || n > maxDeletedIDs {
		return 0, nil, api.Invalid(fmt.Sprintf("distinct_ids must have 1 to %d IDs", maxDeletedIDs))
	}
	for _, id := range in.DistinctIDs {
		if id == "" || len(id) > people.MaxIDBytes || strings.Contains(id, "\x00") {
			return 0, nil, api.Invalid(fmt.Sprintf("each of distinct_ids must have 1 to %d bytes", people.MaxIDBytes))
		}
	}
	p, err := h.store.Project(r.Context(), id(r, "project_id"))
	if err != nil {
		return 0, nil, err
	}
	slices.Sort(in.DistinctIDs)
	d, err := h.store.RequestDeletion(r.Context(), p.ID, slices.Compact(in.DistinctIDs))
	return http.StatusAccepted, showDeletion(d), err
}

func listDeletions(h *Handler, r *http.Request, _ func(any) error) (int, any, error) {
	deletions, err := h.store.Deletions(r.Context(), id(r, "project_id"), maxDeletions)
	return http.StatusOK, listOf(deletions, showDeletion), err
}
