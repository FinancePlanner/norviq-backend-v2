package statistics

import (
	"math"
	"testing"
)

// dayChange completes whichever of the change and its percent is missing.
func TestDayChange(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name          string
		change, pct   *float64
		want          float64
		wantPct       *float64
		marketValue   float64
		wantPctAbsent bool
	}{
		{name: "both", marketValue: 800, change: f(16), pct: f(2), want: 16, wantPct: f(2)},
		{name: "change only", marketValue: 800, change: f(16), want: 16, wantPct: f(16.0 / 784 * 100)},
		{name: "change only, nothing before", marketValue: 10, change: f(10), want: 10, wantPctAbsent: true},
		{name: "percent only", marketValue: 816, pct: f(2), want: 16, wantPct: f(2)},
		{name: "neither", marketValue: 800, want: 0, wantPctAbsent: true},
	}
	for _, tc := range cases {
		got, pct := dayChange(tc.marketValue, tc.change, tc.pct)
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: change %v, want %v", tc.name, got, tc.want)
		}
		switch {
		case tc.wantPctAbsent:
			if pct != nil {
				t.Errorf("%s: percent %v, want none", tc.name, *pct)
			}
		case pct == nil || math.Abs(*pct-*tc.wantPct) > 1e-9:
			t.Errorf("%s: percent %v, want %v", tc.name, pct, *tc.wantPct)
		}
	}
}

// The calendar's fallback point sums every row's market value. A row's
// market value is already in the display currency (a holding with no rate
// into it is not a row at all), so a row out of the calendar, for want of a
// rate for its closes' unit or of a cached quote, still counts there.
func TestCalendarFallbackCountsEveryRow(t *testing.T) {
	rows := []snapshotRow{
		{symbol: "IN", marketValue: 100},
		{symbol: "NORATE", marketValue: 50, calendarOut: true, calendarMissing: "CHF"},
		{symbol: "NOQUOTE", marketValue: 30, calendarOut: true},
	}
	if got := calendarFallback(rows); got != 180 {
		t.Fatalf("fallback %v", got)
	}
}
