package marketmood

import (
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

// weekdays lists n weekdays ending on last, oldest first.
func weekdays(last string, n int) []string {
	d, err := time.Parse(time.DateOnly, last)
	if err != nil {
		panic(err)
	}
	out := make([]string, n)
	for i := n - 1; i >= 0; d = d.AddDate(0, 0, -1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		out[i] = d.Format(time.DateOnly)
		i--
	}
	return out
}

// wave is a series that rises and falls, so every input has a spread of
// values to rank against.
func wave(days []string, base, swing, period float64) map[string]float64 {
	out := make(map[string]float64, len(days))
	for i, d := range days {
		out[d] = base + swing*math.Sin(2*math.Pi*float64(i)/period)
	}
	return out
}

func caps(days []string, n int) []map[string]float64 {
	out := make([]map[string]float64, n)
	for i := range out {
		out[i] = wave(days, 100, 10, 90+float64(i))
	}
	return out
}

func testInputs(days []string) Inputs {
	return Inputs{
		SP500: wave(days, 5000, 400, 240), VIX: wave(days, 20, 6, 110),
		Treasuries: wave(days, 95, 2, 170), Junk: wave(days, 80, 3, 130),
		Caps: caps(days, minCaps),
	}
}

// enough is about five years of sessions, what the job fetches.
const enough = 1250

func TestBandFor(t *testing.T) {
	for score, want := range map[int]Band{
		0: BandExtremeFear, 24: BandExtremeFear, 25: BandFear, 44: BandFear, 45: BandNeutral,
		55: BandNeutral, 56: BandGreed, 75: BandGreed, 76: BandExtremeGreed, 100: BandExtremeGreed,
	} {
		if got := BandFor(score); got != want {
			t.Errorf("BandFor(%d) = %s, want %s", score, got, want)
		}
	}
}

func TestComputeEndsOnTheRequestedSession(t *testing.T) {
	days := weekdays("2026-12-24", enough)
	rs := Compute(testInputs(days), "2026-12-24")
	if len(rs) == 0 {
		t.Fatal("no readings")
	}
	last := rs[len(rs)-1]
	if last.Date != "2026-12-24" {
		t.Errorf("last date = %s", last.Date)
	}
	if want := enough - (trendDays - 1) - (rankWindow - 1); len(rs) != want {
		t.Errorf("readings = %d, want %d", len(rs), want)
	}
	keys := make([]string, 0, len(last.Components))
	sum := 0.0
	for _, c := range last.Components {
		keys = append(keys, c.Key)
		sum += float64(c.Score)
	}
	if want := []string{"trend", "volatility", "breadth", "treasuries", "junk"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys = %v", keys)
	}
	// Components are rounded for display, so allow their rounding.
	if math.Abs(sum/5-float64(last.Score)) > 1 {
		t.Errorf("score %d is not the average of %v", last.Score, last.Components)
	}
	if last.Band != BandFor(last.Score) {
		t.Errorf("band %s for score %d", last.Band, last.Score)
	}
}

// A calm market that ends in a surge reads as greed, and one that ends in a
// crash reads as fear.
func TestComputeDirection(t *testing.T) {
	days := weekdays("2026-12-24", enough)
	shock := func(sign float64) Reading {
		in := testInputs(days)
		for i, d := range days[enough-10:] {
			k := sign * float64(i+1) / 10
			in.SP500[d] = 5000 * (1 + 0.4*k)
			in.VIX[d] = 20 * (1 - 0.8*k)
			in.Junk[d] = 80 * (1 + 0.3*k)
			in.Treasuries[d] = 95
			for _, c := range in.Caps {
				c[d] = 100 * (1 + 0.5*k)
			}
		}
		rs := Compute(in, "2026-12-24")
		return rs[len(rs)-1]
	}
	if r := shock(1); r.Band != BandExtremeGreed {
		t.Errorf("surge = %+v", r)
	}
	if r := shock(-1); r.Band != BandExtremeFear {
		t.Errorf("crash = %+v", r)
	}
}

// Yahoo sends an unfinished bar for the day in progress; it must not count.
func TestComputeIgnoresLaterBars(t *testing.T) {
	days := weekdays("2026-12-28", enough+1)
	in := testInputs(days)
	in.SP500["2026-12-28"], in.VIX["2026-12-28"] = 1, 900
	got := Compute(in, "2026-12-25")
	delete(in.SP500, "2026-12-28")
	delete(in.VIX, "2026-12-28")
	want := Compute(in, "2026-12-25")
	if len(got) == 0 || !reflect.DeepEqual(got, want) {
		t.Error("a bar after the session changed the readings")
	}
}

func TestComputePastReadingsNeverChange(t *testing.T) {
	days := weekdays("2026-12-24", enough)
	in := testInputs(days)
	full := Compute(in, "2026-12-24")
	short := Compute(in, "2026-12-23")
	if !reflect.DeepEqual(full[:len(full)-1], short) {
		t.Error("the newest session changed earlier readings")
	}
}

func TestComputeNeedsEveryInput(t *testing.T) {
	days := weekdays("2026-12-24", enough)
	for name, breakIt := range map[string]func(*Inputs){
		"sp500":      func(in *Inputs) { delete(in.SP500, "2026-12-24") },
		"vix":        func(in *Inputs) { delete(in.VIX, "2026-12-24") },
		"treasuries": func(in *Inputs) { delete(in.Treasuries, "2026-12-24") },
		"junk":       func(in *Inputs) { delete(in.Junk, "2026-12-24") },
		"breadth":    func(in *Inputs) { delete(in.Caps[0], "2026-12-24") },
	} {
		in := testInputs(days)
		breakIt(&in)
		rs := Compute(in, "2026-12-24")
		if len(rs) == 0 || rs[len(rs)-1].Date != "2026-12-23" {
			t.Errorf("%s missing: want the last reading on 2026-12-23, got %d readings", name, len(rs))
		}
	}
	if rs := Compute(testInputs(weekdays("2026-12-24", 800)), "2026-12-24"); rs != nil {
		t.Errorf("short history gave %d readings", len(rs))
	}
	if rs := Compute(Inputs{}, "2026-12-24"); rs != nil {
		t.Error("no input gave readings")
	}
}

func reading(date string, score int) Reading {
	return Reading{Date: date, Score: score, Band: BandFor(score)}
}

func TestComparisons(t *testing.T) {
	rs := []Reading{
		reading("2025-12-23", 61),
		reading("2026-11-24", 7),
		reading("2026-12-17", 21),
		reading("2026-12-23", 54),
		reading("2026-12-24", 62),
	}
	want := []Comparison{
		{Period: "previous_close", Reading: rs[3]},
		{Period: "week", Reading: rs[2]},
		{Period: "month", Reading: rs[1]},
		{Period: "year", Reading: rs[0]}, // 24 Dec 2025 has no reading: the one before it
	}
	if got := Comparisons(rs); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// Less than a year of history: the year is left out, not zero.
	if got := Comparisons(rs[1:]); len(got) != 3 || got[2].Period != "month" {
		t.Errorf("short history: %+v", got)
	}
	// Nothing within a week of the date asked for is no comparison either.
	if got := Comparisons([]Reading{reading("2025-06-01", 40), rs[3], rs[4]}); len(got) != 1 {
		t.Errorf("far away reading used: %+v", got)
	}
	if got := Comparisons(nil); len(got) != 0 {
		t.Errorf("empty: %+v", got)
	}
}

func TestComparisonsAtMonthEnd(t *testing.T) {
	rs := []Reading{reading("2027-02-26", 1), reading("2027-03-03", 2), reading("2027-03-30", 3), reading("2027-03-31", 4)}
	got := Comparisons(rs)
	if len(got) != 2 || got[1].Period != PeriodMonth || got[1].Date != "2027-02-26" {
		t.Errorf("a month before 31 March: %+v", got)
	}
	if d := monthsBefore(time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), 12).Format(time.DateOnly); d != "2027-02-28" {
		t.Errorf("a year before 29 February: %s", d)
	}
}

// Two stored readings with a session missing between them are not two closes in a row.
func TestNextAlertNeedsConsecutiveSessions(t *testing.T) {
	if _, ok := NextAlert("", []Reading{reading("2026-12-22", 60), reading("2026-12-24", 62)}); ok {
		t.Error("alerted across a missing session")
	}
	// 25 December is a holiday and the 26th and 27th a weekend.
	if _, ok := NextAlert("", []Reading{reading("2026-12-24", 60), reading("2026-12-28", 62)}); !ok {
		t.Error("a long weekend broke the row")
	}
}

func TestAlertsAfterNeutralSpellStayQuiet(t *testing.T) {
	var rs []Reading
	for i, d := range weekdays("2026-12-24", 8) {
		rs = append(rs, reading(d, []int{30, 31, 50, 50, 40, 41, 20, 21}[i]))
	}
	var got []Band
	for _, r := range alertsAfter("", "", rs) {
		got = append(got, r.Band)
	}
	if !reflect.DeepEqual(got, []Band{BandFear, BandExtremeFear}) {
		t.Errorf("got %v", got)
	}
}

func TestNextAlert(t *testing.T) {
	tests := []struct {
		name   string
		last   Band
		scores []int
		want   Band
	}{
		{"one close is not enough", "", []int{50, 62}, ""},
		{"second close alerts", "", []int{60, 62}, BandGreed},
		{"spike then back", BandGreed, []int{30, 50}, ""},
		{"different bands on one side wait", "", []int{40, 20}, ""},
		{"neutral never alerts", BandFear, []int{50, 51}, ""},
		{"the same side again", BandFear, []int{40, 41}, ""},
		{"deeper", BandFear, []int{20, 10}, BandExtremeFear},
		{"shallower", BandExtremeFear, []int{30, 31}, ""},
		{"greed deeper", BandGreed, []int{80, 90}, BandExtremeGreed},
		{"side change", BandExtremeFear, []int{57, 62}, BandGreed},
		{"single reading", "", []int{10}, ""},
		{"none", "", nil, ""},
	}
	for _, tc := range tests {
		var rs []Reading
		for i, s := range tc.scores {
			rs = append(rs, reading(fmt.Sprintf("2026-12-%02d", i+1), s))
		}
		got, ok := NextAlert(tc.last, rs)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: got %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}
