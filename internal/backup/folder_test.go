package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var monday = time.Date(2027, 1, 4, 2, 41, 7, 0, time.UTC)

func make(t *testing.T, f *Folder, at time.Time, nightly bool) {
	t.Helper()
	d, err := f.Create(at)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Finish(About{Nightly: nightly, MadeAt: at, Events: 7}); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, f *Folder) string {
	t.Helper()
	all, err := f.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range all {
		names = append(names, b.Name)
	}
	return strings.Join(names, " ")
}

// Only old nightly backups may go, never one that someone asked for or something else.
func TestPrune(t *testing.T) {
	f := &Folder{Path: t.TempDir()}
	make(t, f, monday, false)
	for day := 1; day <= 4; day++ {
		make(t, f, monday.AddDate(0, 0, day), true)
	}
	if err := os.MkdirAll(filepath.Join(f.Path, "2020-01-01T00-00-00"), 0o700); err != nil { // has no about.json
		t.Fatal(err)
	}
	for range 2 {
		if err := f.Prune(2); err != nil {
			t.Fatal(err)
		}
		if got := names(t, f); got != "2027-01-04T02-41-07 2027-01-07T02-41-07 2027-01-08T02-41-07" {
			t.Errorf("kept %s", got)
		}
	}
	if _, err := os.Stat(filepath.Join(f.Path, "2020-01-01T00-00-00")); err != nil {
		t.Error(err)
	}
}

func TestUnfinishedBackup(t *testing.T) {
	f := &Folder{Path: t.TempDir()}
	left, err := f.Create(monday)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, f); got != "" {
		t.Errorf("an unfinished backup is listed: %s", got)
	}
	make(t, f, monday.Add(time.Hour), true)
	if _, err := os.Stat(left.Path("")); !os.IsNotExist(err) {
		t.Errorf("an unfinished backup stays forever (%v)", err)
	}
	make(t, f, monday.Add(time.Hour), true)
	if got := names(t, f); got != "2027-01-04T03-41-07 2027-01-04T03-41-08" {
		t.Errorf("two backups in one second are %s", got)
	}
}

func TestDeletedPeople(t *testing.T) {
	f := &Folder{Path: t.TempDir()}
	ann, ben := DeletedID{1, [32]byte{1}}, DeletedID{2, [32]byte{1}}
	save := func(people DeletedPeople, now time.Time) {
		t.Helper()
		if err := f.SaveDeleted(people, now); err != nil {
			t.Fatal(err)
		}
	}
	save(nil, monday)
	if people, current, err := f.Deleted(); err != nil || len(people) != 0 || !current.Equal(monday) {
		t.Errorf("without deletions, read %v, current at %s (%v)", people, current, err)
	}
	save(DeletedPeople{ann: monday}, monday)
	later := monday.Add(1500 * time.Microsecond)
	save(DeletedPeople{ben: monday}, later) // Postgres has forgotten Ann
	save(DeletedPeople{ben: later, ann: monday.Add(-time.Hour)}, later)
	got, current, err := f.Deleted()
	if err != nil || len(got) != 2 || !got[ann].Equal(monday) || !got[ben].Equal(later) || !current.Equal(later) {
		t.Errorf("read %v, current at %s (%v)", got, current, err)
	}

	// A list that can't be read must not be replaced by a shorter one.
	for _, wrong := range []string{"1 abc 2027-01-04T02:41:07Z\n", "1\n", "1 " + strings.Repeat("ab", 32) + " monday\n", "# Current at noon\n"} {
		path := filepath.Join(f.Path, deletedFile)
		if err := os.WriteFile(path, []byte(wrong), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.SaveDeleted(DeletedPeople{ann: monday}, later); err == nil {
			t.Errorf("accepted %q", wrong)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != wrong {
			t.Errorf("replaced %q by %q (%v)", wrong, data, err)
		}
	}
}
