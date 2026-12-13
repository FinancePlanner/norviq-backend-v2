package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/networth"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// insightsCashSeed gives the user one actual portfolio (EUR base) with an
// account holding USD 250 (200 the day before) and EUR 100, a second account
// in it at USD -40, and an account in no portfolio holding USD 30. The month
// is a salary of 1000 with 700 planned and 600 spent.
func (a *fxDashApp) insightsCashSeed(t *testing.T) (held uuid.UUID) {
	t.Helper()
	list := uuid.New()
	a.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, is_default, base_currency, created_at) VALUES ($1, $2, 'A', true, 'EUR', now())`, list, a.user)
	a.exec(t, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, a.user)
	held = a.account(t, &list)
	a.cashRow(t, held, "USD", 200, "2026-03-15")
	a.cashRow(t, held, "USD", 250, "2026-03-16")
	a.cashRow(t, held, "EUR", 100, "2026-03-16")
	a.cashRow(t, a.account(t, &list), "USD", -40, "2026-03-16")
	a.cashRow(t, a.account(t, nil), "USD", 30, "2026-03-16")
	a.seedMonth(t, 3, 1000, 700, 600)
	return held
}

func (a *fxDashApp) account(t *testing.T, portfolio *uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	a.exec(t, `INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id) VALUES ($1, $2, $3, 'ibkr', 'EUR', now(), $4)`,
		id, a.user, "acct-"+id.String(), portfolio)
	return id
}

func (a *fxDashApp) cashRow(t *testing.T, account uuid.UUID, currency string, balance float64, asOf string) {
	t.Helper()
	a.exec(t, `INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, $5::date, now())`,
		uuid.New(), account, currency, balance, asOf)
}

// Characterisation: the insights body with the flag off, as the code before
// cash conversion returns it. The cash buffer is every cash row of every
// account summed as stored: 200 + 250 + 100 - 40 + 30, whatever the currency,
// the date or the portfolio. Savings (1000 - 600) / 1000 = 40 % → 40, streak
// 1 → 5, coverage 540 / 600 → 27: 72.
func TestInsightsFlagOffBodyLiteral(t *testing.T) {
	a := newRealDashApp(t)
	a.insightsCashSeed(t)
	r := a.Do(http.MethodGet, "/v1/dashboard/insights", a.token, nil)
	if r.Status != http.StatusOK || string(r.Body) != flagOffInsights {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

const flagOffInsights = `{"savingsRate":40,"budgetStreak":1,"watchlistCount":0,"cashBuffer":540,"financialHealth":{"score":72,"maxScore":100,"status":"healthy"}}`

// pinNow makes fxNow "now" for the handlers' rate day.
func pinNow(t *testing.T) {
	t.Helper()
	restore := portfolios.Now
	portfolios.Now = func() time.Time { return fxNow }
	t.Cleanup(func() { portfolios.Now = restore })
}

// While FX valuation is enabled the cash buffer is the actual portfolios'
// latest cash, each row floored at zero, converted into the display currency:
// USD 250 at EUR→USD 1.25 is 200 EUR, plus EUR 100. The earlier row, the
// negative account and the account in no portfolio do not count. Health
// takes the converted amount: coverage 300 / 600 → 15, so 60. A currency
// with no rate is left out and listed. Flag off, the body is
// TestInsightsFlagOffBodyLiteral's, byte for byte.
func TestInsightsCashBufferConverted(t *testing.T) {
	pinNow(t)
	a := newRealDashApp(t)
	held := a.insightsCashSeed(t)
	a.exec(t, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', 'USD', 1.25)`)

	if r := a.Do(http.MethodGet, "/v1/dashboard/insights", a.token, nil); string(r.Body) != flagOffInsights {
		t.Fatalf("flag off %s", r.Body)
	}

	t.Setenv("FX_VALUATION_ENABLED", "true")
	r := a.Do(http.MethodGet, "/v1/dashboard/insights", a.token, nil)
	want := `{"savingsRate":40,"budgetStreak":1,"watchlistCount":0,"cashBuffer":300,"financialHealth":{"score":60,"maxScore":100,"status":"needsAttention"},` +
		`"currency":"EUR","fx":{"source":"ECB","asOf":"2026-03-16","converted":true}}`
	if r.Status != http.StatusOK || string(r.Body) != want {
		t.Fatalf("flag on %d %s", r.Status, r.Body)
	}

	a.cashRow(t, held, "JPY", 1000, "2026-03-16")
	got := a.insights(t)
	if got.CashBuffer != 300 || !slices.Equal(got.FxMissing, []string{"JPY"}) || got.Currency == nil || *got.Currency != "EUR" {
		t.Fatalf("missing rate %+v", got)
	}
}

// The cash buffer is the net-worth cash component, for the same user and
// day, with a second portfolio and a negative balance in the mix.
func TestInsightsCashBufferEqualsNetWorthCash(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	pinNow(t)
	quotes := fxQuotes{}
	app := testutil.NewApp(t, []server.Feature{
		Feature{Stats: &lazyStats{}, Insights: newState(), Market: noMarket{}, AI: &AI{}},
		networth.Feature{Cross: func(d *server.Deps) statistics.CrossValuer { return statistics.CrossWith(d, quotes) }},
	})
	user := app.CreateUser("dash-nw-" + uuid.NewString() + "@example.com")
	a := &fxDashApp{dashApp: &dashApp{App: app, token: app.Token(user), user: user}, quotes: quotes}
	a.insightsCashSeed(t)
	second := uuid.New()
	a.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'B', 'USD', now())`, second, a.user)
	a.cashRow(t, a.account(t, &second), "USD", 75.55, "2026-03-16")
	a.cashRow(t, a.account(t, &second), "DKK", 333.33, "2026-03-16")
	for quote, rate := range map[string]string{"USD": "1.0842", "DKK": "7.4601"} {
		a.exec(t, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', $1, $2::numeric)`, quote, rate)
	}

	r := a.Do(http.MethodGet, "/v1/net-worth", a.token, nil)
	var nw networth.Response
	r.JSON(t, &nw)
	cash := -1.0
	for _, c := range nw.Components {
		if c.Kind == "cash" {
			cash = c.Value
		}
	}
	got := a.insights(t)
	if r.Status != http.StatusOK || cash <= 0 || got.CashBuffer != cash || *got.Currency != nw.Currency {
		t.Fatalf("insights %+v, net worth %d %s", got, r.Status, r.Body)
	}
	insFx, _ := json.Marshal(got.Fx)
	nwFx, _ := json.Marshal(nw.Fx)
	if !bytes.Equal(insFx, nwFx) || !strings.Contains(string(nwFx), `"converted":true`) {
		t.Fatalf("fx %s vs %s", insFx, nwFx)
	}
}
