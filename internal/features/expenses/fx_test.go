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
}

// With the flag on the reports overview's portfolio statistics are the
// statistics overview's, from the cross-portfolio run in the display
// currency; the no-positions fallback that prices every stock row natively
// never runs, so a user whose only holdings are in a what-if list has none.
func TestReportsOverviewFlagOnUsesStatisticsTotal(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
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
	overview := func(user uuid.UUID) statistics.ImportedStocksStatisticsDTO {
		t.Helper()
		r := app.Do(http.MethodGet, "/v1/reports/overview", app.Token(user), nil)
		if r.Status != http.StatusOK {
			t.Fatalf("status %d: %s", r.Status, r.Body)
		}
		var body overviewBody
		r.JSON(t, &body)
		return body.PortfolioStatistics
	}

	user := app.CreateUser("reports-fx@example.com")
	listA, listB := uuid.New(), uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $3, 'A', true, now()), ($2, $3, 'B', false, now())`, listA, listB, user)
	exec(`UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	stock(user, listA, "AAPL", 10, 90)
	stock(user, listB, "NOVO", 2, 650)
	stats, err := statistics.NewRepository(app.Deps.DB, statistics.CrossWith(app.Deps, quotes)).WithClock(func() time.Time { return now }).
		Overview(t.Context(), user, statistics.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got := overview(user); got.TotalMarketValue != 1000 || got.TotalMarketValue != stats.ImportedStocks.TotalMarketValue || got.TotalPositions != 2 {
		t.Fatalf("reports %+v, statistics %v", got, stats.ImportedStocks.TotalMarketValue)
	}

	ideas := app.CreateUser("reports-fx-whatif@example.com")
	whatIf := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, mode, created_at) VALUES ($1, $2, 'Ideas', 'whatif', now())`, whatIf, ideas)
	stock(ideas, whatIf, "MSFT", 1, 50)
	if got := overview(ideas); got.TotalMarketValue != 0 || got.TotalPositions != 0 || len(got.StockSummaries) != 0 {
		t.Fatalf("what-if only %+v", got)
	}
}
