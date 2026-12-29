package main

import (
	"strings"
	"testing"
)

func TestOwnershipImportChecksItsFlagsFirst(t *testing.T) {
	for args, want := range map[string]string{
		"":                       "directory",
		"--dir /x --quarters 1":  "2 to 12",
		"--dir /x --quarters 13": "2 to 12",
		"--dir /x --quarters no": "invalid value",
	} {
		err := run(append([]string{"ownership-import"}, strings.Fields(args)...))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
}
