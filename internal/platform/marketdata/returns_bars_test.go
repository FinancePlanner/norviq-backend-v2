package marketdata

import (
	"context"
	"math"
	"testing"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

func rday(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// weekdayBars has one bar per weekday from `from` to `to`, priced by closeOn.
func weekdayBars(from, to time.Time, closeOn func(time.Time) float64) []marketdatadb.MarketPriceBarClosesRow {
	var out []marketdatadb.MarketPriceBarClosesRow
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		out = append(out, marketdatadb.MarketPriceBarClosesRow{Date: d, AdjustedClose: closeOn(d)})
	}
	return out
}

// stepClose is 100 until 2026, 110 from January, 120 from 15 June, 150 from
// 15 September and 180 on the last day, so each window has its own answer.
func stepClose(d time.Time) float64 {
	switch {
	case !d.Before(rday(2026, 12, 18)):
		return 180
	case !d.Before(rday(2026, 9, 15)):
		return 150
	case !d.Before(rday(2026, 6, 15)):
		return 120
	case d.Year() >= 2026:
		return 110
	}
	return 100
}

func pctIs(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

func TestComputeBarReturnsWindows(t *testing.T) {
	// 18 December 2026 is a Friday; today is the Monday after.
	bars := weekdayBars(rday(2025, 11, 3), rday(2026, 12, 18), stepClose)
	r, ok := ComputeBarReturns(bars, rday(2026, 12, 21))
	if !ok {
		t.Fatal("not ok")
	}
	if !r.AsOf.Equal(rday(2026, 12, 18)) {
		t.Errorf("asOf %s, want the newest bar", r.AsOf)
	}
	// 18 Sep -> 150, 18 Jun -> 120, 31 Dec 2025 -> 100, 18 Dec 2025 -> 100.
	if !pctIs(r.ThreeMonth, 20) || !pctIs(r.SixMonth, 50) || !pctIs(r.YearToDate, 80) || !pctIs(r.OneYear, 80) {
		t.Errorf("3M %v 6M %v YTD %v 1Y %v", pctOf(r.ThreeMonth), pctOf(r.SixMonth), pctOf(r.YearToDate), pctOf(r.OneYear))
	}
}

func pctOf(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// A window is never measured from the first bar: a symbol listed five months
// ago has a three-month return and nothing longer.
func TestComputeBarReturnsYoungListing(t *testing.T) {
	bars := weekdayBars(rday(2026, 7, 20), rday(2026, 12, 18), stepClose)
	r, ok := ComputeBarReturns(bars, rday(2026, 12, 21))
	if !ok || !pctIs(r.ThreeMonth, 20) {
		t.Fatalf("ok %v 3M %v", ok, pctOf(r.ThreeMonth))
	}
	if r.SixMonth != nil || r.YearToDate != nil || r.OneYear != nil {
		t.Errorf("windows before the listing: 6M %v YTD %v 1Y %v", pctOf(r.SixMonth), pctOf(r.YearToDate), pctOf(r.OneYear))
	}
}

func TestComputeBarReturnsEdges(t *testing.T) {
	bars := weekdayBars(rday(2025, 11, 3), rday(2026, 12, 18), stepClose)
	if _, ok := ComputeBarReturns(nil, rday(2026, 12, 21)); ok {
		t.Error("no bars gave returns")
	}
	if _, ok := ComputeBarReturns(bars, rday(2026, 12, 25)); !ok {
		t.Error("a bar 7 days old was refused")
	}
	if _, ok := ComputeBarReturns(bars, rday(2026, 12, 26)); ok {
		t.Error("a bar 8 days old gave returns to date")
	}
	// A gap of more than a week before the window start leaves it empty; the
	// one-year window, whose start has bars, still answers.
	var gapped []marketdatadb.MarketPriceBarClosesRow
	for _, b := range bars {
		if b.Date.Before(rday(2026, 9, 1)) || b.Date.After(rday(2026, 9, 20)) {
			gapped = append(gapped, b)
		}
	}
	r, ok := ComputeBarReturns(gapped, rday(2026, 12, 21))
	if !ok || r.ThreeMonth != nil || !pctIs(r.OneYear, 80) {
		t.Errorf("gap: ok %v 3M %v 1Y %v", ok, pctOf(r.ThreeMonth), pctOf(r.OneYear))
	}
	// A start on a weekend uses the session before it.
	sat := weekdayBars(rday(2026, 1, 5), rday(2026, 12, 21), func(time.Time) float64 { return 50 })
	if r, ok := ComputeBarReturns(sat, rday(2026, 12, 21)); !ok || !pctIs(r.SixMonth, 0) { // 21 June 2026 is a Sunday
		t.Errorf("weekend start: ok %v 6M %v", ok, pctOf(r.SixMonth))
	}
	zero := append([]marketdatadb.MarketPriceBarClosesRow(nil), bars...)
	zero[len(zero)-1].AdjustedClose = 0
	if _, ok := ComputeBarReturns(zero, rday(2026, 12, 21)); ok {
		t.Error("a zero close gave returns")
	}
}

func seedReturnBars(t *testing.T, fx *fixture, symbol string, bars []marketdatadb.MarketPriceBarClosesRow) {
	t.Helper()
	dates := make([]time.Time, len(bars))
	closes := make([]float64, len(bars))
	for i, b := range bars {
		dates[i], closes[i] = b.Date, b.AdjustedClose
	}
	if _, err := fx.pool.Exec(context.Background(),
		`INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		 SELECT $1, d, c, c, c, c, c, 'USD', 'yahoo' FROM unnest($2::date[], $3::float8[]) AS t(d, c)`,
		symbol, dates, closes); err != nil {
		t.Fatalf("seed bars: %v", err)
	}
}

// seedReturnHistory stores bars as the history job leaves them: with its
// anchor on the newest bar.
func seedReturnHistory(t *testing.T, fx *fixture, symbol string, bars []marketdatadb.MarketPriceBarClosesRow) {
	t.Helper()
	seedReturnBars(t, fx, symbol, bars)
	last := bars[len(bars)-1]
	if err := fx.q.UpsertMarketHistoryAnchor(context.Background(), marketdatadb.UpsertMarketHistoryAnchorParams{
		InstrumentKey: symbol, AnchorDate: last.Date, AnchorClose: last.AdjustedClose,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPeriodReturnsFallBackToStoredBars(t *testing.T) {
	bars := weekdayBars(rday(2025, 11, 3), rday(2026, 12, 18), stepClose)
	for name, setup := range map[string]func(fx *fixture){
		"fmp has no row":     func(fx *fixture) { fx.stub.on("/stable/stock-price-change", 200, []map[string]any{}) },
		"fmp row is empty":   func(fx *fixture) { fx.stub.on("/stable/stock-price-change", 200, []map[string]any{{"symbol": "RKLB"}}) },
		"fmp fails":          func(fx *fixture) { fx.stub.on("/stable/stock-price-change", 500, "down") },
		"fmp not configured": nil,
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t, false, setup != nil)
			if setup != nil {
				setup(fx)
			}
			fx.svc.Now = func() time.Time { return rday(2026, 12, 21) }
			seedReturnHistory(t, fx, "RKLB", bars)
			r, err := fx.svc.PeriodReturns(context.Background(), "rklb")
			if err != nil {
				t.Fatal(err)
			}
			if !pctIs(r.ThreeMonth, 20) || !pctIs(r.SixMonth, 50) || !pctIs(r.YearToDate, 80) || !pctIs(r.OneYear, 80) {
				t.Errorf("3M %v 6M %v YTD %v 1Y %v", pctOf(r.ThreeMonth), pctOf(r.SixMonth), pctOf(r.YearToDate), pctOf(r.OneYear))
			}
			if r.AsOf == nil || *r.AsOf != "2026-12-18" {
				t.Errorf("asOf %v, want the newest bar's date", r.AsOf)
			}
			if !fx.cache.Has("market:returns:fmp:RKLB") {
				t.Error("bar-derived returns were not cached")
			}
		})
	}
}

func TestPeriodReturnsOneYear(t *testing.T) {
	bars := weekdayBars(rday(2025, 11, 3), rday(2026, 12, 18), stepClose)
	ctx := context.Background()

	// FMP's own one-year figure wins and no bar is used.
	fx := newFixture(t, false, true)
	fx.svc.Now = func() time.Time { return rday(2026, 12, 21) }
	seedReturnHistory(t, fx, "AAPL", bars)
	fx.stub.on("/stable/stock-price-change", 200, []map[string]any{{"symbol": "AAPL", "3M": 4.5, "6M": -1, "ytd": 10, "1Y": 33}})
	r, _ := fx.svc.PeriodReturns(ctx, "AAPL")
	if !pctIs(r.OneYear, 33) || !pctIs(r.ThreeMonth, 4.5) || r.AsOf != nil {
		t.Errorf("fmp 1Y: 1Y %v 3M %v asOf %v", pctOf(r.OneYear), pctOf(r.ThreeMonth), r.AsOf)
	}

	// FMP without a one-year figure: that window alone comes from the bars.
	fx = newFixture(t, false, true)
	fx.svc.Now = func() time.Time { return rday(2026, 12, 21) }
	seedReturnHistory(t, fx, "AAPL", bars)
	fx.stub.on("/stable/stock-price-change", 200, []map[string]any{{"symbol": "AAPL", "3M": 4.5, "6M": -1, "ytd": 10}})
	r, _ = fx.svc.PeriodReturns(ctx, "AAPL")
	if !pctIs(r.OneYear, 80) || !pctIs(r.ThreeMonth, 4.5) || !pctIs(r.SixMonth, -1) || !pctIs(r.YearToDate, 10) {
		t.Errorf("mixed: 1Y %v 3M %v 6M %v YTD %v", pctOf(r.OneYear), pctOf(r.ThreeMonth), pctOf(r.SixMonth), pctOf(r.YearToDate))
	}
	if r.AsOf == nil || *r.AsOf != "2026-12-18" {
		t.Errorf("mixed: asOf %v", r.AsOf)
	}

	// FMP without it and no bars: the answer is FMP's, with no date.
	fx = newFixture(t, false, true)
	fx.stub.on("/stable/stock-price-change", 200, []map[string]any{{"symbol": "AAPL", "3M": 4.5}})
	r, _ = fx.svc.PeriodReturns(ctx, "AAPL")
	if r.OneYear != nil || r.AsOf != nil || !pctIs(r.ThreeMonth, 4.5) {
		t.Errorf("no bars: 1Y %v asOf %v 3M %v", pctOf(r.OneYear), r.AsOf, pctOf(r.ThreeMonth))
	}
}

func TestPeriodReturnsRefuseUnusableBars(t *testing.T) {
	bars := weekdayBars(rday(2025, 11, 3), rday(2026, 12, 18), stepClose)
	ctx := context.Background()

	// Stale: the newest bar is two months old.
	fx := newFixture(t, false, false)
	fx.svc.Now = func() time.Time { return rday(2027, 2, 20) }
	seedReturnHistory(t, fx, "RKLB", bars)
	if r, _ := fx.svc.PeriodReturns(ctx, "RKLB"); r.HasUsableWindows() || r.AsOf != nil || fx.cache.Has("market:returns:fmp:RKLB") {
		t.Errorf("stale bars gave %+v", r)
	}

	// Bars the history job never verified: no anchor.
	fx = newFixture(t, false, false)
	fx.svc.Now = func() time.Time { return rday(2026, 12, 21) }
	seedReturnBars(t, fx, "RKLB", bars)
	if r, _ := fx.svc.PeriodReturns(ctx, "RKLB"); r.HasUsableWindows() {
		t.Errorf("unanchored bars gave %+v", r)
	}

	// An anchor on a day with no stored bar.
	if err := fx.q.UpsertMarketHistoryAnchor(ctx, marketdatadb.UpsertMarketHistoryAnchorParams{
		InstrumentKey: "RKLB", AnchorDate: rday(2026, 12, 19), AnchorClose: 180,
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := fx.svc.PeriodReturns(ctx, "RKLB"); r.HasUsableWindows() {
		t.Errorf("an anchor without its bar gave %+v", r)
	}

	// A split half written: the anchor disagrees with the stored close.
	if err := fx.q.UpsertMarketHistoryAnchor(ctx, marketdatadb.UpsertMarketHistoryAnchorParams{
		InstrumentKey: "RKLB", AnchorDate: rday(2026, 12, 18), AnchorClose: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := fx.svc.PeriodReturns(ctx, "RKLB"); r.HasUsableWindows() {
		t.Errorf("inconsistent history gave %+v", r)
	}
	// With the anchor matching, the bars are used.
	if err := fx.q.UpsertMarketHistoryAnchor(ctx, marketdatadb.UpsertMarketHistoryAnchorParams{
		InstrumentKey: "RKLB", AnchorDate: rday(2026, 12, 18), AnchorClose: 180,
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := fx.svc.PeriodReturns(ctx, "RKLB"); !pctIs(r.OneYear, 80) {
		t.Errorf("matching anchor: 1Y %v", pctOf(r.OneYear))
	}
}
