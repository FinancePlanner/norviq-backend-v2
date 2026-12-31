package main

import (
	"strings"
	"testing"
)

// Anything but a bare migrate or its status must fail before the database is
// opened: `migrate down` used to apply every pending migration.
func TestMigrateRejectsUnknownArguments(t *testing.T) {
	for _, args := range [][]string{
		{"migrate", "down"},
		{"migrate", "--yes", "down"},
		{"migrate", "up"},
		{"migrate", "Status"},
		{"migrate", "status", "down"},
		{"migrate", "status", "--yes"},
		{"migrate", ""},
	} {
		// An unreachable database: reaching it is a different error, after 30 s.
		err := run(args)
		if err == nil || !strings.Contains(err.Error(), "usage: norviq-api migrate") {
			t.Errorf("run(%q) = %v, want the usage", args, err)
		}
	}
}

func TestParseMigrateArgs(t *testing.T) {
	for _, c := range []struct {
		args   []string
		status bool
	}{{nil, false}, {[]string{}, false}, {[]string{"status"}, true}} {
		if status, err := parseMigrateArgs(c.args); err != nil || status != c.status {
			t.Errorf("parseMigrateArgs(%q) = %v, %v, want %v", c.args, status, err, c.status)
		}
	}
}
