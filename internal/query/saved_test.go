package query_test

import (
	"strings"
	"testing"

	"github.com/aryeko/meltedfunnel/internal/demo"
	"github.com/aryeko/meltedfunnel/internal/query"
)

func TestCheckSaved(t *testing.T) {
	for _, c := range demo.Board().Charts {
		if err := query.CheckSaved(c.Query); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
	for saved, want := range map[string]string{
		`1`:    "object",
		`null`: "object",
		`{"kind":"EventsQuery","select":["event"]}`: "not a chart",
		`{"kind":"TrendsQuery"}`:                    "series",
		`{"kind":"TrendsQuery","dateRange":{}}`:     "dateRange",
		`{"kind":"HogQLQuery"}`:                     "query.kind",
	} {
		if err := query.CheckSaved([]byte(saved)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", saved, err, want)
		}
	}
}

func TestCheckFilters(t *testing.T) {
	for filters, want := range map[string]string{
		`{"date_from":"-12w"}`: `{"date_from":"-12w","properties":[]}`,
		`{"date_from":"2026-10-01","date_to":"2026-10-31","properties":[{"key":"a","type":"event","operator":"exact","value":"b"}]}`: `{"date_from":"2026-10-01","date_to":"2026-10-31","properties":[{"key":"a","type":"event","operator":"exact","value":"b"}]}`,
	} {
		if got, err := query.CheckFilters([]byte(filters)); err != nil || string(got) != want {
			t.Errorf("%s: got %s, %v", filters, got, err)
		}
	}
	for _, filters := range []string{`{}`, `[]`, `{"date_from":"-0d"}`, `{"date_from":"-3m"}`, `{"date_from":"-3d","date_to":"2026-10-01"}`,
		`{"date_from":"2026-10-01"}`, `{"date_from":"-3d","x":1}`, `{"date_from":"-3d","properties":[{"key":"a"}]}`} {
		if got, err := query.CheckFilters([]byte(filters)); err == nil {
			t.Errorf("%s was accepted as %s", filters, got)
		}
	}
}
