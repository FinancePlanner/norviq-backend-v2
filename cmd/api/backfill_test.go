package main

import (
	"testing"
	"time"
)

func TestParseBackfillRange(t *testing.T) {
	now := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)
	from, to, err := parseBackfillRange("2026-06-27", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if from.Format("2006-01-02") != "2026-06-27" || to.Format("2006-01-02") != "2026-11-26" {
		t.Fatalf("got %v %v", from, to)
	}
	from, to, err = parseBackfillRange("2026-06-27", "2026-07-03", now)
	if err != nil || to.Format("2006-01-02") != "2026-07-03" {
		t.Fatalf("got %v %v %v", from, to, err)
	}
	for _, c := range [][2]string{{"", ""}, {"nope", ""}, {"2026-06-27", "bad"}, {"2026-07-03", "2026-06-27"}} {
		if _, _, err := parseBackfillRange(c[0], c[1], now); err == nil {
			t.Errorf("parseBackfillRange(%q,%q) accepted", c[0], c[1])
		}
	}
}
