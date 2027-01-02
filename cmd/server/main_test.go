package main

import (
	"strings"
	"testing"
)

// A wrong setting must stop the server and be named, not be replaced by a default.
func TestRefusesWrongSettings(t *testing.T) {
	for _, tt := range []struct{ name, value string }{
		{"POOL_SIZE", "0"},
		{"WRITERS", "-1"},
		{"MAX_BATCH", "many"},
		{"MAX_QUERIES", "0"},
		{"BATCH_WAIT", "10"},
		{"BATCH_WAIT", "-1ms"},
		{"KEEP_WEEKS", "-1"},
		{"KEEP_MONTHS", "1"},
		{"QUERY_MEMORY_MB", "1.5"},
		{"QUERY_CACHE", "-1m"},
		{"BACKUPS", "-1"},
	} {
		t.Run(tt.name+"="+tt.value, func(t *testing.T) {
			t.Setenv("DATABASE_URL", "postgres://127.0.0.1:1/none?connect_timeout=1") // nothing answers there
			t.Setenv(tt.name, tt.value)
			if err := run(); err == nil || !strings.HasPrefix(err.Error(), tt.name+" must be") {
				t.Errorf("got %v", err)
			}
		})
	}
}
