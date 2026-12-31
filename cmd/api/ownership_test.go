package main

import (
	"strings"
	"testing"
)

func TestOwnershipImportChecksItsFlagsFirst(t *testing.T) {
	for args, want := range map[string]string{
		"":                       "directory",
		"--dir /x --quarters 1":  "2 to 8",
		"--dir /x --quarters 9":  "2 to 8",
		"--dir /x --quarters no": "invalid value",
	} {
		err := run(append([]string{"ownership-import"}, strings.Fields(args)...))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
}

func TestInsidersImportChecksItsFlagsFirst(t *testing.T) {
	for args, want := range map[string]string{
		"":                              "directory",
		"--dir /x --insider-quarters 0": "1 to 20",
		"--dir /x --other-days 29":      "30 or more",
		"--dir /x --other-days no":      "invalid value",
	} {
		err := run(append([]string{"insiders-import"}, strings.Fields(args)...))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
}
