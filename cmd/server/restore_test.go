package main

import (
	"strings"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/backup"
)

func TestListsBackups(t *testing.T) {
	folder := &backup.Folder{Path: t.TempDir()}
	t.Setenv("BACKUP_DIR", folder.Path)
	list := func() string {
		var out strings.Builder
		if err := listBackups(&out); err != nil {
			t.Error(err)
		}
		return out.String()
	}
	if got := list(); got != "There are no backups.\n" {
		t.Errorf("got %q", got)
	}
	draft, err := folder.Create(time.Date(2027, 1, 2, 2, 41, 7, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := draft.Finish(backup.About{Nightly: true, Events: 7}); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "2027-01-02T02-41-07  made at night, 7 events\n" {
		t.Errorf("got %q", got)
	}
}

func TestRefusesWrongCommands(t *testing.T) {
	t.Setenv("BACKUP_DIR", t.TempDir())
	t.Setenv("DATABASE_URL", "postgres://127.0.0.1:1/none?connect_timeout=1") // nothing answers there
	for _, tt := range []struct{ args, want string }{
		{"start", "usage"},
		{"backup now", "usage"},
		{"restore 2027-01-02T02-41-07", "there is no backup"},
	} {
		if err := command(strings.Fields(tt.args)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want %q", tt.args, err, tt.want)
		}
	}
}
