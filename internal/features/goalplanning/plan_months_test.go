package goalplanning

import (
	"testing"
	"time"
)

func month(t *testing.T, s string) calendarMonth {
	t.Helper()
	m, ok := parseMonth(s)
	if !ok {
		t.Fatalf("parseMonth(%q) failed", s)
	}
	return m
}

func TestMonthOf(t *testing.T) {
	east := time.FixedZone("east", 2*60*60)
	west := time.FixedZone("west", -5*60*60)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"first instant", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), "2027-01"},
		{"last instant", time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC), "2026-12"},
		{"ahead of UTC", time.Date(2027, 1, 1, 1, 0, 0, 0, east), "2026-12"},
		{"behind UTC", time.Date(2026, 12, 31, 22, 0, 0, 0, west), "2027-01"},
	} {
		if got := monthOf(tc.at).String(); got != tc.want {
			t.Errorf("%s: monthOf(%v) = %s, want %s", tc.name, tc.at, got, tc.want)
		}
	}
}

func TestMonthText(t *testing.T) {
	for _, s := range []string{"2026-12", "2027-01", "2027-09"} {
		if got := month(t, s).String(); got != s {
			t.Errorf("round trip of %q gave %q", s, got)
		}
	}
	if got := month(t, "2027-01") - month(t, "2026-12"); got != 1 {
		t.Errorf("January 2027 - December 2026 = %d, want 1", got)
	}
	for _, s := range []string{"", "2027", "2027-1", "2027-00", "2027-13", "0000-05", "27-01", "2027-01-05", "2027-01 ", "2027/01"} {
		if m, ok := parseMonth(s); ok {
			t.Errorf("parseMonth(%q) = %s, want not ok", s, m)
		}
	}
}

func TestMonthStart(t *testing.T) {
	for s, want := range map[string]time.Time{
		"2026-12": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		"2027-01": time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got := month(t, s).start(); got != want {
			t.Errorf("start of %s = %v, want %v", s, got, want)
		}
	}
}

func TestOpenMonth(t *testing.T) {
	at := func(year int, m time.Month, day, hour, minute int) time.Time {
		return time.Date(year, m, day, hour, minute, 0, 0, time.UTC)
	}
	east := time.FixedZone("east", 2*60*60)
	west := time.FixedZone("west", -5*60*60)
	for _, tc := range []struct {
		name       string
		first      string
		lastClosed string
		now        time.Time
		want       string
	}{
		{"before the first month", "2027-01", "", at(2026, 12, 30, 12, 0), "2027-01"},
		{"early in the first month", "2027-01", "", at(2027, 1, 2, 12, 0), "2027-01"},
		{"the month after", "2027-01", "", at(2027, 2, 1, 12, 0), "2027-01"},
		{"end of the window", "2027-01", "", at(2027, 2, 7, 23, 59), "2027-01"},
		{"window passed", "2027-01", "", at(2027, 2, 8, 0, 0), "2027-02"},
		{"closed early", "2027-01", "2027-01", at(2027, 1, 25, 12, 0), "2027-02"},
		{"long unclosed", "2027-01", "", at(2027, 5, 20, 12, 0), "2027-05"},
		{"closed long ago", "2027-01", "2027-01", at(2027, 5, 20, 12, 0), "2027-05"},
		{"closed before the first month", "2027-03", "2027-01", at(2027, 2, 3, 12, 0), "2027-03"},
		{"closed ahead of the window", "2027-01", "2027-02", at(2027, 3, 3, 12, 0), "2027-03"},
		{"December in the window", "2027-01", "", at(2028, 1, 7, 23, 59), "2027-12"},
		{"January after the window", "2027-01", "", at(2028, 1, 8, 0, 0), "2028-01"},
		{"December closed", "2027-01", "2027-12", at(2027, 12, 31, 12, 0), "2028-01"},
		{"ahead of UTC", "2027-01", "", time.Date(2027, 2, 8, 0, 30, 0, 0, east), "2027-01"},
		{"behind UTC", "2027-01", "", time.Date(2027, 2, 7, 22, 0, 0, 0, west), "2027-02"},
	} {
		var lastClosed *calendarMonth
		if tc.lastClosed != "" {
			m := month(t, tc.lastClosed)
			lastClosed = &m
		}
		if got := openMonth(month(t, tc.first), lastClosed, tc.now).String(); got != tc.want {
			t.Errorf("%s: openMonth = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestPaymentsLeft(t *testing.T) {
	for _, tc := range []struct {
		open, target string
		want         int
		passed       bool
	}{
		{"2027-01", "2027-12", 12, false},
		{"2027-01", "2027-01", 1, false},
		{"2027-01", "2026-11", 1, true},
		{"2027-01", "2026-12", 1, true},
		{"2026-12", "2027-01", 2, false},
		{"2027-01", "2126-12", 1200, false},
		{"2027-01", "2127-01", 1200, false},
	} {
		got, passed := paymentsLeft(month(t, tc.open), month(t, tc.target))
		if got != tc.want || passed != tc.passed {
			t.Errorf("paymentsLeft(%s, %s) = %d, %v, want %d, %v", tc.open, tc.target, got, passed, tc.want, tc.passed)
		}
	}
}
