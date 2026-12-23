package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
)

func monthSeries(symbol string, start int, closes []float64, zone cadence.Zone) series {
	months := make([]cadence.MonthZone, len(closes))
	for i, c := range closes {
		months[i] = cadence.MonthZone{
			PeriodEnd: time.Date(2020, time.February+time.Month(i), 0, 0, 0, 0, 0, time.UTC),
			Close:     c, Zone: zone, Basis: cadence.LensValuation,
		}
	}
	return series{Symbol: symbol, Months: months, Start: start}
}

func ramp(n int, from, step float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = from + step*float64(i)
	}
	return out
}

func TestReportCountsAheadAndBehind(t *testing.T) {
	all := []series{
		// Rising and always extended: with Extended at 0, Cadence never buys
		// and holds cash while the price climbs. Behind in both windows.
		monthSeries("UP", 0, ramp(14, 10, 1), cadence.ZoneExtended),
		// Falling and always extended: cash beats shares. Ahead in both.
		monthSeries("DOWN", 0, ramp(14, 30, -1), cadence.ZoneExtended),
		// Steady: Cadence is plain DCA. Tied; starts at 1, so one window.
		monthSeries("FLAT", 1, ramp(14, 10, 0.5), cadence.ZoneSteady),
		// Too short for a 12-month window.
		monthSeries("NEW", 0, ramp(10, 10, 1), cadence.ZoneSteady),
	}
	got := statsFor(all, cadence.BacktestOptions{ExtendedMultiplier: 0}, 12)
	if got.Windows != 5 || got.Stocks != 3 || got.Skipped != 1 {
		t.Fatalf("windows %d stocks %d skipped %d, want 5 3 1", got.Windows, got.Stocks, got.Skipped)
	}
	near := func(name string, v, want float64) {
		t.Helper()
		if math.Abs(v-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, v, want)
		}
	}
	if !got.FirstStart.Equal(time.Date(2020, 1, 31, 0, 0, 0, 0, time.UTC)) || !got.LastEnd.Equal(time.Date(2021, 2, 28, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("windows span %v .. %v", got.FirstStart, got.LastEnd)
	}
	near("ahead", got.Ahead, 2.0/5)
	near("behind", got.Behind, 2.0/5)
	near("tied", got.Tied, 1.0/5)
	near("median ratio", got.MedianRatio, 1)
	near("median of stock medians", got.MedianStockMedian, 1)
	// UP's first window loses most: plain buys at 11..22 and ends at 22,
	// worth about 16.8 against Cadence's 12 in cash (the second, about 16.4).
	upFirst := 12 / (22 * sumInv(ramp(12, 11, 1)))
	near("p10", got.P10Ratio, upFirst)
	// The best window is DOWN's: the larger of its two ratios.
	downBest := math.Max(12/(18*sumInv(ramp(12, 29, -1))), 12/(17*sumInv(ramp(12, 28, -1))))
	near("p90", got.P90Ratio, downBest)
	// UP and DOWN bank all 12 contributions, FLAT none: median of
	// [12, 12, 12, 12, 0] is 12.
	near("median max idle", got.MedianMaxIdle, 12)

	// With Extended at 1 every side is plain DCA: all tied.
	got = statsFor(all, cadence.BacktestOptions{ExtendedMultiplier: 1}, 12)
	near("tied at 1x", got.Tied, 1)
}

func sumInv(prices []float64) float64 {
	s := 0.0
	for _, p := range prices {
		s += 1 / p
	}
	return s
}

func TestStatsSkipWindowsAcrossAGap(t *testing.T) {
	s := monthSeries("GAP", 0, ramp(14, 10, 1), cadence.ZoneSteady)
	// Drop March 2020: every 12-entry window from January spans 13 months.
	s.Months = append(s.Months[:2:2], s.Months[3:]...)
	got := statsFor([]series{s}, cadence.BacktestOptions{}, 12)
	// Entries 0..12 hold Jan 2020 .. Feb 2021 without March. The only
	// 12-entry window, from entry 0, spans 13 calendar months.
	if got.Windows != 0 || got.Skipped != 1 {
		t.Fatalf("windows %d skipped %d, want 0 1", got.Windows, got.Skipped)
	}
}

func TestPrepareDumpLine(t *testing.T) {
	// The exact keys dump.sql writes, and the cached Finnhub payload shape.
	line := `{"symbol":"ACME","type":"EQUITY",
	  "financials":{"symbol":"ACME","metricType":"all","metric":{},"series":{"quarterly":{
	    "peTTM":[{"period":"2023-03-31","v":20},{"period":"2023-06-30","v":21}],
	    "psTTM":[{"period":"2023-03-31","v":5}]}}},
	  "bars":[["2023-01-31",100,100,"yahoo"],["2023-02-28",101,101,"yahoo"],["2023-03-31",250,250,"fmp"]],
	  "anchors":[["2023-03-31",250]]}`
	var l dumpLine
	if err := json.Unmarshal([]byte(line), &l); err != nil {
		t.Fatal(err)
	}
	in := prepare(&l, time.Date(2023, 4, 15, 0, 0, 0, 0, time.UTC))
	if in.Skip != "" || in.IsFund || len(in.Bars) != 3 {
		t.Fatalf("prepared %+v", in)
	}
	if in.Quarters[cadence.MetricPE] != 2 || in.Quarters[cadence.MetricPS] != 1 || in.Quarters[cadence.MetricPFCF] != 0 {
		t.Errorf("quarters %v", in.Quarters)
	}
	notes := strings.Join(in.Notes, "\n")
	for _, want := range []string{"providers: fmp, yahoo", "month-end jump"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes %q lack %q", notes, want)
		}
	}

	for name, tc := range map[string]struct {
		line, skip, note string
		fund             bool
	}{
		"no bars":        {`{"symbol":"X","type":null,"financials":null,"bars":null,"anchors":null}`, "no bars", "", false},
		"no anchor":      {`{"symbol":"X","type":"ETF","financials":null,"bars":[["2023-03-31",10,10,"yahoo"]],"anchors":null}`, "no anchor", "", true},
		"anchor differs": {`{"symbol":"X","type":"EQUITY","financials":null,"bars":[["2023-03-31",10,10,"yahoo"]],"anchors":[["2023-03-31",20]]}`, "anchor close differs from stored close", "", false},
		"anchor missing": {`{"symbol":"X","type":"EQUITY","financials":null,"bars":[["2023-03-31",10,10,"yahoo"]],"anchors":[["2023-03-30",10]]}`, "no stored bar on anchor date", "", false},
		"empty ratios":   {`{"symbol":"X","type":"mutualfund","financials":{"series":{}},"bars":[["2023-03-31",10,10,"yahoo"]],"anchors":[["2023-03-31",10]]}`, "", "financials present but no quarterly ratio parsed", true},
	} {
		var l dumpLine
		if err := json.Unmarshal([]byte(tc.line), &l); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		in := prepare(&l, time.Date(2023, 4, 15, 0, 0, 0, 0, time.UTC))
		if in.Skip != tc.skip || in.IsFund != tc.fund {
			t.Errorf("%s: skip %q fund %v, want %q %v", name, in.Skip, in.IsFund, tc.skip, tc.fund)
		}
		if tc.note != "" && !strings.Contains(strings.Join(in.Notes, "\n"), tc.note) {
			t.Errorf("%s: notes %v lack %q", name, in.Notes, tc.note)
		}
	}
}

func TestPrepareKeepsFullHistory(t *testing.T) {
	// The job cuts 21 years back from the day it runs; at a past month it
	// would have cut back from that month. The engine's own ranking windows
	// (15 and 10 years) already keep each month to its past, so the runner
	// keeps every bar up to now.
	line := `{"symbol":"OLD","type":"EQUITY","financials":null,
	  "bars":[["2000-01-31",1,1,"yahoo"],["2002-12-31",2,2,"yahoo"],["2023-03-31",3,3,"yahoo"],["2023-05-31",4,4,"yahoo"]],
	  "anchors":[["2023-03-31",3]]}`
	var l dumpLine
	if err := json.Unmarshal([]byte(line), &l); err != nil {
		t.Fatal(err)
	}
	in := prepare(&l, time.Date(2023, 4, 15, 0, 0, 0, 0, time.UTC))
	if len(in.Bars) != 3 || !in.Bars[0].Date.Equal(time.Date(2000, 1, 31, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("bars %+v", in.Bars)
	}
}

func TestZoneDiagnostics(t *testing.T) {
	s := monthSeries("D", 0, ramp(6, 10, 0), cadence.ZoneSteady)
	for i, z := range []cadence.Zone{cadence.ZoneExtended, cadence.ZoneVeryExtended, cadence.ZoneExtended, cadence.ZoneX2, cadence.ZoneX4, cadence.ZoneSteady} {
		s.Months[i].Zone = z
	}
	// Buys at months 1..5, sized by the month before: 0, 0 (bank 2),
	// extended 0 (bank 3), x2 wants 2 with 4 banked (funded, bank 2), x4
	// wants 4 with 3 banked (short).
	d := diagnose([]series{s}, cadence.BacktestOptions{})
	if d.Months != 6 || d.Extended != 3 || d.AboveOne != 2 || d.BigBuys != 2 || d.BigBuysFunded != 1 {
		t.Fatalf("diag %+v", d)
	}
}
