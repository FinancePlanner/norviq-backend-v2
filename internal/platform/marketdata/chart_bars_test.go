package marketdata

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

const (
	eodPath = "/stable/historical-price-eod/light"
	// fmpClose tells an answer from FMP apart from one from stored closes.
	fmpClose = 7.0
)

// chartFixture has a clock on Monday 21 December 2026 and, with FMP, a stub
// that answers one daily point. FMP's own cache is off, so the stub's call
// count shows what the chart asked for.
func chartFixture(t *testing.T, withFMP bool) *fixture {
	t.Helper()
	fx := newFixture(t, false, withFMP)
	fx.svc.Now = func() time.Time { return time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC) }
	if withFMP {
		fx.svc.FMP.Cache = nil
		fx.stub.on(eodPath, 200, []map[string]any{{"symbol": "AAPL", "date": "2026-12-18", "price": fmpClose, "volume": 10}})
	}
	return fx
}

func chartClose(d time.Time) float64 { return 100 + float64(d.YearDay()) }

// seedChart stores verified weekday bars whose other price columns differ from
// the close, so an answer read from the wrong column shows.
func seedChart(t *testing.T, fx *fixture, symbol, provider string, from, to time.Time) []marketdatadb.MarketPriceBarClosesRow {
	t.Helper()
	bars := weekdayBars(from, to, chartClose)
	seedReturnHistory(t, fx, symbol, bars)
	execSQL(t, fx, `UPDATE market_price_bars SET provider = $2, currency = 'EUR', volume = 5,
		adjusted_close = close / 2, open = close - 1, high = close + 2, low = close - 2
		WHERE instrument_key = $1`, symbol, provider)
	return bars
}

// seedTwoYears is seedChart from December 2024 to the last session.
func seedTwoYears(t *testing.T, fx *fixture, symbol, provider string) {
	t.Helper()
	seedChart(t, fx, symbol, provider, rday(2024, 12, 2), rday(2026, 12, 18))
}

func execSQL(t *testing.T, fx *fixture, sql string, args ...any) {
	t.Helper()
	if _, err := fx.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// addPartialBar stores what the history job can leave for today: a price from
// the middle of the session, newer than the anchor.
func addPartialBar(t *testing.T, fx *fixture, symbol string) {
	t.Helper()
	execSQL(t, fx, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ($1, '2026-12-21', 999, 999, 999, 999, 999, 'EUR', 'fmp')`, symbol)
}

func priceChart(t *testing.T, fx *fixture, symbol, rng string) PriceChartSeries {
	t.Helper()
	series, err := fx.svc.PriceChart(context.Background(), symbol, rng)
	if err != nil {
		t.Fatalf("price chart %s %s: %v", symbol, rng, err)
	}
	return series
}

func TestPriceChartUsesStoredCloses(t *testing.T) {
	for name, tc := range map[string]struct {
		provider string
		yahoo    bool
	}{
		"fmp bars, flag off":  {provider: "fmp"},
		"yahoo bars, flag on": {provider: ProviderYahoo, yahoo: true},
	} {
		t.Run(name, func(t *testing.T) {
			fx := chartFixture(t, true)
			fx.svc.Config.ChartYahooCloses = tc.yahoo
			seedTwoYears(t, fx, "AAPL", tc.provider)

			// A year before the clock is a Sunday, three months before it a
			// Monday that has a bar: that bar belongs to the range.
			for rng, first := range map[string]string{"1Y": "2025-12-22", "3M": "2026-09-21"} {
				got := priceChart(t, fx, " aapl ", rng)
				if got.Symbol != "AAPL" || got.Range != rng || got.Currency != "EUR" || len(got.Points) == 0 {
					t.Fatalf("%s: %+v", rng, got)
				}
				start, last := got.Points[0], got.Points[len(got.Points)-1]
				if start.Date != first || last.Date != "2026-12-18" {
					t.Errorf("%s: from %s to %s, want %s to 2026-12-18", rng, start.Date, last.Date, first)
				}
				if last.Close != chartClose(rday(2026, 12, 18)) || last.Volume == nil || *last.Volume != 5 {
					t.Errorf("%s: last point %+v", rng, last)
				}
				for i := 1; i < len(got.Points); i++ {
					if got.Points[i-1].Date >= got.Points[i].Date {
						t.Fatalf("%s: dates not ascending at %d", rng, i)
					}
				}
			}
			if n := fx.stub.count(eodPath); n != 0 {
				t.Errorf("FMP called %d times", n)
			}
		})
	}
}

func TestPriceChartStoredPointsHaveNoRange(t *testing.T) {
	fx := chartFixture(t, true)
	seedTwoYears(t, fx, "AAPL", "fmp")
	points := priceChart(t, fx, "AAPL", "1M").Points
	if len(points) < 2 {
		t.Fatalf("points %+v, want the stored month", points)
	}
	for _, p := range points {
		if p.Open != nil || p.High != nil || p.Low != nil {
			t.Fatalf("stored point has a range: %+v", p)
		}
	}
}

func TestPriceChartYoungListing(t *testing.T) {
	fx := chartFixture(t, true)
	bars := seedChart(t, fx, "RKLB", "fmp", rday(2026, 4, 20), rday(2026, 12, 18))
	got := priceChart(t, fx, "RKLB", "5Y")
	if len(got.Points) != len(bars) || got.Points[0].Date != "2026-04-20" || fx.stub.count(eodPath) != 0 {
		t.Fatalf("%d points from %d bars, FMP calls %d", len(got.Points), len(bars), fx.stub.count(eodPath))
	}
}

func TestPriceChartStoredRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		symbol, provider string
		yahoo            bool
		daysLater        int // past the clock's Monday
		spoil            string
		partial          bool // a bar newer than the anchor
		stored           bool // the stored closes are still used
	}{
		"nothing wrong":  {stored: true},
		"seven days old": {daysLater: 4, stored: true},
		"eight days old": {daysLater: 5},
		// The age is the anchor's, whatever was written after it.
		"anchor seven days old, newer bar": {daysLater: 4, partial: true, stored: true},
		"anchor eight days old, newer bar": {daysLater: 5, partial: true},
		"old anchor, a hole, then fresh bars": {spoil: `WITH hole AS (
			DELETE FROM market_price_bars WHERE instrument_key = $1 AND date > '2026-06-01' AND date < '2026-12-01')
			UPDATE market_history_anchors SET anchor_date = '2026-06-01',
			anchor_close = (SELECT close FROM market_price_bars WHERE instrument_key = $1 AND date = '2026-06-01')
			WHERE instrument_key = $1`},
		"no anchor":                              {spoil: `DELETE FROM market_history_anchors WHERE instrument_key = $1`},
		"anchor off":                             {spoil: `UPDATE market_history_anchors SET anchor_close = anchor_close * 1.01 WHERE instrument_key = $1`},
		"blank currency":                         {spoil: `UPDATE market_price_bars SET currency = '' WHERE instrument_key = $1`},
		"yahoo, flag off":                        {provider: ProviderYahoo},
		"one yahoo bar among fmp bars, flag off": {spoil: `UPDATE market_price_bars SET provider = 'yahoo' WHERE instrument_key = $1 AND date = '2026-06-01'`},
		// One source for every range: a bar older than the asked range counts.
		"one yahoo bar before the range, flag off": {spoil: `UPDATE market_price_bars SET provider = 'yahoo' WHERE instrument_key = $1 AND date = '2025-06-02'`},
		"london, fmp bars":                         {symbol: "VOD.L", yahoo: true},
		// 1 June 2026 is a Monday: the next bar kept is 14 or 15 days later.
		"14 days between bars": {
			spoil:  `DELETE FROM market_price_bars WHERE instrument_key = $1 AND date > '2026-06-01' AND date < '2026-06-15'`,
			stored: true,
		},
		"15 days between bars": {spoil: `DELETE FROM market_price_bars WHERE instrument_key = $1 AND date > '2026-06-01' AND date < '2026-06-16'`},
		"a close of zero":      {spoil: `UPDATE market_price_bars SET close = 0 WHERE instrument_key = $1 AND date = '2026-06-01'`},
		"london, yahoo bars":   {symbol: "VOD.L", provider: ProviderYahoo, yahoo: true, stored: true},
		"london, one fmp bar": {
			symbol: "VOD.L", provider: ProviderYahoo, yahoo: true,
			spoil: `UPDATE market_price_bars SET provider = 'fmp' WHERE instrument_key = $1 AND date = '2026-06-01'`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := chartFixture(t, true)
			fx.svc.Config.ChartYahooCloses = tc.yahoo
			if tc.symbol == "" {
				tc.symbol = "AAPL"
			}
			if tc.provider == "" {
				tc.provider = "fmp"
			}
			seedTwoYears(t, fx, tc.symbol, tc.provider)
			if tc.spoil != "" {
				execSQL(t, fx, tc.spoil, tc.symbol)
			}
			if tc.partial {
				addPartialBar(t, fx, tc.symbol)
			}
			now := fx.svc.Now().AddDate(0, 0, tc.daysLater)
			fx.svc.Now = func() time.Time { return now }

			got := priceChart(t, fx, tc.symbol, "1Y")
			calls, fromFMP := fx.stub.count(eodPath), len(got.Points) == 1 && got.Points[0].Close == fmpClose
			if tc.stored && (calls != 0 || fromFMP || len(got.Points) == 0) {
				t.Errorf("want stored closes: %d FMP calls, %d points", calls, len(got.Points))
			}
			if !tc.stored && (calls != 1 || !fromFMP) {
				t.Errorf("want FMP: %d FMP calls, %d points", calls, len(got.Points))
			}
		})
	}
}

func TestPriceChartEndsOnTheAnchorDay(t *testing.T) {
	fx := chartFixture(t, true)
	seedTwoYears(t, fx, "AAPL", "fmp")
	addPartialBar(t, fx, "AAPL")
	points := priceChart(t, fx, "AAPL", "1M").Points
	last := points[len(points)-1]
	if last.Date != "2026-12-18" || last.Close != chartClose(rday(2026, 12, 18)) || fx.stub.count(eodPath) != 0 {
		t.Fatalf("last point %+v, FMP calls %d", last, fx.stub.count(eodPath))
	}
}

// Deployments with the switch on and off can share one cache.
func TestPriceChartCacheFollowsTheYahooSwitch(t *testing.T) {
	fx := chartFixture(t, true)
	seedTwoYears(t, fx, "AAPL", ProviderYahoo)
	fx.svc.Config.ChartYahooCloses = true
	if got := priceChart(t, fx, "AAPL", "1Y"); len(got.Points) < 2 {
		t.Fatalf("switch on: %+v", got)
	}
	fx.svc.Config.ChartYahooCloses = false
	if got := priceChart(t, fx, "AAPL", "1Y"); len(got.Points) != 1 || got.Points[0].Close != fmpClose {
		t.Fatalf("switch off served %d points of Yahoo's", len(got.Points))
	}

	// What FMP does not cover with the switch off, the stored closes may with it on.
	seedTwoYears(t, fx, "VWCE.DE", ProviderYahoo)
	fx.stub.on(eodPath, 402, "premium")
	if _, err := fx.svc.PriceChart(context.Background(), "VWCE.DE", "1Y"); Status(err) != 402 {
		t.Fatalf("switch off: %v", err)
	}
	fx.svc.Config.ChartYahooCloses = true
	if got := priceChart(t, fx, "VWCE.DE", "1Y"); len(got.Points) < 2 {
		t.Fatalf("switch on: %+v", got)
	}
}

func TestPriceChartLogsWhyStoredClosesAreRefused(t *testing.T) {
	fx := chartFixture(t, true)
	var logs bytes.Buffer
	fx.svc.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	seedTwoYears(t, fx, "AAPL", ProviderYahoo)
	priceChart(t, fx, "AAPL", "1Y")
	for _, want := range []string{"level=INFO", "symbol=AAPL", `reason="a source that is switched off"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no %s in %q", want, logs.String())
		}
	}
}

func TestPriceChartDividendIsNotTakenOut(t *testing.T) {
	fx := chartFixture(t, true)
	seedReturnHistory(t, fx, "KO", weekdayBars(rday(2026, 12, 1), rday(2026, 12, 18),
		func(time.Time) float64 { return 100 }))
	// The dividend went ex on the 10th: the days before it are adjusted down.
	execSQL(t, fx, `UPDATE market_price_bars SET provider = 'fmp',
		adjusted_close = CASE WHEN date < '2026-12-10' THEN 98 ELSE close END WHERE instrument_key = 'KO'`)

	first := priceChart(t, fx, "KO", "1M").Points[0]
	if first.Date != "2026-12-01" || first.Close != 100 {
		t.Fatalf("point %+v, want the close of 100", first)
	}
}

func TestPriceChartCached(t *testing.T) {
	fx := chartFixture(t, true)
	first := priceChart(t, fx, "AAPL", "1M")
	second := priceChart(t, fx, "AAPL", "1M")
	if fx.stub.count(eodPath) != 1 || len(second.Points) != len(first.Points) {
		t.Errorf("FMP daily: %d calls, %+v then %+v", fx.stub.count(eodPath), first, second)
	}
	if !fx.cache.Has("market:price-chart:AAPL:1M") {
		t.Error("daily range not cached")
	}

	// Stored closes are cached too.
	seedTwoYears(t, fx, "MSFT", "fmp")
	first = priceChart(t, fx, "MSFT", "1Y")
	execSQL(t, fx, `DELETE FROM market_price_bars WHERE instrument_key = 'MSFT'`)
	second = priceChart(t, fx, "MSFT", "1Y")
	if fx.stub.count(eodPath) != 1 || len(second.Points) != len(first.Points) {
		t.Errorf("stored: %d calls, %d then %d points", fx.stub.count(eodPath), len(first.Points), len(second.Points))
	}

	// Intraday ranges are not.
	const intraday = "/stable/historical-chart/5min"
	fx.stub.on(intraday, 200, []map[string]any{{"date": "2026-12-21 10:00:00", "close": 1}})
	priceChart(t, fx, "AAPL", "1D")
	priceChart(t, fx, "AAPL", "1D")
	if n := fx.stub.count(intraday); n != 2 {
		t.Errorf("1D: %d calls, want 2", n)
	}
}

func TestPriceChartNotCoveredIsRemembered(t *testing.T) {
	fx := chartFixture(t, true)
	recorder := &ttlCache{Cache: fx.cache}
	fx.svc.Cache = recorder
	fx.svc.Config.TechnicalsTTL = 1234
	fx.stub.on(eodPath, 402, "premium")
	ctx := context.Background()

	_, first := fx.svc.PriceChart(ctx, "VWCE.DE", "5Y")
	_, second := fx.svc.PriceChart(ctx, "VWCE.DE", "5Y")
	if Status(first) != 402 || Status(second) != 402 || first.Error() != second.Error() {
		t.Fatalf("want the same 402 twice: %v / %v", first, second)
	}
	if n := fx.stub.count(eodPath); n != 1 {
		t.Errorf("FMP called %d times, want 1", n)
	}
	if !slices.Equal(recorder.ttl, []int{1234}) {
		t.Errorf("remembered for %v seconds, want the TTL", recorder.ttl)
	}

	fx.cache.RemoveAll() // the TTL has passed
	if _, err := fx.svc.PriceChart(ctx, "VWCE.DE", "5Y"); Status(err) != 402 || fx.stub.count(eodPath) != 2 {
		t.Errorf("after the TTL: %v, %d calls", err, fx.stub.count(eodPath))
	}
}

// The upstream stub cannot produce a 402 without a reason, so the entry is
// written as the cache would hold it.
func TestPriceChartNotCoveredWithoutReason(t *testing.T) {
	fx := chartFixture(t, true)
	ctx := context.Background()
	fx.cache.Set(ctx, "market:price-chart:AAPL:1Y", map[string]any{"notCovered": true}, 60)
	if _, err := fx.svc.PriceChart(ctx, "AAPL", "1Y"); Status(err) != 402 || fx.stub.count(eodPath) != 0 {
		t.Fatalf("want the remembered 402: %v, %d calls", err, fx.stub.count(eodPath))
	}
}

func TestPriceChartErrorNotCached(t *testing.T) {
	fx := chartFixture(t, true)
	fx.stub.on(eodPath, 500, "down")
	if _, err := fx.svc.PriceChart(context.Background(), "AAPL", "1Y"); err == nil {
		t.Fatal("want the upstream error")
	}
	fx.stub.on(eodPath, 200, []map[string]any{{"symbol": "AAPL", "date": "2026-12-18", "price": fmpClose}})
	if got := priceChart(t, fx, "AAPL", "1Y"); len(got.Points) != 1 {
		t.Fatalf("points %+v", got.Points)
	}
}

func TestPriceChartWithoutFMPKey(t *testing.T) {
	fx := chartFixture(t, false)
	if _, err := fx.svc.PriceChart(context.Background(), "AAPL", "1Y"); Status(err) != 503 {
		t.Fatalf("no bars, no key: %v", err)
	}
	seedTwoYears(t, fx, "AAPL", "fmp")
	if got := priceChart(t, fx, "AAPL", "1Y"); len(got.Points) == 0 {
		t.Fatal("stored closes not served without an FMP key")
	}
}

func TestChartYahooClosesFlag(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "0": false, "nonsense": false, "1": true, "true": true} {
		if got := (Settings{ChartYahooCloses: raw}).CacheConfig().ChartYahooCloses; got != want {
			t.Errorf("MARKET_CHART_YAHOO_CLOSES=%q: %v, want %v", raw, got, want)
		}
	}
}
