package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aryeko/meltedfunnel/internal/copier"
)

// The command must fail when the backup does, or a script would count on one that isn't there.
func TestAskForBackup(t *testing.T) {
	for _, failure := range []error{nil, copier.ErrNotCopying, errors.New("the disk is full")} {
		server := httptest.NewServer(backUp(func(context.Context) (string, error) { return "2027-01-02T02-41-07", failure }))
		defer server.Close()
		err := askForBackup(t.Context(), strings.TrimPrefix(server.URL, "http://"))
		if failure == nil && err != nil || failure != nil && (err == nil || err.Error() != failure.Error()) {
			t.Errorf("got %v, want %v", err, failure)
		}
	}
	if err := askForBackup(t.Context(), "localhost:1"); err == nil {
		t.Error("made a backup without a server")
	}
}
