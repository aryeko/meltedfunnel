package bench

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/bits"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Of every ten IDs, the last three belong to the first two: a user with two devices, and one
// with one. These say how, by the last digit of the user's index.
var ownerOf = map[int]int{7: 0, 8: 1, 9: 0}

// personOf returns the user whom an ID belongs to, once all logins are applied.
func personOf(user int) int {
	if owner, ok := ownerOf[user%10]; ok {
		return user - user%10 + owner
	}
	return user
}

// login says that the ID of user other belongs to the one of known.
type login struct{ project, known, other int }

// eachLogin calls f with all logins in time order. The last ones must be refused: one in a
// hundred IDs is used by a second user, and one logs in as another user who is known.
func eachLogin(users [projectCount]int, f func(l login)) {
	for project, n := range users {
		for user := range n {
			if known := personOf(user); known != user {
				f(login{project, known, user})
			}
		}
	}
	for project, n := range users {
		for first := 0; first+9 < n; first += 100 {
			f(login{project, first + 2, first + 7})
			f(login{project, first, first + 1})
		}
	}
}

// AddLogins stores a login event for three in ten IDs of a dataset, unless they are there
// already. They come after its last day, so they change only who its events belong to. The
// server copies and applies them like any new events. It may be running.
func AddLogins(ctx context.Context, databaseURL string, seed uint64, count int) (added int64, err error) {
	ids, _, err := ensureProjects(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("find projects: %w", err)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	from := firstDay.AddDate(0, 0, days)
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var exist bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM events WHERE event = $1 AND timestamp >= $2 AND timestamp < $3)`,
			people.Identify, from, from.AddDate(0, 0, 7)).Scan(&exist); err != nil || exist {
			return err
		}
		if err := postgres.CreateWeeks(ctx, tx, from, from.AddDate(0, 0, 7)); err != nil {
			return err
		}
		var rows [][]any
		eachLogin(NewGenerator(seed, count).userCounts(), func(l login) {
			at := from.Add(time.Duration(len(rows)) * time.Millisecond)
			var id [16]byte
			binary.BigEndian.PutUint64(id[:8], uint64(at.UnixMilli())<<16|0x7000)
			binary.BigEndian.PutUint64(id[8:], 1<<63|uint64(len(rows)))
			rows = append(rows, []any{ids[l.project], at, at, pgtype.UUID{Bytes: id, Valid: true}, people.Identify,
				distinctID(l.known), fmt.Appendf(nil, `{"$anon_distinct_id": %q}`, distinctID(l.other))})
		})
		added, err = tx.CopyFrom(ctx, pgx.Identifier{"events"},
			[]string{"project_id", "timestamp", "received_at", "uuid", "event", "distinct_id", "properties"}, pgx.CopyFromRows(rows))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("add logins: %w", err)
	}
	return added, nil
}

func (g *Generator) userCounts() (users [projectCount]int) {
	for p := range projectCount {
		users[p] = len(g.users[p])
	}
	return users
}

const funnelWindow = 7 * 24 * time.Hour

// funnel works out one funnel, for all projects.
type funnel struct {
	name  string
	steps []int // indexes of eventNames
	from  int   // the first day
	// started holds, for each person and step, when the latest start of a funnel that got
	// this far was, in microseconds after firstDay, plus 1. It is 0 if there is none.
	started [projectCount][]int64
}

func newFunnels(users [projectCount]int) []*funnel {
	signup := []int{nameIndex("page_viewed"), nameIndex("signed_up"), nameIndex("order_completed")}
	twice := []int{nameIndex("page_viewed"), nameIndex("page_viewed")}
	// The most common events are the first ones.
	common := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	funnels := []*funnel{
		{name: "funnel/90d", steps: signup}, {name: "funnel/7d", steps: signup, from: days - 7},
		{name: "funnel_twice/90d", steps: twice}, {name: "funnel_twice/7d", steps: twice, from: days - 7},
		{name: "funnel_again/90d", steps: []int{0, 1, 0, 1, 0}},
		{name: "funnel_5/90d", steps: common[:5]}, {name: "funnel_10/90d", steps: common},
	}
	for _, f := range funnels {
		for p, n := range users {
			f.started[p] = make([]int64, n*len(f.steps))
		}
	}
	return funnels
}

func nameIndex(name string) int {
	for i, n := range eventNames {
		if n == name {
			return i
		}
	}
	panic("no event is named " + name)
}

func (f *funnel) add(project, person, name int, sinceFirstDay time.Duration) {
	if sinceFirstDay < time.Duration(f.from)*24*time.Hour {
		return
	}
	now := sinceFirstDay.Microseconds() + 1
	started := f.started[project][person*len(f.steps):][:len(f.steps)]
	// The last step comes first, so that one event cannot be two steps.
	for i := len(f.steps) - 1; i >= 0; i-- {
		switch {
		case f.steps[i] != name:
		case i == 0:
			started[0] = now
		case started[i-1] > 0 && now-started[i-1] <= funnelWindow.Microseconds():
			started[i] = started[i-1]
		}
	}
}

func (f *funnel) request() object {
	var series []object
	for _, step := range f.steps {
		series = append(series, object{"kind": "EventsNode", "event": eventNames[step]})
	}
	return object{
		"kind":          "FunnelsQuery",
		"dateRange":     object{"date_from": dayName(f.from), "date_to": dayName(days - 1)},
		"series":        series,
		"funnelsFilter": object{"funnelWindowInterval": 7, "funnelWindowIntervalUnit": "day"},
	}
}

func (f *funnel) answer(project int) object {
	var results []object
	for i, step := range f.steps {
		n := 0
		for at := i; at < len(f.started[project]); at += len(f.steps) {
			if f.started[project][at] > 0 {
				n++
			}
		}
		results = append(results, object{"action_id": eventNames[step], "name": eventNames[step], "order": i, "count": n, "type": "events"})
	}
	return object{"results": results}
}

func retentionRequest(from int) object {
	return object{
		"kind":      "RetentionQuery",
		"dateRange": object{"date_from": dayName(from), "date_to": dayName(days - 1)},
		"retentionFilter": object{"period": "Week", "totalIntervals": weeks, "retentionType": "retention_first_ever_occurrence",
			"targetEntity": object{"id": "signed_up", "type": "events"}, "returningEntity": object{"id": nil, "type": "events"}},
	}
}

// retention finds the people who signed up first in each week, and in which later weeks
// they did anything.
func (a *answers) retention(project, from int) object {
	first := (from + 1) / 7
	seen := make([]uint64, len(a.signedUp[project][0]))
	results := []object{}
	for week := range weeks {
		cohort := make([]uint64, len(seen))
		for i, word := range a.signedUp[project][week] {
			cohort[i] = word &^ seen[i]
			seen[i] |= word
		}
		if week < first {
			continue
		}
		var values []object
		for later := week; later < weeks; later++ {
			n := 0
			for i, word := range a.active[project][later] {
				n += bits.OnesCount64(word & cohort[i])
			}
			values = append(values, object{"label": fmt.Sprintf("Week %d", later-week), "count": n})
		}
		results = append(results, object{"label": fmt.Sprintf("Week %d", week-first),
			"date": firstDay.AddDate(0, 0, week*7-1), "values": values})
	}
	return object{"results": results}
}
