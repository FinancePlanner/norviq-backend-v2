package cadence_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/store/marketdatadb"
	"norviq-api/internal/testutil"
)

// quarterlySeries reports ratio for every quarter of the seeded history, and
// last from the second quarter of 2026 on.
func quarterlySeries(ratio, last float64) []marketdata.BasicFinancialSeriesPoint {
	var out []marketdata.BasicFinancialSeriesPoint
	for y := 2014; y <= 2026; y++ {
		for _, md := range []string{"03-31", "06-30", "09-30", "12-31"} {
			p := marketdata.BasicFinancialSeriesPoint{Period: time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).Format("2006") + "-" + md, Value: ratio}
			if p.Period >= "2026-06-30" {
				p.Value = last
			}
			out = append(out, p)
		}
	}
	return out
}

// financials has four multiples; each moves from its usual value to
// factor times that value in the newest known quarter.
func financials(symbol string, factor float64) marketdata.BasicFinancialsResponse {
	q := map[string][]marketdata.BasicFinancialSeriesPoint{}
	for key, ratio := range map[string]float64{"peTTM": 20, "psTTM": 5, "pfcfTTM": 25, "evEbitdaTTM": 14} {
		q[key] = quarterlySeries(ratio, ratio*factor)
	}
	return marketdata.BasicFinancialsResponse{
		Symbol: symbol, MetricType: "all",
		Metric: map[string]marketdata.MetricValue{},
		Series: map[string]map[string][]marketdata.BasicFinancialSeriesPoint{"quarterly": q},
	}
}

type fundamentalsStub struct {
	factor float64
	err    error
	calls  int
}

func (f *fundamentalsStub) BasicFinancials(_ context.Context, symbol string) (marketdata.BasicFinancialsResponse, error) {
	f.calls++
	if f.err != nil {
		return marketdata.BasicFinancialsResponse{}, f.err
	}
	return financials(symbol, f.factor), nil
}

func computeWith(t *testing.T, app *testutil.App, o cadence.ComputeOptions) {
	t.Helper()
	if err := cadence.ComputeSymbol(context.Background(), app.Deps, o, "AAPL", novNow); err != nil {
		t.Fatalf("ComputeSymbol: %v", err)
	}
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestZonesJobValuationLeads(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: &fundamentalsStub{factor: 2}, Rules: cadence.RulesFor(cadence.LensValuation)})

	rows := rowsFor(t, app, "AAPL", cadence.TimeframeMonth)
	last := newest(rows)
	if last.Basis != "valuation" || last.Zone != string(cadence.ZoneVeryExtended) || str(last.ValuationZone) != last.Zone || last.RuleVersion != 2 {
		t.Fatalf("basis %s zone %s valuation %s rules %d", last.Basis, last.Zone, str(last.ValuationZone), last.RuleVersion)
	}
	if last.Percentile == nil || last.ValuationPercentile == nil || *last.Percentile != *last.ValuationPercentile {
		t.Error("percentile must be the valuation's")
	}
	if last.SampleCount < 60 || last.SampleCount > 120 {
		t.Errorf("sample_count = %d, want the valuation window's", last.SampleCount)
	}
	if last.TouchZone != nil {
		t.Errorf("touch_zone = %s, want none", *last.TouchZone)
	}
	// The trend reading is what the trend lens stores on its own.
	trend := cadence.Compute(barsOf(false), cadence.TimeframeMonth, cadence.DefaultRules, novNow)
	want := trend[len(trend)-1]
	if str(last.TrendZone) != string(want.Zone) || last.Trend == nil || *last.Trend != *want.Trend {
		t.Errorf("trend_zone %s, want %s", str(last.TrendZone), want.Zone)
	}

	withDetail := 0
	for _, r := range rows {
		if r.ValuationDetail != nil {
			withDetail++
		}
	}
	if withDetail != 2 {
		t.Errorf("%d rows have valuation_detail, want the two the API serves", withDetail)
	}
	var detail cadence.ValuationDTO
	if err := json.Unmarshal(last.ValuationDetail, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Multiples) != 4 || detail.Multiples[0].Metric != "pe" || detail.PriceLevels.X2 == nil || *detail.PriceLevels.X2 >= last.Close {
		t.Errorf("detail = %+v", detail)
	}

	for _, tf := range []cadence.Timeframe{cadence.TimeframeWeek, cadence.TimeframeQuarter, cadence.TimeframeYear} {
		if r := newest(rowsFor(t, app, "AAPL", tf)); r.Basis != "trend" || r.ValuationZone != nil || r.ValuationDetail != nil {
			t.Errorf("%s row carries valuation: basis %s", tf, r.Basis)
		}
	}
}

// barsOf is what seedBars stores, up to novNow.
func barsOf(drop bool) []cadence.Bar {
	var bars []cadence.Bar
	for d := barsStart; !d.After(novNow); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday {
			bars = append(bars, cadence.Bar{Date: d, Close: closeAt(d, drop)})
		}
	}
	return bars
}

func TestZonesJobGuardCapsLeadingZoneOnly(t *testing.T) {
	app, svc := newEnv(t, newGrowthStub(t, 200, weakGrowth))
	seedHistory(t, app, barsStart, true)
	computeWith(t, app, cadence.ComputeOptions{Growth: svc, Fundamentals: &fundamentalsStub{factor: 1}, Rules: cadence.RulesFor(cadence.LensValuation)})

	last := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth))
	if last.Basis != "valuation" || !deeperThanSteady(last.Zone) {
		t.Fatalf("basis %s zone %s, want a deep valuation zone", last.Basis, last.Zone)
	}
	if last.CappedZone != string(cadence.ZoneSteady) || str(last.ValuationZone) != last.Zone {
		t.Errorf("capped %s, valuation_zone %s", last.CappedZone, str(last.ValuationZone))
	}
}

func TestZonesJobSwitchBackClearsValuation(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	src := &fundamentalsStub{factor: 2}
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: src, Rules: cadence.RulesFor(cadence.LensValuation)})
	computeWith(t, app, cadence.ComputeOptions{Rules: cadence.RulesFor(cadence.LensTrend)})

	for _, r := range rowsFor(t, app, "AAPL", cadence.TimeframeMonth) {
		if r.Basis != "trend" || r.ValuationZone != nil || r.ValuationPercentile != nil || r.ValuationDetail != nil || r.RuleVersion != 1 {
			t.Fatalf("%s kept valuation values: %+v", r.PeriodEnd.Format("2006-01"), r)
		}
		if str(r.TrendZone) != r.Zone {
			t.Fatalf("%s trend_zone %s, zone %s", r.PeriodEnd.Format("2006-01"), str(r.TrendZone), r.Zone)
		}
	}
}

func TestZonesJobSkipsFundamentalsForETF(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	seedStock(t, app, "AAPL", "etf")
	src := &fundamentalsStub{factor: 2}
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: src, Rules: cadence.RulesFor(cadence.LensValuation)})
	if src.calls != 0 {
		t.Errorf("%d fundamentals calls for an ETF", src.calls)
	}
	if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "trend" {
		t.Errorf("basis = %s", r.Basis)
	}
}

func TestZonesJobFundamentalsFailureFallsBackToTrend(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: &fundamentalsStub{err: errors.New("down")}, Rules: cadence.RulesFor(cadence.LensValuation)})
	r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth))
	if r.Basis != "trend" || r.Zone != str(r.TrendZone) || r.Zone == string(cadence.ZoneInsufficient) {
		t.Errorf("basis %s zone %s trend %s", r.Basis, r.Zone, str(r.TrendZone))
	}
	if r.ValuationDetail != nil {
		t.Errorf("valuation_detail = %s, want null", r.ValuationDetail)
	}
}

// A listing of five and a half years can have a valuation zone while its
// trend still lacks samples. The guard must cover it all the same.
func TestZonesJobGuardsValuationWithoutTrend(t *testing.T) {
	app, svc := newEnv(t, newGrowthStub(t, 200, weakGrowth))
	seedHistory(t, app, day(2021, time.May, 3), true)
	computeWith(t, app, cadence.ComputeOptions{Growth: svc, Fundamentals: &fundamentalsStub{factor: 1}, Rules: cadence.RulesFor(cadence.LensValuation)})
	r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth))
	if str(r.TrendZone) != string(cadence.ZoneInsufficient) || !deeperThanSteady(r.Zone) {
		t.Fatalf("precondition: trend %s zone %s", str(r.TrendZone), r.Zone)
	}
	if !r.GuardChecked || r.CappedZone != string(cadence.ZoneSteady) {
		t.Errorf("checked %v capped %s, want the guard applied", r.GuardChecked, r.CappedZone)
	}
}

// sweepEnv answers Finnhub's /stock/metric: 500 for AAPL, figures for
// every other symbol.
func sweepEnv(t *testing.T) (*testutil.App, *marketdata.Service, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		symbol := r.URL.Query().Get("symbol")
		if symbol == "AAPL" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(financials(symbol, 2))
	}))
	t.Cleanup(srv.Close)
	app := testutil.NewApp(t, nil)
	svc := marketdata.NewFromSettings(
		marketdata.Settings{FinnhubAPIKey: "test", FinnhubBaseURL: srv.URL},
		marketdatadb.New(app.Deps.DB), nil, &http.Client{Timeout: 5 * time.Second}, slog.New(slog.DiscardHandler))
	svc.Cache = cache.NewMemory()
	seedHistory(t, app, barsStart, false)
	copyHistory(t, app, "MSFT")
	seedAutobuy(t, app, "AAPL")
	seedAutobuy(t, app, "MSFT")
	t.Setenv("CADENCE_HISTORY_SOURCE", "fmp")
	return app, svc, calls
}

func newestBasis(t *testing.T, app *testutil.App, symbol string) cadencedb.CadenceZone {
	t.Helper()
	rows := rowsFor(t, app, symbol, cadence.TimeframeMonth)
	if len(rows) == 0 {
		t.Fatalf("no rows for %s", symbol)
	}
	return newest(rows)
}

func TestSweepValuationContinuesAfterAFailure(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnv(t)
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	if r := newestBasis(t, app, "AAPL"); r.Basis != "trend" {
		t.Errorf("AAPL basis = %s, want trend after its failed fetch", r.Basis)
	}
	if r := newestBasis(t, app, "MSFT"); r.Basis != "valuation" {
		t.Errorf("MSFT basis = %s, want valuation", r.Basis)
	}
}

func TestSweepTrendLensAsksForNoFundamentals(t *testing.T) {
	for _, lens := range []string{"", "trend", "price"} {
		t.Setenv("CADENCE_ZONE_LENS", lens)
		app, svc, calls := sweepEnv(t)
		cadence.Sweep(context.Background(), app.Deps, svc, novNow)
		if n := calls.Load(); n != 0 {
			t.Errorf("lens %q: %d fundamentals calls", lens, n)
		}
		if r := newestBasis(t, app, "MSFT"); r.Basis != "trend" || r.RuleVersion != 1 {
			t.Errorf("lens %q: basis %s rules %d", lens, r.Basis, r.RuleVersion)
		}
	}
}

func TestParseLens(t *testing.T) {
	for _, c := range []struct {
		raw  string
		lens cadence.Lens
		ok   bool
	}{
		{"", cadence.LensTrend, true},
		{"trend", cadence.LensTrend, true},
		{" VALUATION ", cadence.LensValuation, true},
		{"price", cadence.LensTrend, false},
	} {
		if l, ok := cadence.ParseLens(c.raw); l != c.lens || ok != c.ok {
			t.Errorf("ParseLens(%q) = %s %v", c.raw, l, ok)
		}
	}
}
