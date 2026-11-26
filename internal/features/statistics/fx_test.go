package statistics_test

import (
	"testing"
	"time"

	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// newFxEnv is newEnv (billing bypassed, clock at fixedNow).
func newFxEnv(t *testing.T) *env {
	t.Helper()
	app := testutil.NewApp(t, []server.Feature{statistics.Feature{
		Entitlements: func(d *server.Deps) *entitlements.Service {
			return entitlements.New(d.DB, entitlements.Config{BypassBilling: true})
		},
		Now: func() time.Time { return fixedNow },
	}})
	user := app.CreateUser("stats-fx-" + uuid.NewString()[:8] + "@example.com")
	return &env{app: app, user: user, tok: app.Token(user)}
}

// fxSeed is the portfolio brief's two-list user, around fixedNow: list A
// (the default) holds AAPL 10 × 90 USD, list B holds NOVO 2 × 650 DKK. Cached
// quotes AAPL 100 USD and NOVO 700 DKK, with the day before's closes 98 and
// 686 (a day change of +2 USD and +14 DKK a share). The display currency is
// EUR, with ECB rates EUR→USD 1.25 and EUR→DKK 7.0 stored for the day.
func (e *env) fxSeed(t *testing.T) (listA, listB uuid.UUID) {
	t.Helper()
	listA, listB = uuid.New(), uuid.New()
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
	return listA, listB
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

func (e *env) overview(t *testing.T) statistics.ViewModel {
	t.Helper()
	m, err := statistics.NewRepository(e.app.Deps.DB).WithClock(func() time.Time { return fixedNow }).
		Overview(t.Context(), e.user, statistics.QueryOptions{Period: statistics.PeriodOneMonth, Top: 5, BenchmarkSymbol: "SPY"})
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
}
