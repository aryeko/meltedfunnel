package clickhouse

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
)

// splitter turns JSON objects into the names of their properties and the JSON text of each
// value.
type splitter struct {
	reader  bytes.Reader
	decoder *jsontext.Decoder
	split   map[string]string
}

// properties returns a map that the next call reuses.
func (s *splitter) properties(object []byte) (map[string]string, error) {
	s.reader.Reset(object)
	if s.decoder == nil {
		s.decoder, s.split = jsontext.NewDecoder(&s.reader), map[string]string{}
	} else {
		s.decoder.Reset(&s.reader)
		clear(s.split)
	}
	if t, err := s.decoder.ReadToken(); err != nil {
		return nil, err
	} else if t.Kind() != '{' {
		return nil, fmt.Errorf("%s is not an object", t.Kind())
	}
	for s.decoder.PeekKind() != '}' {
		t, err := s.decoder.ReadToken()
		if err != nil {
			return nil, err
		}
		name := t.String()
		value, err := s.decoder.ReadValue()
		if err != nil {
			return nil, err
		}
		s.split[name] = string(value)
		// Filters compare the text of strings, so each string must have only one.
		if value.Kind() == '"' && bytes.IndexByte(value, '\\') >= 0 {
			text, err := jsontext.AppendUnquote(nil, value)
			if err != nil {
				return nil, err
			}
			s.split[name] = quote(string(text))
		}
	}
	return s.split, nil
}

// column returns the properties as the table stores them.
func (s *splitter) column(object []byte) (any, error) { return s.properties(object) }

// joinProperties is the reverse. It writes the same text as Postgres, which puts short names
// first.
func joinProperties(split map[string]string) []byte {
	b := []byte{'{'}
	for i, name := range slices.SortedFunc(maps.Keys(split), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	}) {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(append(append(b, quote(name)...), ": "...), split[name]...)
	}
	return append(b, '}')
}

// quote returns a string as JSON text, as Postgres writes it.
func quote(s string) string {
	b, _ := jsontext.AppendQuote(nil, s) // fails only for invalid UTF-8, and then replaces it
	return string(b)
}
