package clickhouse_test

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Enough people that some hashes begin or end with a zero.
func TestDeletesPeopleAgain(t *testing.T) {
	store := openStore(t, clickhousetest.NewDatabase(t))
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	const people = 2000
	key := []byte("the key of this database")
	before := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	deletedAt := before.Add(time.Hour)
	deleted := backup.DeletedPeople{}
	if _, err := store.Insert(t.Context(), "a:1", func(add func(*postgres.Event) error) error {
		for i := range people {
			id := fmt.Sprint("person-", i)
			if i%2 == 0 {
				text := append(binary.BigEndian.AppendUint64(slices.Clone(key), 1), id...)
				deleted[backup.DeletedID{ProjectID: 1, Hash: sha256.Sum256(text)}] = deletedAt
			}
			for project := range int64(2) {
				for _, at := range []time.Time{before, deletedAt} { // the same week
					e := &postgres.Event{ProjectID: project + 1, UUID: uuid.New(), Name: "at " + at.Format("15"), DistinctID: id,
						Timestamp: at, ReceivedAt: at, Properties: []byte("{}")}
					if err := add(e); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint64{people / 2, 0} {
		if n, err := store.DeleteAgain(t.Context(), key, deleted); err != nil || n != want {
			t.Errorf("deleted %d events, want %d (%v)", n, want, err)
		}
		if n, err := store.Count(t.Context()); err != nil || n != 4*people-people/2 {
			t.Errorf("%d events are left, want %d (%v)", n, 4*people-people/2, err)
		}
	}
	// Who came back has only the events from then on.
	weeks, err := store.Retention(t.Context(), 1, "at 00", before.AddDate(0, 0, -1), before.AddDate(0, 0, 6), nil)
	if err != nil || len(weeks) != 1 || weeks[0][0] != people/2 {
		t.Errorf("people with the first event: %+v, want %d (%v)", weeks, people/2, err)
	}
	users, err := store.UsersPerWeek(t.Context(), 1, before.AddDate(0, 0, -1), before.AddDate(0, 0, 6), nil)
	if err != nil || len(users) != 1 || users[0].Count != people {
		t.Errorf("people in the week: %+v, want %d (%v)", users, people, err)
	}
}
