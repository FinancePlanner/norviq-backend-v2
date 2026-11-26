package planning_test

import (
	"context"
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
