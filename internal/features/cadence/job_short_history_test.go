package cadence_test

import (
	"encoding/json"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/store/cadencedb"
)

type storedLevels struct {
	X4           *float64 `json:"x4"`
	X3           *float64 `json:"x3"`
	X2           *float64 `json:"x2"`
	Extended     *float64 `json:"extended"`
	VeryExtended *float64 `json:"veryExtended"`
}

func levelsOf(t *testing.T, r cadencedb.CadenceZone) *storedLevels {
	t.Helper()
	if r.PriceLevels == nil {
		return nil
	}
	var l storedLevels
	if err := json.Unmarshal(r.PriceLevels, &l); err != nil {
		t.Fatalf("price_levels %s: %v", r.PriceLevels, err)
	}
	return &l
}

// Three years of history, with the price 40% lower since September: the
// monthly reading is ranked on about 26 samples, so it is a short-history
// reading, and September, the lowest month it ever had, reads x3 where a full
// history would read x4. The other timeframes stay insufficient.
func TestZonesJobShortHistoryReading(t *testing.T) {
	stub := newGrowthStub(t, 200, "[]")
	app, svc := newEnv(t, stub)
	seedHistory(t, app, day(2023, time.November, 17), true)
	compute(t, app, svc, "AAPL", novNow)

	months := rowsFor(t, app, "AAPL", cadence.TimeframeMonth)
	forming, confirmed := months[len(months)-1], months[len(months)-2]
	for name, r := range map[string]cadencedb.CadenceZone{"forming": forming, "confirmed": confirmed} {
		if !r.ShortHistory || r.SampleCount < 15 || r.SampleCount > 59 {
			t.Fatalf("%s: short %v with %d samples", name, r.ShortHistory, r.SampleCount)
		}
		if r.Percentile == nil || *r.Percentile > 0.10 || r.Zone != string(cadence.ZoneX3) || str(r.TrendZone) != r.Zone {
			t.Errorf("%s: percentile %v zone %s trend zone %s, want x3", name, r.Percentile, r.Zone, str(r.TrendZone))
		}
		if r.RuleVersion != 3 || r.Basis != "trend" {
			t.Errorf("%s: rules %d basis %s", name, r.RuleVersion, r.Basis)
		}
		l := levelsOf(t, r)
		if l == nil {
			t.Fatalf("%s: no price levels on a served row", name)
		}
		if l.X4 != nil || l.VeryExtended != nil {
			t.Errorf("%s: short history stores x4 %v or very extended %v", name, l.X4, l.VeryExtended)
		}
		if l.X3 == nil || l.X2 == nil || l.Extended == nil || !(r.Close <= *l.X3 && *l.X3 < *l.X2 && *l.X2 < *l.Extended) {
			t.Errorf("%s: close %v levels %s", name, r.Close, r.PriceLevels)
		}
	}
	sept := months[len(months)-3]
	if !sept.PeriodEnd.Equal(day(2026, time.September, 30)) || sept.Percentile == nil || *sept.Percentile != 0 ||
		sept.Zone != string(cadence.ZoneX3) || sept.CappedZone != string(cadence.ZoneX3) || !sept.ShortHistory {
		t.Errorf("September %s: percentile %v zone %s capped %s short %v, want rank 0 shown as x3",
			sept.PeriodEnd.Format("2006-01-02"), sept.Percentile, sept.Zone, sept.CappedZone, sept.ShortHistory)
	}
	if forming.HistoryMonths != 37 || confirmed.HistoryMonths != 36 {
		t.Errorf("history months %d and %d, want 37 (Nov 2023 to Nov 2026) and 36", forming.HistoryMonths, confirmed.HistoryMonths)
	}
	// Only the two served rows carry levels; an early row is insufficient
	// and still says how much history led up to it.
	for _, r := range months[:len(months)-2] {
		if r.PriceLevels != nil {
			t.Fatalf("%s: price levels on a row the API does not serve", r.PeriodEnd.Format("2006-01"))
		}
	}
	if first := months[0]; first.Zone != string(cadence.ZoneInsufficient) || first.ShortHistory || first.HistoryMonths != 10 {
		t.Errorf("first row: zone %s short %v months %d", first.Zone, first.ShortHistory, first.HistoryMonths)
	}
	if got := stub.calls.Load(); got != 1 {
		t.Errorf("%d growth requests, want 1: a short-history reading is judged by the guard", got)
	}
	for _, tf := range []cadence.Timeframe{cadence.TimeframeWeek, cadence.TimeframeQuarter, cadence.TimeframeYear} {
		for _, r := range rowsFor(t, app, "AAPL", tf) {
			if r.Zone != string(cadence.ZoneInsufficient) || r.ShortHistory || r.PriceLevels != nil {
				t.Fatalf("%s %s: zone %s short %v levels %s", tf, r.PeriodEnd.Format("2006-01-02"), r.Zone, r.ShortHistory, r.PriceLevels)
			}
		}
	}
}

// A full history: the readings of its first years are short-history ones
// (15 to 59 samples), the current ones are not, and the served rows of every
// timeframe with a zone carry the levels.
func TestZonesJobStoresTrendPriceLevels(t *testing.T) {
	app, svc := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	compute(t, app, svc, "AAPL", novNow)
	for _, tf := range cadence.AllTimeframes() {
		rows := rowsFor(t, app, "AAPL", tf)
		withLevels := 0
		for i, r := range rows {
			if want := tf == cadence.TimeframeMonth && r.SampleCount >= 15 && r.SampleCount < 60; r.ShortHistory != want {
				t.Fatalf("%s %s: short history %v with %d samples", tf, r.PeriodEnd.Format("2006-01-02"), r.ShortHistory, r.SampleCount)
			}
			if r.PriceLevels == nil {
				continue
			}
			withLevels++
			if i < len(rows)-2 {
				t.Errorf("%s %s: levels on a row the API does not serve", tf, r.PeriodEnd.Format("2006-01-02"))
			}
			l := levelsOf(t, r)
			if l.X2 == nil || l.Extended == nil || !(*l.X2 < *l.Extended) {
				t.Errorf("%s: levels %s", tf, r.PeriodEnd.Format("2006-01-02"))
			}
		}
		newestRow := newest(rows)
		if newestRow.ShortHistory {
			t.Errorf("%s: the newest reading of a 12 year history is short", tf)
		}
		if ranked := newestRow.Zone != string(cadence.ZoneInsufficient); ranked != (newestRow.PriceLevels != nil) {
			t.Errorf("%s: newest zone %s, levels %s", tf, newestRow.Zone, newestRow.PriceLevels)
		}
		if tf == cadence.TimeframeMonth && withLevels != 2 {
			t.Errorf("M: %d rows with levels, want the forming and the confirmed one", withLevels)
		}
	}
}

// A valuation-led row keeps its levels in valuation_detail only.
func TestZonesJobValuationRowHasNoTrendLevels(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: &fundamentalsStub{factor: 2}, Rules: cadence.RulesFor(cadence.LensValuation)})
	r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth))
	if r.Basis != "valuation" || r.PriceLevels != nil || r.ValuationDetail == nil || r.ShortHistory {
		t.Errorf("basis %s levels %s detail %v short %v", r.Basis, r.PriceLevels, r.ValuationDetail != nil, r.ShortHistory)
	}
	// Back on the trend lens the same row gets trend levels.
	computeWith(t, app, cadence.ComputeOptions{Rules: cadence.RulesFor(cadence.LensTrend)})
	if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "trend" || r.PriceLevels == nil {
		t.Errorf("after the switch: basis %s levels %s", r.Basis, r.PriceLevels)
	}
}
