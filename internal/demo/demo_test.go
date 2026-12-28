package demo_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/demo"
	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// A Wednesday.
var noon = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func TestEventsAreTheSameAllDay(t *testing.T) {
	first, later := demo.Events(noon), demo.Events(noon.Add(6*time.Hour))
	if len(later) <= len(first) || !reflect.DeepEqual(first, later[:len(first)]) {
		t.Error("events change during the day")
	}
	start := postgres.WeekOf(noon).AddDate(0, 0, -7*(demo.Weeks-1))
	last := start
	seen := map[[16]byte]bool{}
	for _, e := range first {
		if e.Timestamp.Before(last) || e.Timestamp.After(noon) {
			t.Fatalf("an event at %v comes after %v", e.Timestamp, last)
		}
		if seen[e.UUID] {
			t.Fatalf("%v is used twice", e.UUID)
		}
		last, seen[e.UUID] = e.Timestamp, true
	}
}

// The charts should look like those of a real app.
func TestStory(t *testing.T) {
	person := map[string]string{} // by anonymous ID
	events := demo.Events(noon)
	for _, e := range events {
		if e.Name == people.Identify {
			l, ok := people.ParseLogin(1, e.Name, e.DistinctID, e.Properties)
			if !ok || person[l.Other] != "" {
				t.Fatalf("bad login %s %s", e.DistinctID, e.Properties)
			}
			person[l.Other] = l.Known
		}
	}
	did := map[string]map[string]bool{}
	signedUp := map[string]time.Time{}
	active := map[string]map[int]bool{} // by weeks after signing up
	for _, e := range events {
		who := e.DistinctID
		if known := person[who]; known != "" {
			who = known
		}
		if did[e.Name] == nil {
			did[e.Name] = map[string]bool{}
		}
		did[e.Name][who] = true
		if e.Name == "signed_up" {
			signedUp[who] = postgres.WeekOf(e.Timestamp)
			active[who] = map[int]bool{}
		}
		if week, ok := signedUp[who]; ok {
			active[who][int(postgres.WeekOf(e.Timestamp).Sub(week)/(7*24*time.Hour))] = true
		}
	}
	steps := []string{"page_viewed", "signed_up", "project_created", "order_completed"}
	if n := len(did[steps[0]]); n < 10_000 {
		t.Errorf("only %d people", n)
	}
	for i := 1; i < len(steps); i++ {
		if before, now := len(did[steps[i-1]]), len(did[steps[i]]); now < before/10 || now > before*7/10 {
			t.Errorf("%d people did %s, but %d did %s", before, steps[i-1], now, steps[i])
		}
	}
	// Of those who signed up at least 12 weeks ago, fewer come back later on, but some do.
	came := func(week int) (n int) {
		for who, start := range signedUp {
			if !start.After(noon.AddDate(0, 0, -13*7)) && active[who][week] {
				n++
			}
		}
		return n
	}
	if all, soon, late := came(0), came(1), came(12); soon > all/2 || late > soon/2 || late < all/20 {
		t.Errorf("of %d people, %d are back after a week and %d after twelve", all, soon, late)
	}
}
