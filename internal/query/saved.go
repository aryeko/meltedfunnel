package query

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"regexp"
	"strings"

	"github.com/aryeko/meltedfunnel/internal/api"
)

// CheckSaved returns an error unless this is a query that a chart can store: one that would
// run, but without a dateRange, because the dates belong to the chart's board.
func CheckSaved(saved []byte) error {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(saved, &fields); err != nil || fields == nil {
		return errors.New("query must be an object")
	}
	if _, ok := fields["dateRange"]; ok {
		return errors.New("query takes its dates from the board, so leave out dateRange")
	}
	if string(fields["kind"]) == `"EventsQuery"` {
		return errors.New("an EventsQuery is not a chart")
	}
	fields["dateRange"] = jsontext.Value(`{"date_from":"2026-01-05","date_to":"2026-01-11"}`)
	body, err := json.Marshal(map[string]any{"query": fields})
	if err != nil {
		return err
	}
	_, _, err = parse(body)
	return err
}

// boardFilters is what all charts of a board share. The names are PostHog's.
type boardFilters struct {
	From       string           `json:"date_from"`
	To         string           `json:"date_to,omitempty"`
	Properties []propertyFilter `json:"properties"`
}

// lastDates is a range that moves on with time, such as -28d or -12w.
var lastDates = regexp.MustCompile(`^-[1-9][0-9]{0,2}[dw]$`)

// CheckFilters checks the filters of a board and returns them as they should be stored.
func CheckFilters(filters []byte) ([]byte, error) {
	var f boardFilters
	if err := api.Decode(filters, &f); err != nil {
		return nil, err
	}
	if strings.HasPrefix(f.From, "-") {
		if !lastDates.MatchString(f.From) || f.To != "" {
			return nil, errors.New("date_from must be a number of days or weeks such as -28d or -12w, without a date_to")
		}
	} else if _, _, err := (&dateRange{f.From, f.To}).check(); err != nil {
		return nil, err
	}
	if _, err := checkFilters(f.Properties); err != nil {
		return nil, err
	}
	if f.Properties == nil {
		f.Properties = []propertyFilter{}
	}
	return json.Marshal(f)
}
