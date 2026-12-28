package clickhouse_test

import (
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// The value of a property is what a filter and a breakdown see. A timeline must give back
// exactly the text that Postgres had.
func TestProperties(t *testing.T) {
	store, err := clickhouse.Open(clickhousetest.NewDatabase(t), 2, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	const none = "(none)"
	cases := []struct{ json, value string }{
		{`"Chrome"`, "Chrome"},
		{`"chrome"`, "chrome"},
		{`"7"`, "7"},
		{`7`, "7"},
		{`7.0`, "7"},
		{`-1.50`, "-1.5"},
		{`12345678901234567890123`, "12345678901234567890123"},
		{`true`, "true"},
		{`"true"`, "true"},
		{`false`, "false"},
		{`"null"`, "null"},
		{`null`, none},
		{`""`, none},
		{`"\"quoted\" \\ \n\t\u0001 é 😀 /"`, "\"quoted\" \\ \n\t\x01 é 😀 /"},
		{`[1, 2.50]`, `[1,2.5]`},
		{`{"b": 1, "a": "x"}`, `{"b":1,"a":"x"}`},
		{`"[1,2.5]"`, `[1,2.5]`},
		{`" "`, " "},
	}
	at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	// One event without the property, and one with a number that ClickHouse cannot read.
	texts := []string{`{}`, `{"p": "Chrome", "big": 1e400}`}
	want := map[string]int64{none: 1, "Chrome": 1}
	for _, c := range cases {
		texts = append(texts, `{"p": `+c.json+`, "it's": 1, "a \"name\"": 1.10}`)
		want[c.value]++
	}
	if _, err := store.Insert(t.Context(), "a:1", func(add func(*postgres.Event) error) error {
		for i, text := range texts {
			e := &postgres.Event{ProjectID: 1, Name: "view", DistinctID: "ann", Timestamp: at.Add(time.Duration(i) * time.Second), ReceivedAt: at, Properties: []byte(text)}
			binary.BigEndian.PutUint64(e.UUID[8:], uint64(i))
			if err := add(e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	from, to := at.AddDate(0, 0, -1), at.AddDate(0, 0, 1)
	values, err := store.TopValues(t.Context(), 1, "view", "p", from, to, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, v := range values {
		if v.Value == postgres.NoValue {
			v.Value = none
		}
		got[v.Value] += v.Count
	}
	for value, n := range want {
		if got[value] != n {
			t.Errorf("the breakdown has %d events with %q, want %d", got[value], value, n)
		}
		if value == none {
			value = ""
		}
		for _, not := range []bool{false, true} {
			days, err := store.EventsPerDay(t.Context(), 1, "view", from, to, []clickhouse.Filter{{Property: "p", Value: value, Not: not}})
			if err != nil {
				t.Fatal(err)
			}
			var events int64
			for _, d := range days {
				events += d.Count
			}
			expected := n
			if not {
				expected = int64(len(texts)) - n
			}
			if events != expected {
				t.Errorf("%d events match %q (not: %t), want %d", events, value, not, expected)
			}
		}
	}
	if len(got) != len(want) {
		t.Errorf("the breakdown has %d values, want %d: %v", len(got), len(want), got)
	}

	events, err := store.Timeline(t.Context(), 1, clickhouse.Timeline{After: from, Before: to, OldestFirst: true, Limit: 100})
	if err != nil || len(events) != len(texts) {
		t.Fatalf("%d events in the timeline, want %d (%v)", len(events), len(texts), err)
	}
	for i, e := range events {
		if string(e.Properties) != texts[i] {
			t.Errorf("got properties %s, want %s", e.Properties, texts[i])
		}
	}
	names, err := store.PropertyNames(t.Context(), 1, nil, 10)
	if want := []string{"p", `a "name"`, "it's", "big"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("got names %q, want %q (%v)", names, want, err)
	}
}
