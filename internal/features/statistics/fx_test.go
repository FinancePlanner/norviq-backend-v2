package statistics_test

import (
	"context"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/store/portfoliodb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// fxQuotes are the live quotes the cross-portfolio run reads (the cached
// quotes are what the legacy overview reads).
type fxQuotes map[string]marketdata.QuoteResponse

func (m fxQuotes) QuoteBatch(_ context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	out := marketdata.QuoteBatchResponse{Quotes: []marketdata.QuoteResponse{}}
	for _, sym := range symbols {
		if q, ok := m[strings.ToUpper(sym)]; ok {
			out.Quotes = append(out.Quotes, q)
		}
	}
	return out, nil
}

func live(symbol, currency string, price, change float64) marketdata.QuoteResponse {
	pct := change / (price - change) * 100
	return marketdata.QuoteResponse{Symbol: symbol, Currency: currency, CurrentPrice: price, Change: &change, PercentChange: &pct}
}

type fxEnv struct {
	*env
	quotes fxQuotes
}

// newFxEnv is newEnv (billing bypassed, clock at fixedNow) with live quotes
// AAPL 100 USD (+2) and NOVO 700 DKK (+14) for the cross-portfolio run.
func newFxEnv(t *testing.T) *fxEnv {
	t.Helper()
	quotes := fxQuotes{"AAPL": live("AAPL", "USD", 100, 2), "NOVO": live("NOVO", "DKK", 700, 14)}
	app := testutil.NewApp(t, []server.Feature{statistics.Feature{
		Entitlements: func(d *server.Deps) *entitlements.Service {
			return entitlements.New(d.DB, entitlements.Config{BypassBilling: true})
		},
		Now:    func() time.Time { return fixedNow },
		Quotes: func(*server.Deps) (portfolio.QuoteSource, error) { return quotes, nil },
	}})
	user := app.CreateUser("stats-fx-" + uuid.NewString()[:8] + "@example.com")
	return &fxEnv{env: &env{app: app, user: user, tok: app.Token(user)}, quotes: quotes}
}

// fxSeed is the portfolio brief's two-list user, around fixedNow: list A
// (the default) holds AAPL 10 × 90 USD, list B holds NOVO 2 × 650 DKK. Cached
// quotes AAPL 100 USD and NOVO 700 DKK, with the day before's closes 98 and
// 686 (a day change of +2 USD and +14 DKK a share). The display currency is
// EUR, with ECB rates EUR→USD 1.25 and EUR→DKK 7.0 stored for the day.
func (e *env) fxSeed(t *testing.T) (listA uuid.UUID) {
	t.Helper()
	listA, listB := uuid.New(), uuid.New()
	e.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $3, 'A', true, now()), ($2, $3, 'B', false, now())`, listA, listB, e.user)
	e.exec(t, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, e.user)
	e.stock(t, listA, "AAPL", 10, 90)
	e.stock(t, listB, "NOVO", 2, 650)
	e.cachedQuote(t, "AAPL", "USD", 100)
	e.cachedQuote(t, "NOVO", "DKK", 700)
	e.bar(t, "AAPL", "2026-03-15", 98)
	e.bar(t, "NOVO", "2026-03-15", 686)
	e.fxRate(t, "USD", "1.25")
	e.fxRate(t, "DKK", "7.0")
	return listA
}

func (e *env) stock(t *testing.T, list uuid.UUID, symbol string, shares, price float64) {
	t.Helper()
	e.exec(t, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		VALUES ($1, $2, $3, $4, $5, '2025-01-01', now(), $6)`, uuid.New(), e.user, symbol, shares, price, list)
}

func (e *env) cachedQuote(t *testing.T, symbol, currency string, price float64) {
	t.Helper()
	e.exec(t, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'p', $2, $3, $4, '2026-03-16T10:00:00Z', now())`,
		uuid.New(), symbol, currency, price)
}

func (e *env) bar(t *testing.T, symbol, date string, close float64) {
	t.Helper()
	e.exec(t, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at) VALUES ($1, $2, $3, $4, $4, $4, $4, now())`,
		uuid.New(), symbol, date, close)
}

func (e *env) fxRate(t *testing.T, quote, rate string) {
	t.Helper()
	e.exec(t, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', $1, $2::numeric)`, quote, rate)
}

func (e *fxEnv) repo() *statistics.Repository {
	return statistics.NewRepository(e.app.Deps.DB, statistics.CrossWith(e.app.Deps, e.quotes)).WithClock(func() time.Time { return fixedNow })
}

func dashboardOptions() statistics.QueryOptions {
	return statistics.QueryOptions{Period: statistics.PeriodOneMonth, Top: 5, BenchmarkSymbol: "SPY"}
}

func (e *fxEnv) overview(t *testing.T) statistics.ViewModel {
	t.Helper()
	m, err := e.repo().Overview(t.Context(), e.user, dashboardOptions())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func summaryOf(m statistics.ViewModel, symbol string) statistics.StockStatisticsSummaryDTO {
	for _, s := range m.ImportedStocks.StockSummaries {
		if s.Symbol == symbol {
			return s
		}
	}
	return statistics.StockStatisticsSummaryDTO{Symbol: "?"}
}

func sectorSum(m statistics.ViewModel) float64 {
	sum := 0.0
	for _, s := range m.ImportedStocks.SectorAllocations {
		sum += s.Value
	}
	return math.Round(sum*100) / 100
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Characterisation: the overview with the flag off, as the code before
// display currency returns it: native amounts summed across currencies, and
// the daily change from the cached quote against the day before's close.
func TestOverviewFlagOffLiteral(t *testing.T) {
	e := newFxEnv(t)
	e.fxSeed(t)
	m := e.overview(t)
	is := m.ImportedStocks
	if is.TotalPositions != 2 || is.TotalMarketValue != 2400 || is.TotalCostBasis != 2200 || is.TotalUnrealizedPnl != 200 {
		t.Fatalf("totals %+v", is)
	}
	if len(is.StockSummaries) != 2 || is.StockSummaries[0].Symbol != "NOVO" || is.StockSummaries[1].Symbol != "AAPL" {
		t.Fatalf("summaries %+v", is.StockSummaries)
	}
	n, a := summaryOf(m, "NOVO"), summaryOf(m, "AAPL")
	if n.MarketValue != 1400 || n.UnrealizedPnl != 100 || n.WeightPercent != 58.33 || n.DailyChangePercent == nil || *n.DailyChangePercent != 2.04 {
		t.Fatalf("novo %+v", n)
	}
	if a.MarketValue != 1000 || a.UnrealizedPnl != 100 || a.WeightPercent != 41.67 || a.DailyChangePercent == nil || *a.DailyChangePercent != 2.04 {
		t.Fatalf("aapl %+v", a)
	}
	if len(is.SectorAllocations) != 1 || is.SectorAllocations[0].Value != 2400 {
		t.Fatalf("sectors %+v", is.SectorAllocations)
	}
	if len(is.CalendarPerformance) != 1 || is.CalendarPerformance[0].Pnl != 0 {
		t.Fatalf("calendar %+v", is.CalendarPerformance)
	}

	var gains statistics.SectorGainsResponse
	e.get(t, "/v1/statistics/stocks/sector-gains", &gains)
	if gains.BaseCurrency != "USD" || gains.TotalMarketValue != 2400 || gains.TotalCostBasis != 2200 || gains.TotalUnrealizedPnl != 200 {
		t.Fatalf("gains %+v", gains)
	}

	// No money provenance while the flag is off, and no absolute day change.
	if m.Currency != nil || m.Fx != nil || m.FxMissing != nil || m.DisplayCurrencySource != nil || m.Unpriced != nil {
		t.Fatalf("provenance %v %v %v %v %v", m.Currency, m.Fx, m.FxMissing, m.DisplayCurrencySource, m.Unpriced)
	}
	if n.DailyChange != nil || a.DailyChange != nil {
		t.Fatalf("day change %v %v", n.DailyChange, a.DailyChange)
	}
	// ...and none on the wire: the JSON keys are as before.
	for _, path := range []string{"/v1/statistics/overview", "/v1/statistics/stocks/sector-gains"} {
		assertNoLabels(t, e.get(t, path, nil).Body)
	}
}

// assertNoLabels fails when a statistics body carries any of the keys FX
// valuation adds.
func assertNoLabels(t *testing.T, body []byte) {
	t.Helper()
	for _, key := range []string{`"currency"`, `"fxMissing"`, `"unpriced"`, `"dailyChange"`} {
		if strings.Contains(string(body), key) {
			t.Fatalf("flag-off body carries %s: %s", key, body)
		}
	}
}

// With the flag on every amount is the cross-portfolio run's, in EUR: AAPL
// 1000 USD is 800 EUR, NOVO 1400 DKK is 200 EUR, and each day change is the
// native change at the holding's rate (20 USD → 16 EUR, 28 DKK → 4 EUR).
func TestOverviewFlagOnConvertsTotals(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	e.fxSeed(t)
	m := e.overview(t)
	is := m.ImportedStocks
	if m.Currency == nil || *m.Currency != "EUR" || m.DisplayCurrencySource == nil || *m.DisplayCurrencySource != "user" {
		t.Fatalf("currency %v source %v", m.Currency, m.DisplayCurrencySource)
	}
	if m.Fx == nil || !m.Fx.Converted || len(m.FxMissing) != 0 || m.Unpriced == nil || len(m.Unpriced) != 0 {
		t.Fatalf("fx %+v missing %v unpriced %v", m.Fx, m.FxMissing, m.Unpriced)
	}
	if is.TotalPositions != 2 || is.TotalMarketValue != 1000 || is.TotalCostBasis != 905.71 || is.TotalUnrealizedPnl != 94.29 {
		t.Fatalf("totals %+v", is)
	}
	a, n := summaryOf(m, "AAPL"), summaryOf(m, "NOVO")
	if a.MarketValue != 800 || a.UnrealizedPnl != 80 || a.WeightPercent != 80 || a.DailyChange == nil || !near(*a.DailyChange, 16) {
		t.Fatalf("aapl %+v", a)
	}
	if n.MarketValue != 200 || n.UnrealizedPnl != 14.29 || n.WeightPercent != 20 || n.DailyChange == nil || !near(*n.DailyChange, 4) {
		t.Fatalf("novo %+v", n)
	}
	// Percentages keep their meaning.
	if a.DailyChangePercent == nil || *a.DailyChangePercent != 2.04 || n.DailyChangePercent == nil || *n.DailyChangePercent != 2.04 {
		t.Fatalf("percents %v %v", a.DailyChangePercent, n.DailyChangePercent)
	}
	if sectorSum(m) != 1000 {
		t.Fatalf("sectors %+v", is.SectorAllocations)
	}
	if len(is.StockAllocations) != 2 || is.StockAllocations[0].Symbol != "AAPL" || is.StockAllocations[0].Value != 800 {
		t.Fatalf("allocations %+v", is.StockAllocations)
	}

	// The HTTP overview and sector gains read the same run.
	var out statistics.StatisticsDTO
	e.get(t, "/v1/statistics/overview", &out)
	if out.ImportedStocks.TotalMarketValue != 1000 || out.Currency == nil || *out.Currency != "EUR" || out.FxMissing != nil || out.Unpriced != nil {
		t.Fatalf("http overview %v %v %v %+v", out.Currency, out.FxMissing, out.Unpriced, out.ImportedStocks)
	}
	var gains statistics.SectorGainsResponse
	e.get(t, "/v1/statistics/stocks/sector-gains", &gains)
	if gains.BaseCurrency != "EUR" || gains.TotalMarketValue != 1000 || gains.TotalCostBasis != 905.71 || gains.TotalUnrealizedPnl != 94.29 ||
		len(gains.Sectors) != 1 || gains.Sectors[0].MarketValue != 1000 || gains.Currency == nil || *gains.Currency != "EUR" {
		t.Fatalf("gains %+v", gains)
	}
	// A trimmed endpoint carries the labels too.
	var alloc statistics.StatisticsDTO
	e.get(t, "/v1/statistics/stocks/allocation", &alloc)
	if alloc.Currency == nil || *alloc.Currency != "EUR" {
		t.Fatalf("allocation currency %v", alloc.Currency)
	}
}

// With the flag on only the actual, unarchived portfolios count: a holding in
// a what-if list is left out. With it off every stock row of the user counts.
func TestOverviewFlagOnActualSetOnly(t *testing.T) {
	e := newFxEnv(t)
	e.fxSeed(t)
	whatIf := uuid.New()
	e.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, 'Ideas', 'whatif', now())`, whatIf, e.user)
	e.stock(t, whatIf, "MSFT", 1, 50)
	e.cachedQuote(t, "MSFT", "USD", 60)
	e.quotes["MSFT"] = live("MSFT", "USD", 60, 1)

	off := e.overview(t)
	if off.ImportedStocks.TotalPositions != 3 || off.ImportedStocks.TotalMarketValue != 2460 || summaryOf(off, "MSFT").MarketValue != 60 {
		t.Fatalf("flag off %+v", off.ImportedStocks)
	}

	t.Setenv("FX_VALUATION_ENABLED", "true")
	on := e.overview(t)
	if on.ImportedStocks.TotalPositions != 2 || on.ImportedStocks.TotalMarketValue != 1000 || summaryOf(on, "MSFT").Symbol != "?" {
		t.Fatalf("flag on %+v", on.ImportedStocks)
	}
}

// A holding with no rate into the display currency is left out of every
// amount, never counted at its native value; its currency is listed.
func TestOverviewFlagOnMissingRateLeftOut(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	listA := e.fxSeed(t)
	e.stock(t, listA, "VOLV", 10, 100)
	e.quotes["VOLV"] = live("VOLV", "SEK", 110, 1)

	m := e.overview(t)
	is := m.ImportedStocks
	if !slices.Equal(m.FxMissing, []string{"SEK"}) || m.Fx == nil || !m.Fx.Converted {
		t.Fatalf("fx %+v missing %v", m.Fx, m.FxMissing)
	}
	if is.TotalPositions != 2 || is.TotalMarketValue != 1000 || is.TotalCostBasis != 905.71 || summaryOf(m, "VOLV").Symbol != "?" || sectorSum(m) != 1000 {
		t.Fatalf("overview %+v", is)
	}
	for _, a := range is.StockAllocations {
		if a.Symbol == "VOLV" {
			t.Fatalf("allocation %+v", is.StockAllocations)
		}
	}
	var gains statistics.SectorGainsResponse
	e.get(t, "/v1/statistics/stocks/sector-gains", &gains)
	if gains.TotalMarketValue != 1000 || !slices.Equal(gains.FxMissing, []string{"SEK"}) {
		t.Fatalf("gains %+v", gains)
	}
	var out statistics.StatisticsDTO
	e.get(t, "/v1/statistics/overview", &out)
	if !slices.Equal(out.FxMissing, []string{"SEK"}) || out.Currency == nil || *out.Currency != "EUR" {
		t.Fatalf("http overview %v %v", out.Currency, out.FxMissing)
	}
}

// A holding the run leaves out unpriced (no live quote, no stored close) is
// absent from the overview and named in Unpriced; it is still held, so it is
// no looklist idea.
func TestOverviewFlagOnUnpriced(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	listA := e.fxSeed(t)
	e.stock(t, listA, "IBM", 1, 100)
	e.exec(t, `INSERT INTO targets (id, user_id, symbol, scenario, target_price, created_at) VALUES ($1, $2, 'IBM', 'bull', 200, now())`, uuid.New(), e.user)

	m := e.overview(t)
	if !slices.Equal(m.Unpriced, []string{"IBM"}) || summaryOf(m, "IBM").Symbol != "?" || m.ImportedStocks.TotalMarketValue != 1000 {
		t.Fatalf("unpriced %v %+v", m.Unpriced, m.ImportedStocks)
	}
	if m.Looklist.TotalIdeas != 0 {
		t.Fatalf("looklist %+v", m.Looklist)
	}
	var out statistics.StatisticsDTO
	e.get(t, "/v1/statistics/overview", &out)
	var gains statistics.SectorGainsResponse
	e.get(t, "/v1/statistics/stocks/sector-gains", &gains)
	if !slices.Equal(out.Unpriced, []string{"IBM"}) || !slices.Equal(gains.Unpriced, []string{"IBM"}) {
		t.Fatalf("http unpriced %v %v", out.Unpriced, gains.Unpriced)
	}
}

// The calendar's daily P&L converts each holding's closes at its rate.
func TestOverviewFlagOnCalendarConverted(t *testing.T) {
	e := newFxEnv(t)
	e.fxSeed(t)
	e.bar(t, "AAPL", "2026-03-14", 96)
	e.bar(t, "NOVO", "2026-03-14", 672)

	off := e.overview(t).ImportedStocks.CalendarPerformance
	if len(off) != 2 || off[1].Pnl != 48 {
		t.Fatalf("flag off %+v", off)
	}
	t.Setenv("FX_VALUATION_ENABLED", "true")
	on := e.overview(t).ImportedStocks.CalendarPerformance
	// AAPL 10 × 2 USD → 16 EUR, NOVO 2 × 14 DKK → 4 EUR.
	if len(on) != 2 || on[1].Pnl != 20 {
		t.Fatalf("flag on %+v", on)
	}
}

// A pence-quoted holding's closes are in pence: the calendar takes them in
// pounds before converting. VOD 10 × 250 GBp is 25 GBP, 31.25 EUR at
// EUR→GBP 0.8, and its 10 GBp rise is 1 GBP, 1.25 EUR (not 125).
func TestOverviewFlagOnCalendarMinorUnits(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	listA := e.fxSeed(t)
	e.fxRate(t, "GBP", "0.8")
	e.bar(t, "AAPL", "2026-03-14", 96)
	e.bar(t, "NOVO", "2026-03-14", 672)
	e.stock(t, listA, "VOD", 10, 2)
	e.cachedQuote(t, "VOD", "GBp", 250)
	e.bar(t, "VOD", "2026-03-14", 240)
	e.bar(t, "VOD", "2026-03-15", 250)
	e.quotes["VOD"] = live("VOD", "GBp", 250, 10)

	m := e.overview(t)
	if v := summaryOf(m, "VOD"); v.MarketValue != 31.25 {
		t.Fatalf("vod %+v", v)
	}
	// AAPL 16 + NOVO 4 + VOD 1.25.
	cal := m.ImportedStocks.CalendarPerformance
	if len(cal) != 2 || cal[1].Pnl != 21.25 {
		t.Fatalf("calendar %+v", cal)
	}
}

// A holding with no cached quote has no record of the currency its stored
// closes are quoted in, so it is left out of the calendar rather than taken
// in its own currency. SAP (EUR, 1 share, closes 90 then 100) would add 10.
func TestOverviewFlagOnCalendarNeedsCachedQuote(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	listA := e.fxSeed(t)
	e.bar(t, "AAPL", "2026-03-14", 96)
	e.bar(t, "NOVO", "2026-03-14", 672)
	e.stock(t, listA, "SAP", 1, 80)
	e.bar(t, "SAP", "2026-03-14", 90)
	e.bar(t, "SAP", "2026-03-15", 100)
	e.quotes["SAP"] = live("SAP", "EUR", 100, 0)

	m := e.overview(t)
	if v := summaryOf(m, "SAP"); v.MarketValue != 100 {
		t.Fatalf("sap %+v", v)
	}
	if cal := m.ImportedStocks.CalendarPerformance; len(cal) != 2 || cal[1].Pnl != 20 {
		t.Fatalf("calendar %+v", cal)
	}
}

// countingCross counts the cross-portfolio runs.
type countingCross struct {
	statistics.CrossValuer
	mu sync.Mutex
	n  int
}

func (c *countingCross) ValueAcross(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string, rates fx.Rates, asOf time.Time) (portfolio.CrossValuation, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.CrossValuer.ValueAcross(ctx, db, userID, acceptLanguage, rates, asOf)
}

func (c *countingCross) runs() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.n
	c.n = 0
	return n
}

// One run per overview and per sector-gains call while the flag is on; none
// while it is off.
func TestOverviewOneRunPerCall(t *testing.T) {
	e := newFxEnv(t)
	e.fxSeed(t)
	cross := &countingCross{CrossValuer: statistics.CrossWith(e.app.Deps, e.quotes)}
	repo := statistics.NewRepository(e.app.Deps.DB, cross).WithClock(func() time.Time { return fixedNow })
	ctx := t.Context()
	calls := map[string]func() error{
		"overview":   func() error { _, err := repo.Overview(ctx, e.user, dashboardOptions()); return err },
		"allocation": func() error { _, err := repo.StockAllocation(ctx, e.user, dashboardOptions()); return err },
		"gains":      func() error { _, err := repo.SectorGains(ctx, e.user, dashboardOptions()); return err },
	}
	for name, call := range calls {
		if err := call(); err != nil {
			t.Fatal(err)
		}
		if n := cross.runs(); n != 0 {
			t.Fatalf("flag off %s: %d runs", name, n)
		}
	}
	t.Setenv("FX_VALUATION_ENABLED", "true")
	for name, call := range calls {
		if err := call(); err != nil {
			t.Fatal(err)
		}
		if n := cross.runs(); n != 1 {
			t.Fatalf("flag on %s: %d runs", name, n)
		}
	}
}

// With the flag on and no cross-portfolio valuation wired, the overview fails
// rather than summing native amounts.
func TestOverviewFlagOnNeedsCross(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	e.fxSeed(t)
	repo := statistics.NewRepository(e.app.Deps.DB, nil)
	if _, err := repo.Overview(t.Context(), e.user, dashboardOptions()); err == nil {
		t.Fatal("no error")
	}
	if _, err := repo.SectorGains(t.Context(), e.user, dashboardOptions()); err == nil {
		t.Fatal("no error")
	}
}
