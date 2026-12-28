package copier

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// login makes the event of a login. An ID without one gets a plain event if other is empty.
func login(project int64, known, other string, minute int) *postgres.Event {
	e := events(1, september.Add(time.Duration(minute)*time.Minute), time.Hour)[0]
	e.ProjectID, e.DistinctID = project, known
	if other != "" {
		e.Name, e.Properties = "$identify", fmt.Appendf(nil, `{"$anon_distinct_id": %q}`, other)
	}
	return e
}

// expectPeople fails unless project 1 has this many people, in ClickHouse's answers.
func (d *databases) expectPeople(t *testing.T, want int64) {
	t.Helper()
	weeks, err := d.to.UsersPerWeek(t.Context(), 1, september, september.AddDate(0, 0, 7), nil)
	if err != nil || len(weeks) != 1 || weeks[0].Count != want {
		t.Errorf("people in the week: %+v, want %d (%v)", weeks, want, err)
	}
}

// insertPeople stores one event for each of 6 IDs, and logins that leave 3 people.
func (d *databases) insertPeople(t *testing.T) {
	t.Helper()
	for i, id := range []string{"anon-1", "anon-2", "anon-3", "dan", "eve", "fay"} {
		d.insert(t, []*postgres.Event{login(1, id, "", i)})
	}
	d.insert(t, []*postgres.Event{
		login(1, "dan", "anon-1", 10),
		login(1, "eve", "anon-2", 11),
		login(1, "eve", "anon-1", 12), // refused: anon-1 is Dan
		login(2, "dan", "eve", 13),    // another project
	})
	// A later batch moves another ID to a person who already has two.
	d.insert(t, []*postgres.Event{login(1, "dan", "anon-3", 20)})
}

func TestLinksPeople(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insertPeople(t)
	stop := d.start(t)
	d.waitUntilCopied(t)
	d.expectPeople(t, 3)

	// A login that comes while the worker runs reaches ClickHouse too.
	d.insert(t, []*postgres.Event{login(1, "gil", "anon-4", 30), login(1, "anon-4", "", 31)})
	d.waitUntilCopied(t)
	d.expectPeople(t, 4)
	stop()

	// The worker stopped after ClickHouse had the links and before Postgres knew.
	if _, err := d.db.Exec(t.Context(), `UPDATE copy_state SET links_sent = 0`); err != nil {
		t.Fatal(err)
	}
	stop = d.start(t)
	d.waitUntilCopied(t)
	d.expectPeople(t, 4)
	stop()

	// ClickHouse lost its links.
	if err := d.to.DeleteLinks(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.expectPeople(t, 8)
	stop = d.start(t)
	d.insert(t, []*postgres.Event{login(1, "gil", "", 40)})
	d.waitUntilCopied(t)
	d.expectPeople(t, 4)
	stop()

	// ClickHouse lost only the newest link.
	source, err := d.from.OpenCopySource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	type link struct {
		people.Link
		version int64
	}
	var all []link
	if err := source.ReadLinks(t.Context(), 0, func(l people.Link, version int64) error {
		all = append(all, link{l, version})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	source.Close(t.Context())
	slices.SortFunc(all, func(a, b link) int { return cmp.Compare(a.version, b.version) })
	if err := d.to.DeleteLinks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := d.to.InsertLinks(t.Context(), func(add func(people.Link, int64) error) error {
		for _, l := range all[:len(all)-1] {
			if err := add(l.Link, l.version); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.expectPeople(t, 5)
	stop = d.start(t)
	d.insert(t, []*postgres.Event{login(1, "gil", "", 41)})
	d.waitUntilCopied(t)
	d.expectPeople(t, 4)
	stop()

	// Postgres was restored from before the logins. The SQL in docs/step-5 applies them again.
	doc, err := os.ReadFile("../../docs/step-5/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, sql, _ := strings.Cut(string(doc), "```sql\n")
	sql, _, found := strings.Cut(sql, "```")
	if !found {
		t.Fatal("the SQL is not in docs/step-5/README.md")
	}
	if _, err := d.db.Exec(t.Context(), `DELETE FROM person_links; UPDATE copy_state SET links_version = 0, links_sent = 0;`+sql); err != nil {
		t.Fatal(err)
	}
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectPeople(t, 4)
}

// Step 4 stored logins as plain events. They count too, also those that Postgres dropped.
func TestLinksLoginsFromStep4(t *testing.T) {
	d := open(t, postgrestest.NewDatabase(t))
	d.insertPeople(t)
	stop := d.start(t)
	d.waitUntilCopied(t)
	stop()
	d.from.Close()
	if err := d.to.DeleteLinks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(t.Context(), `
		DROP TABLE person_links;
		ALTER TABLE copy_state DROP COLUMN logins_linked, DROP COLUMN links_version, DROP COLUMN links_sent;
		TRUNCATE events`); err != nil {
		t.Fatal(err)
	}
	d.reopen(t)
	// This login is new, but refers to what an old one did.
	d.insert(t, []*postgres.Event{login(1, "fay", "anon-1", 50)})
	defer d.start(t)()
	d.waitUntilCopied(t)
	d.expectPeople(t, 3)
	if n := count(t, d.db, `SELECT count(*) FROM person_links WHERE person_id <> distinct_id`); n != 4 {
		t.Errorf("%d links, want 4", n)
	}
}
