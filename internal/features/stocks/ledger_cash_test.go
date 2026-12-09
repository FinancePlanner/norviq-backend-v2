package stocks_test

import (
	"context"
	"testing"

	"norviq-api/internal/features/stocks"
	"norviq-api/internal/platform/portfolios"

	"github.com/google/uuid"
)

func TestCashLegMinorUnits(t *testing.T) {
	for _, c := range []struct {
		in     string
		amount float64
		code   string
		want   float64
	}{
		{"GBX", 25000, "GBP", 250},
		{"GBp", 25000, "GBP", 250},
		{"ZAc", 1000, "ZAR", 10},
		{"ILA", 500, "ILS", 5},
		{"USD", 20, "USD", 20},
		{"EUR", 20, "EUR", 20},
	} {
		code, amount := stocks.CashLeg(c.in, c.amount)
		if code != c.code || amount != c.want {
			t.Errorf("cashLeg(%q, %v) = %q, %v; want %q, %v", c.in, c.amount, code, amount, c.code, c.want)
		}
	}
}

// Sale proceeds land in a cash row in the sale's own currency: the holding's
// stored currency (minor units scaled to the major one), else the portfolio
// base. The account's old USD row is left alone.
func TestSellProceedsLandInSaleCurrency(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	db := e.app.Deps.DB
	userID, token := e.user(uniqueEmail("sell-currency"))
	eurStock := e.createStock(t, token, stockBody("EURX", 5, 8, "2024-05-06"))
	gbxStock := e.createStock(t, token, stockBody("GBXX", 200, 200, "2024-05-06"))
	nullStock := e.createStock(t, token, stockBody("NULX", 3, 5, "2024-05-06"))
	listID := uuid.MustParse(*eurStock.PortfolioListID)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, listID)
	exec(`UPDATE stocks SET currency = 'EUR' WHERE id = $1`, eurStock.ID)
	exec(`UPDATE stocks SET currency = 'GBX' WHERE id = $1`, gbxStock.ID)
	account, err := portfolios.FindOrCreateManualAccount(ctx, db, userID, listID)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', 50, current_date, now())`,
		uuid.New(), account.ID)

	sell := func(id string, shares, price float64) {
		t.Helper()
		if r := e.app.Do("POST", "/v1/stocks/id/"+id+"/sell", token, sellBody(shares, price, "2026-04-10")); r.Status != 200 {
			t.Fatalf("sell %s: %d %s", id, r.Status, r.Body)
		}
	}
	row := func(currency string) float64 {
		t.Helper()
		return e.float(t, `SELECT balance FROM cash_balances WHERE account_id = $1 AND currency = $2`, account.ID, currency)
	}

	sell(eurStock.ID, 2, 10)
	if c := row("EUR"); c != 20 {
		t.Fatalf("EUR row after the EUR sale = %v, want 20", c)
	}
	sell(gbxStock.ID, 100, 250)
	if c := row("GBP"); c != 250 {
		t.Fatalf("GBP row after the GBX sale = %v, want 250", c)
	}
	if n := e.count(t, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency = 'GBX'`, account.ID); n != 0 {
		t.Fatalf("a GBX cash row was written")
	}
	sell(nullStock.ID, 1, 7)
	if c := row("EUR"); c != 27 {
		t.Fatalf("EUR row after the NULL-currency sale = %v, want 27", c)
	}
	if c := row("USD"); c != 50 {
		t.Fatalf("USD row = %v, want 50 untouched", c)
	}
}

// Before the first save, the preview warns against the currency that save
// opens the manual account in: the portfolio's base. After the save, the
// account's currency gives the same warnings.
func TestPreviewWithoutAccountUsesPortfolioBase(t *testing.T) {
	e := newTradesEnv(t)
	ctx := context.Background()
	seedInstruments(t, e, "AAA")
	if _, err := e.app.Deps.DB.Exec(ctx, `UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, e.listID); err != nil {
		t.Fatal(err)
	}
	eur, usd := "EUR", "USD"
	row := func(c *string) stocks.TradeInput {
		r := buy("AAA", 1, 100, "2024-03-10")
		r.Currency = c
		return r
	}
	check := func(label string, p stocks.TradesPreview) {
		t.Helper()
		if len(issueCodes(p.Issues, 0)) != 0 || !hasIssue(p.Issues, 1, stocks.TradeIssueCurrencyMismatch) || len(issueCodes(p.Issues, 2)) != 0 {
			t.Fatalf("%s: %+v", label, p)
		}
	}

	p := e.preview(t, row(&eur), row(&usd), row(nil))
	check("no account", p)
	if c, err := portfolios.ManualAccountCurrency(ctx, e.app.Deps.DB, e.listID); err != nil || c != "EUR" {
		t.Fatalf("currency the save will open the account in: %q %v", c, err)
	}

	opening := buy("AAA", 2, 90, "2024-03-01")
	opening.Currency = &eur
	e.record(t, opening)
	if c := e.float(t, `SELECT count(*) FROM accounts WHERE user_id = $1 AND broker = 'manual' AND base_currency = 'EUR'`, e.userID); c != 1 {
		t.Fatalf("the save opened %v EUR manual accounts, want 1", c)
	}
	p = e.preview(t, row(&eur), row(&usd), row(nil))
	if p.BaseCurrency != "EUR" {
		t.Fatalf("after the save: base %q, want EUR", p.BaseCurrency)
	}
	check("after the save", p)
}
