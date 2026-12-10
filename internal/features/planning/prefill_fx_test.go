package planning_test

import (
	"context"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/planning"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// mapQuotes prices each symbol from its own entry, in its own currency.
type mapQuotes map[string]marketdata.QuoteResponse

func (m mapQuotes) QuoteBatch(_ context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	out := marketdata.QuoteBatchResponse{Quotes: []marketdata.QuoteResponse{}}
	for _, sym := range symbols {
		if q, ok := m[strings.ToUpper(sym)]; ok {
			out.Quotes = append(out.Quotes, q)
		}
	}
	return out, nil
}

// prefillFixture is the portfolio brief's two-list user: list A (base USD)
// holds AAPL 10 × 100 USD with 200 USD cash and an overdrawn account; list B
// (base USD) holds NOVO 2 × 700 DKK. ECB rates EUR→USD 1.25, EUR→DKK 7.0 and
// EUR→CHF 0.95 are stored for today.
func prefillFixture(t *testing.T, email string) (*testutil.App, uuid.UUID) {
	t.Helper()
	a := testutil.NewApp(t, []server.Feature{planning.Feature{
		Quotes: func(*server.Deps) (portfolio.QuoteSource, error) {
			return mapQuotes{
				"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
				"NOVO": {Symbol: "NOVO", Currency: "DKK", CurrentPrice: 700},
				"NESN": {Symbol: "NESN", Currency: "CHF", CurrentPrice: 90},
			}, nil
		},
	}})
	user := a.CreateUser(email)
	listA, listB := uuid.New(), uuid.New()
	exec(t, a, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1,$3,'A',true,now()), ($2,$3,'B',false,now())`, listA, listB, user)
	exec(t, a, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		VALUES ($1,$3,'AAPL',10,90,'2024-01-01',now(),$4), ($2,$3,'NOVO',2,650,'2024-01-01',now(),$5)`, uuid.New(), uuid.New(), user, listA, listB)
	for _, balance := range []float64{200, -50} {
		acct := uuid.New()
		exec(t, a, `INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id)
			VALUES ($1,$2,$3,'manual','USD',now(),$4)`, acct, user, "ext-"+acct.String(), listA)
		exec(t, a, `INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1,$2,'USD',$3,now(),now())`, uuid.New(), acct, balance)
	}
	today := time.Now().UTC().Format("2006-01-02")
	for quote, rate := range map[string]string{"USD": "1.25", "DKK": "7.0", "CHF": "0.95"} {
		exec(t, a, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', $2, $3::numeric)`, today, quote, rate)
	}
	return a, user
}

func getPrefill(t *testing.T, a *testutil.App, user uuid.UUID) planning.Prefill {
	t.Helper()
	res := a.Do(http.MethodGet, "/v1/planning/prefill", a.Token(user), nil)
	if res.Status != http.StatusOK {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var body planning.Prefill
	res.JSON(t, &body)
	return body
}

// Characterisation: the prefill with the flag off, as the code before display
// currency returns it.
func TestPrefillFlagOffLiteral(t *testing.T) {
	a, user := prefillFixture(t, "prefill-off@example.com")
	exec(t, a, `UPDATE users SET display_currency = 'CHF' WHERE id = $1`, user)
	got := getPrefill(t, a, user)
	if got.PortfolioValue != 2600 || got.Currency != "EUR" || !got.HasPortfolio {
		t.Fatalf("%+v", got)
	}
}

// With the flag on the prefill reads the cross-portfolio run: the value and
// its label are the display currency's.
func TestPrefillFlagOn(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a, user := prefillFixture(t, "prefill-on@example.com")
	exec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	if got := getPrefill(t, a, user); got.PortfolioValue != 1160 || got.Currency != "EUR" || !got.HasPortfolio {
		t.Fatalf("EUR %+v", got)
	}
	exec(t, a, `UPDATE users SET display_currency = 'CHF' WHERE id = $1`, user)
	// 1000 EUR of holdings and 160 EUR of cash at 0.95 CHF per EUR.
	if got := getPrefill(t, a, user); got.Currency != "CHF" || got.PortfolioValue != 950+152 {
		t.Fatalf("CHF %+v", got)
	}
}

// budget seeds a budget snapshot in currency with a rent and a groceries line.
func budget(t *testing.T, a *testutil.App, user uuid.UUID, currency string) {
	t.Helper()
	snap := uuid.New()
	exec(t, a, `INSERT INTO budget_snapshots (id, user_id, month_start, net_salary, target_shares, currency_code)
		VALUES ($1,$2,'2026-09-01',3000,'{}',$3)`, snap, user, currency)
	exec(t, a, `INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, user_share_percent, allocation_kind)
		VALUES ($1,$3,$4,'Rent',700,'fixedCosts',100,'expense'), ($2,$3,$4,'Groceries',350,'guiltFree',100,'expense')`,
		uuid.New(), uuid.New(), snap, user)
}

// A budget already in the display currency is used as it is, under the
// display currency.
func TestPrefillFlagOnKeepsDisplayCurrencyWithBudget(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a, user := prefillFixture(t, "prefill-budget@example.com")
	exec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	budget(t, a, user, "EUR")
	got := getPrefill(t, a, user)
	if got.Currency != "EUR" || got.PortfolioValue != 1160 || !got.HasBudget || got.MonthlyCostOfLife == nil || *got.MonthlyCostOfLife != 1050 ||
		got.MonthlyHousing == nil || *got.MonthlyHousing != 700 || got.MonthlyByPillar["fixedCosts"] != 700 || got.MonthlyByPillar["guiltFree"] != 350 {
		t.Fatalf("%+v", got)
	}
}

// Every amount of the prefill shares one currency: a DKK budget converts to
// the EUR display currency at the day's rate (7.0 DKK per EUR).
func TestPrefillFlagOnConvertsBudget(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a, user := prefillFixture(t, "prefill-budget-dkk@example.com")
	exec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	budget(t, a, user, "DKK")
	got := getPrefill(t, a, user)
	if got.Currency != "EUR" || got.PortfolioValue != 1160 || !got.HasBudget || got.MonthlyCostOfLife == nil || !near(*got.MonthlyCostOfLife, 150) ||
		got.MonthlyHousing == nil || !near(*got.MonthlyHousing, 100) || !near(got.MonthlyByPillar["fixedCosts"], 100) ||
		!near(got.MonthlyByPillar["guiltFree"], 50) || len(got.MonthlyByPillar) != 2 {
		t.Fatalf("%+v", got)
	}
}

// A budget currency with no rate is left out, never taken 1:1.
func TestPrefillFlagOnBudgetRateMissing(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a, user := prefillFixture(t, "prefill-budget-gbp@example.com")
	exec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	budget(t, a, user, "GBP")
	got := getPrefill(t, a, user)
	if got.Currency != "EUR" || got.PortfolioValue != 1160 || got.HasBudget || got.MonthlyCostOfLife != nil ||
		got.MonthlyHousing != nil || len(got.MonthlyByPillar) != 0 {
		t.Fatalf("%+v", got)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// leftOutFixture is prefillFixture plus, in list A, GHOST with no quote and no
// recent close and NESN with a CHF quote and no CHF rate.
func leftOutFixture(t *testing.T, email string) (*testutil.App, uuid.UUID) {
	t.Helper()
	a, user := prefillFixture(t, email)
	exec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, user)
	exec(t, a, `DELETE FROM fx_daily_rates WHERE quote = 'CHF'`)
	exec(t, a, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		SELECT gen_random_uuid(), $1, s.symbol, s.shares, s.price, '2024-01-01', now(), l.id
		FROM portfolio_lists l, (VALUES ('GHOST', 5, 40), ('NESN', 4, 80)) AS s(symbol, shares, price)
		WHERE l.user_id = $1 AND l.name = 'A'`, user)
	return a, user
}

// The prefill names what its portfolio value left out, so a plan does not
// start from a partial value presented as the whole.
func TestPrefillFlagOnListsLeftOut(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a, user := leftOutFixture(t, "prefill-left-out@example.com")
	res := a.Do(http.MethodGet, "/v1/planning/prefill", a.Token(user), nil)
	if got := getPrefill(t, a, user); got.PortfolioValue != 1160 || got.Currency != "EUR" ||
		!strings.Contains(string(res.Body), `"fxMissing":["CHF"]`) || !strings.Contains(string(res.Body), `"unpriced":["GHOST"]`) {
		t.Fatalf("%s", res.Body)
	}
	exec(t, a, `DELETE FROM stocks WHERE user_id = $1 AND symbol IN ('GHOST', 'NESN')`, user)
	res = a.Do(http.MethodGet, "/v1/planning/prefill", a.Token(user), nil)
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), "fxMissing") || strings.Contains(string(res.Body), "unpriced") {
		t.Fatalf("nothing left out: %s", res.Body)
	}
}

// Characterisation: the same user with the flag off, byte for byte.
func TestPrefillFlagOffLeftOutLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	a, user := leftOutFixture(t, "prefill-left-out-off@example.com")
	res := a.Do(http.MethodGet, "/v1/planning/prefill", a.Token(user), nil)
	const want = `{"currency":"EUR","portfolioValue":3160,"monthlyByPillar":{},"hasBudget":false,"hasPortfolio":true}`
	if string(res.Body) != want {
		t.Fatalf("body\n got %s\nwant %s", res.Body, want)
	}
}
