package main

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
)

// fixtureLine is ten years of month-end bars and quarterly multiples whose
// drivers wobble, so zones move between months.
func fixtureLine(t *testing.T, symbol, typ string, withFinancials bool, stored [][]any) dumpLine {
	t.Helper()
	var bars [][]any
	quarterly := map[string][]map[string]any{}
	for m := 0; m < 120; m++ {
		end := time.Date(2014, time.February+time.Month(m), 0, 0, 0, 0, 0, time.UTC)
		c := 100 * math.Pow(1.01, float64(m)) * (1 + 0.2*math.Sin(float64(m)/5))
		bars = append(bars, []any{end.Format(time.DateOnly), c, c, "yahoo"})
		if withFinancials && m%3 == 2 {
			for k, wob := range map[string]float64{"peTTM": 7, "psTTM": 11, "pfcfTTM": 13} {
				driver := 1 + 0.3*math.Sin(float64(m)/wob)
				quarterly[k] = append(quarterly[k], map[string]any{"period": end.Format(time.DateOnly), "v": c / driver})
			}
		}
	}
	rec := map[string]any{
		"symbol": symbol, "type": typ, "bars": bars,
		"anchors": [][]any{{bars[len(bars)-1][0], bars[len(bars)-1][2]}},
		"stored":  stored,
	}
	if withFinancials {
		rec["financials"] = map[string]any{"series": map[string]any{"quarterly": quarterly}}
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var l dumpLine
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

var fixtureNow = time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)

func TestBuildSplitsFundsAndAlignsVariants(t *testing.T) {
	// The stored zones: one row the runner must reproduce, one it must not.
	probe := fixtureLine(t, "ACME", "EQUITY", true, nil)
	in := prepare(&probe, fixtureNow)
	ms := cadence.MonthlyZones(in.Bars, in.Ratios, cadence.BacktestOptions{Lens: cadence.LensValuation}, fixtureNow)
	last := ms[len(ms)-1]
	wrong := cadence.ZoneX4
	if last.Zone == wrong {
		wrong = cadence.ZoneSteady
	}
	day := last.PeriodEnd.Format(time.DateOnly)
	prev := ms[len(ms)-2].PeriodEnd.Format(time.DateOnly)
	stored := [][]any{
		{prev, string(wrong), "valuation", cadence.RuleVersion},
		{day, string(last.Zone), string(last.Basis), cadence.RuleVersion},
		{day, "x2", "trend", cadence.RuleVersion - 1}, // an older rule version is ignored
	}
	if ms[len(ms)-2].Zone == wrong {
		t.Fatalf("fixture: month %s already %s", prev, wrong)
	}

	lines := []dumpLine{
		fixtureLine(t, "ACME", "EQUITY", true, stored),
		fixtureLine(t, "FUND", "ETF", true, nil),
	}
	r, err := build(lines, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	if r.ComparableNames != 1 || len(r.TrendOnlyNames) != 1 || r.TrendOnlyNames[0] != "FUND" {
		t.Fatalf("comparable %d, trend-only %v", r.ComparableNames, r.TrendOnlyNames)
	}
	if len(r.Comparable) != 9 || len(r.TrendOnly) != 3 {
		t.Fatalf("%d comparable variants, %d trend-only", len(r.Comparable), len(r.TrendOnly))
	}
	for li := range windowLengths {
		want := r.Comparable[0].Stats[li].Windows
		for _, vr := range r.Comparable {
			if vr.Stats[li].Windows != want {
				t.Fatalf("%s: %d windows of length %d, want %d", vr.Variant.Name, vr.Stats[li].Windows, windowLengths[li], want)
			}
		}
	}
	if r.Comparable[0].Stats[0].Windows == 0 {
		t.Fatal("no 1-year windows: the fixture proves nothing")
	}
	if r.CrossCheck.Rows != 2 || r.CrossCheck.Match != 1 || len(r.CrossCheck.Mismatches) != 1 ||
		!strings.Contains(r.CrossCheck.Mismatches[0], "ACME "+prev) {
		t.Fatalf("cross-check %+v", r.CrossCheck)
	}
}

func TestRunRefusesADumpWithoutAnchors(t *testing.T) {
	l := fixtureLine(t, "ACME", "EQUITY", true, nil)
	l.Anchors = nil
	if _, err := build([]dumpLine{l}, fixtureNow); err == nil || !strings.Contains(err.Error(), "anchors") {
		t.Fatalf("err = %v, want a refusal naming anchors", err)
	}
	fund := fixtureLine(t, "FUND", "ETF", false, nil)
	if _, err := build([]dumpLine{fund}, fixtureNow); err == nil || !strings.Contains(err.Error(), "comparable") {
		t.Fatalf("err = %v, want a refusal naming comparable symbols", err)
	}
}

func TestPrepareCountsAdjustedCloses(t *testing.T) {
	line := `{"symbol":"DIV","type":"EQUITY","financials":null,
	  "bars":[["2023-02-28",100,99,"yahoo"],["2023-03-31",100,100,"yahoo"]],
	  "anchors":[["2023-03-31",100]]}`
	var l dumpLine
	if err := json.Unmarshal([]byte(line), &l); err != nil {
		t.Fatal(err)
	}
	in := prepare(&l, time.Date(2023, 4, 15, 0, 0, 0, 0, time.UTC))
	if in.AdjustedDiffers != 1 || in.Bars[0].Close != 99 {
		t.Fatalf("adjusted differs %d, first close %v", in.AdjustedDiffers, in.Bars[0].Close)
	}
}

func TestTraceListsEveryMonth(t *testing.T) {
	l := fixtureLine(t, "ACME", "EQUITY", true, nil)
	var buf bytes.Buffer
	if err := trace(&buf, []dumpLine{l}, fixtureNow, "ACME@2022-01", cadence.BacktestOptions{Lens: cadence.LensValuation}, 12); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"2022-02-28", "2023-01-31", "cadence end", "plain end"} {
		if !strings.Contains(out, want) {
			t.Errorf("trace lacks %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "\n2022-") + strings.Count(out, "\n2023-"); n != 12 {
		t.Errorf("%d month rows, want 12:\n%s", n, out)
	}
	if err := trace(&buf, []dumpLine{l}, fixtureNow, "NONE@2022-01", cadence.BacktestOptions{}, 12); err == nil {
		t.Error("tracing an absent symbol should fail")
	}
}

// TestFullHistoryMirrorsTheJobForRecentMonths: the job cuts at 21 years;
// for the months it computes today, keeping older bars changes nothing.
func TestFullHistoryMirrorsTheJobForRecentMonths(t *testing.T) {
	var bars []cadence.Bar
	ratios := map[cadence.Metric][]cadence.Ratio{}
	for m := 0; m < 12*26; m++ {
		end := time.Date(1998, time.February+time.Month(m), 0, 0, 0, 0, 0, time.UTC)
		c := 50 * math.Pow(1.008, float64(m)) * (1 + 0.25*math.Sin(float64(m)/7))
		bars = append(bars, cadence.Bar{Date: end, Close: c})
		if m%3 == 2 {
			for k, wob := range map[cadence.Metric]float64{cadence.MetricPE: 5, cadence.MetricPS: 9, cadence.MetricPFCF: 4} {
				ratios[k] = append(ratios[k], cadence.Ratio{QuarterEnd: end, Value: c / (1 + 0.3*math.Sin(float64(m)/wob))})
			}
		}
	}
	now := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)
	var cut []cadence.Bar
	for _, b := range bars {
		if !b.Date.Before(now.AddDate(-21, 0, 0)) {
			cut = append(cut, b)
		}
	}
	o := cadence.BacktestOptions{Lens: cadence.LensValuation}
	full := cadence.MonthlyZones(bars, ratios, o, now)
	job := cadence.MonthlyZones(cut, ratios, o, now)
	byEnd := map[time.Time]cadence.MonthZone{}
	for _, m := range job {
		byEnd[m.PeriodEnd] = m
	}
	checked := 0
	for _, m := range full {
		if m.PeriodEnd.Before(now.AddDate(-5, 0, 0)) {
			continue
		}
		checked++
		if byEnd[m.PeriodEnd] != m {
			t.Fatalf("%v: full %+v, job %+v", m.PeriodEnd, m, byEnd[m.PeriodEnd])
		}
	}
	if checked < 50 {
		t.Fatalf("checked %d months", checked)
	}
}

func TestReportSaysWhatItChecked(t *testing.T) {
	lines := []dumpLine{
		fixtureLine(t, "ACME", "EQUITY", true, nil),
		fixtureLine(t, "FUND", "ETF", false, nil),
	}
	r, err := build(lines, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	r.NoZone = []string{"BARE"}
	var buf bytes.Buffer
	if err := writeReport(&buf, r); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"| Skipped |",         // symbols with no window of that length
		"Window starts from ", // the calendar span behind each table
		"not run: the dump holds no stored zone",
		"No confirmed zone (the job writes only insufficient rows): BARE",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	if strings.Contains(out, "-0%") {
		t.Error("report prints -0%")
	}
}

func TestTraceWarnsOutsideTheCountedWindows(t *testing.T) {
	l := fixtureLine(t, "ACME", "EQUITY", true, nil)
	var buf bytes.Buffer
	// 2014 is before ACME's first valuation-led month.
	if err := trace(&buf, []dumpLine{l}, fixtureNow, "ACME@2015-01", cadence.BacktestOptions{Lens: cadence.LensTrend}, 12); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "not counted in the report") {
		t.Errorf("no warning:\n%s", buf.String())
	}
	buf.Reset()
	if err := trace(&buf, []dumpLine{l}, fixtureNow, "ACME@2022-01", cadence.BacktestOptions{Lens: cadence.LensValuation}, 12); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "not counted") {
		t.Errorf("warned on a counted window:\n%s", buf.String())
	}
}

// TestCrossCheckUsesTheJobsWindow: the stored rows came from the job, which
// saw only 21 years back from its run. The cross-check must compare against
// that, not against the full history the backtest uses.
func TestCrossCheckUsesTheJobsWindow(t *testing.T) {
	var rows [][]any
	var bars []cadence.Bar
	quarterly := map[string][]map[string]any{}
	for m := 0; m < 12*26; m++ {
		end := time.Date(1998, time.February+time.Month(m), 0, 0, 0, 0, 0, time.UTC)
		c := 50 * math.Pow(1.008, float64(m)) * (1 + 0.25*math.Sin(float64(m)/7))
		rows = append(rows, []any{end.Format(time.DateOnly), c, c, "yahoo"})
		bars = append(bars, cadence.Bar{Date: end, Close: c})
		if m%3 == 2 {
			for k, wob := range map[string]float64{"peTTM": 5, "psTTM": 9, "pfcfTTM": 4} {
				quarterly[k] = append(quarterly[k], map[string]any{"period": end.Format(time.DateOnly), "v": c / (1 + 0.3*math.Sin(float64(m)/wob))})
			}
		}
	}
	now := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)
	var cut []cadence.Bar
	for _, b := range bars {
		if !b.Date.Before(now.AddDate(-21, 0, 0)) {
			cut = append(cut, b)
		}
	}
	raw, _ := json.Marshal(map[string]any{"series": map[string]any{"quarterly": quarterly}})
	var l dumpLine
	l.Financials = raw
	in := prepare(&dumpLine{Symbol: "X", Financials: raw, Bars: []barRow{{Date: now.AddDate(0, 0, -1), Close: 1, Adjusted: 1}}, Anchors: []anchorRow{{Date: now.AddDate(0, 0, -1), Close: 1}}}, now)
	o := cadence.BacktestOptions{Lens: cadence.LensValuation}
	full := cadence.MonthlyZones(bars, in.Ratios, o, now)
	job := cadence.MonthlyZones(cut, in.Ratios, o, now)
	byEnd := map[time.Time]cadence.MonthZone{}
	for _, m := range full {
		byEnd[m.PeriodEnd] = m
	}
	var stored [][]any
	for _, m := range job {
		if f, ok := byEnd[m.PeriodEnd]; ok && (f.Zone != m.Zone || f.Basis != m.Basis) {
			stored = append(stored, []any{m.PeriodEnd.Format(time.DateOnly), string(m.Zone), string(m.Basis), cadence.RuleVersion})
		}
	}
	if len(stored) == 0 {
		t.Fatal("fixture: full and cut history agree everywhere; the test proves nothing")
	}
	rec, _ := json.Marshal(map[string]any{
		"symbol": "OLD", "type": "EQUITY", "bars": rows, "financials": json.RawMessage(raw),
		"anchors": [][]any{{rows[len(rows)-1][0], rows[len(rows)-1][2]}}, "stored": stored,
	})
	if err := json.Unmarshal(rec, &l); err != nil {
		t.Fatal(err)
	}
	r, err := build([]dumpLine{l}, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.CrossCheck.Rows != len(stored) || r.CrossCheck.Match != len(stored) {
		t.Fatalf("cross-check %d of %d, want all %d: %v", r.CrossCheck.Match, r.CrossCheck.Rows, len(stored), r.CrossCheck.Mismatches)
	}
}
