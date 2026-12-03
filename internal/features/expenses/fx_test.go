package expenses

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// fxQuotes are the live quotes the cross-portfolio run reads.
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

type overviewBody struct {
	PortfolioStatistics statistics.ImportedStocksStatisticsDTO `json:"portfolioStatistics"`
	Currency            *string                                `json:"currency"`
	FxMissing           []string                               `json:"fxMissing"`
	Unpriced            []string                               `json:"unpriced"`
}

// With the flag on the reports overview's portfolio statistics are the
// statistics overview's, from the cross-portfolio run in the display
// currency, labeled with its currency, fxMissing and unpriced. The
// no-positions fallback that prices every stock row natively never runs: a
// user whose stocks the run cannot value (a what-if list, a currency with no
// rate, no price) gets the run's converted figure, not native sums. With the
// flag off the labels are absent.
func TestReportsOverviewFallbackConverts(t *testing.T) {
	now := time.Date(2026, 3, 16, 15, 30, 0, 0, time.UTC)
	quotes := fxQuotes{
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
		"NOVO": {Symbol: "NOVO", Currency: "DKK", CurrentPrice: 700},
		"MSFT": {Symbol: "MSFT", Currency: "USD", CurrentPrice: 60},
	}
	app := testutil.NewApp(t, []server.Feature{Feature{
		Entitlements: &entitlements.Config{BypassBilling: true},
		Overview: func(d *server.Deps) OverviewSource {
			return StatisticsOverview{Now: func() time.Time { return now }, Cross: statistics.CrossWith(d, quotes)}
		},
	}})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := app.Deps.DB.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	stock := func(user, list uuid.UUID, symbol string, shares, price float64) {
		t.Helper()
		exec(`INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
			VALUES ($1, $2, $3, $4, $5, '2025-01-01', now(), $6)`, uuid.New(), user, symbol, shares, price, list)
	}
	for quote, rate := range map[string]string{"USD": "1.25", "DKK": "7.0"} {
		exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', $1, $2::numeric)`, quote, rate)
	}
	overviewBodyOf := func(user uuid.UUID) (overviewBody, []byte) {
		t.Helper()
		r := app.Do(http.MethodGet, "/v1/reports/overview", app.Token(user), nil)
		if r.Status != http.StatusOK {
			t.Fatalf("status %d: %s", r.Status, r.Body)
		}
		var body overviewBody
		r.JSON(t, &body)
		return body, r.Body
	}
	overview := func(user uuid.UUID) statistics.ImportedStocksStatisticsDTO {
		t.Helper()
		body, _ := overviewBodyOf(user)
		return body.PortfolioStatistics
	}
	statisticsTotal := func(user uuid.UUID) float64 {
		t.Helper()
		stats, err := statistics.NewRepository(app.Deps.DB, statistics.CrossWith(app.Deps, quotes)).WithClock(func() time.Time { return now }).
			Overview(t.Context(), user, statistics.DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		return stats.ImportedStocks.TotalMarketValue
	}

	user := app.CreateUser("reports-fx@example.com")
	listA, listB := uuid.New(), uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $3, 'A', true, now()), ($2, $3, 'B', false, now())`, listA, listB, user)
	exec(`UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	stock(user, listA, "AAPL", 10, 90)
	stock(user, listB, "NOVO", 2, 650)

	// Flag off: native sums, no labels.
	t.Setenv("FX_VALUATION_ENABLED", "false")
	if body, raw := overviewBodyOf(user); body.PortfolioStatistics.TotalMarketValue != 2200 ||
		strings.Contains(string(raw), `"currency"`) || strings.Contains(string(raw), `"fxMissing"`) || strings.Contains(string(raw), `"unpriced"`) {
		t.Fatalf("flag off %s", raw)
	}

	t.Setenv("FX_VALUATION_ENABLED", "true")
	body, raw := overviewBodyOf(user)
	if got, want := body.PortfolioStatistics, statisticsTotal(user); got.TotalMarketValue != 1000 || got.TotalMarketValue != want || got.TotalPositions != 2 {
		t.Fatalf("reports %+v, statistics %v", got, want)
	}
	if body.Currency == nil || *body.Currency != "EUR" || strings.Contains(string(raw), `"fxMissing"`) || strings.Contains(string(raw), `"unpriced"`) {
		t.Fatalf("labels %s", raw)
	}

	ideas := app.CreateUser("reports-fx-whatif@example.com")
	whatIf := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, 'Ideas', 'whatif', now())`, whatIf, ideas)
	stock(ideas, whatIf, "MSFT", 1, 50)
	if got := overview(ideas); got.TotalMarketValue != 0 || got.TotalPositions != 0 || len(got.StockSummaries) != 0 {
		t.Fatalf("what-if only %+v", got)
	}

	// Stocks the run cannot value: a CHF listing with no CHF rate and a
	// symbol with no price at all. Natively the fallback would have priced
	// both; converted they are left out and listed.
	unvalued := app.CreateUser("reports-fx-unvalued@example.com")
	main := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $2, 'Main', true, now())`, main, unvalued)
	exec(`UPDATE users SET display_currency = 'EUR' WHERE id = $1`, unvalued)
	quotes["NESN"] = marketdata.QuoteResponse{Symbol: "NESN", Currency: "CHF", CurrentPrice: 90}
	stock(unvalued, main, "NESN", 4, 80)
	stock(unvalued, main, "ZZZZ", 3, 10)
	body, raw = overviewBodyOf(unvalued)
	if got, want := body.PortfolioStatistics.TotalMarketValue, statisticsTotal(unvalued); got != 0 || got != want ||
		body.Currency == nil || *body.Currency != "EUR" || strings.Join(body.FxMissing, ",") != "CHF" || strings.Join(body.Unpriced, ",") != "ZZZZ" {
		t.Fatalf("unvalued %s (statistics %v)", raw, want)
	}
}
