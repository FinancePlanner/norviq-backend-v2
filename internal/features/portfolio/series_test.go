package portfolio_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// snapRow stores one portfolio_value_snapshots row for list on day (YYYY-MM-DD).
func (h *harness) snapRow(user, list uuid.UUID, day, currency string, market, cash, cost float64, converted bool) {
	h.T.Helper()
	h.exec(`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis,
		cash_balance, position_count, source, priced_symbols, missing_symbols, created_at, fx_converted)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, 'live', 1, 0, now(), $9)`, uuid.New(), user, list, day, currency, market, cost, cash, converted)
}

// Characterisation: the all-portfolios performance series with the flag off,
// as the code before display currency returns it: rows in different
// currencies summed as they are, labeled USD.
func TestPerformanceAllPortfoliosFlagOffLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newHarness(t)
	user := h.CreateUser("perf-off-literal@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, false)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, false)
	r := h.Do(http.MethodGet, "/v1/portfolio/performance?range=ALL", h.Token(user), nil)
	ok(t, r, 200)
	const want = `{"baseCurrency":"USD","points":[{"date":"2026-07-01","value":2400,"costBasis":2200,"source":"live"}],"range":"ALL","asOf":"2026-07-01"}`
	if string(r.Body) != want {
		t.Fatalf("body %s", r.Body)
	}
}
