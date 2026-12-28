package clickhouse

import (
	"fmt"
	"strings"
)

// Filter keeps the events whose property has this value or, with Not, all others. Those
// include events without the property. Values that are not strings are compared as JSON
// text, so 7 matches "7".
type Filter struct {
	Property, Value string
	Not             bool
}

// Query is one query with its arguments. The functions that return one are exported for the
// benchmark to explain.
type Query struct {
	SQL  string
	Args []any
}

// valueSQL turns the JSON text of a property into its value, or into none if the property is
// missing, null or empty. It starts from JSON text because only that tells the string "null"
// from null.
func valueSQL(raw, none string) string {
	return fmt.Sprintf(`multiIf(%[1]s IN ('', 'null', '""'), %[2]s, startsWith(%[1]s, '"'), JSONExtractString(%[1]s), %[3]s)`, raw, none, plainSQL(raw))
}

// plainSQL turns the JSON text of a value that is not a string into one form, so 1.10 becomes
// 1.1. ClickHouse puts numbers that do not fit into 64 bits in quotes.
func plainSQL(raw string) string { return fmt.Sprintf(`trim(BOTH '"' FROM JSONExtractRaw(%s))`, raw) }

// where returns the conditions of the filters, to add after others, and args with their
// arguments added. They compare JSON text where they can, which is faster than turning the
// property of every event into its value.
func where(filters []Filter, args ...any) (string, []any) {
	var sql strings.Builder
	for _, f := range filters {
		args = append(args, f.Property, quote(f.Value))
		raw := fmt.Sprintf("properties[$%d]", len(args)-1)
		matches := fmt.Sprintf("%s = $%d", raw, len(args))
		switch {
		case f.Value == "":
			matches += fmt.Sprintf(" OR %s IN ('', 'null')", raw)
		case strings.ContainsRune("-0123456789tf[{", rune(f.Value[0])): // it can be more than a string
			args = append(args, f.Value)
			matches += fmt.Sprintf(` OR %[1]s != '' AND NOT startsWith(%[1]s, '"') AND %[2]s = $%[3]d`, raw, plainSQL(raw), len(args))
		}
		not := ""
		if f.Not {
			not = "NOT "
		}
		fmt.Fprintf(&sql, "\n    AND %s(%s)", not, matches)
	}
	return sql.String(), args
}
