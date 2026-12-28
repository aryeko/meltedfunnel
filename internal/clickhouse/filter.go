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
	return fmt.Sprintf(`multiIf(%[1]s IN ('', 'null', '""'), %[2]s, startsWith(%[1]s, '"'), JSONExtractString(%[1]s), %[1]s)`, raw, none)
}

// where returns the conditions of the filters, to add after others, and args with their
// arguments added.
func where(filters []Filter, args ...any) (string, []any) {
	var sql strings.Builder
	for _, f := range filters {
		operator := "="
		if f.Not {
			operator = "!="
		}
		raw := fmt.Sprintf("JSONExtractRaw(properties, $%d)", len(args)+1)
		fmt.Fprintf(&sql, "\n    AND %s %s $%d", valueSQL(raw, "''"), operator, len(args)+2)
		args = append(args, f.Property, f.Value)
	}
	return sql.String(), args
}
