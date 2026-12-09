package portfolios_test

import (
	"context"
	"testing"

	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// A new manual account takes its portfolio's base currency; one that already
// exists keeps whatever label it has.
func TestManualAccountTakesPortfolioBase(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	user := createUser(t, app, "manual-base@example.com")
	eur := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'Euro', 'EUR', now())`, eur, user)
	created, err := portfolios.FindOrCreateManualAccount(ctx, db, user, eur)
	if err != nil {
		t.Fatal(err)
	}
	if created.BaseCurrency != "EUR" {
		t.Fatalf("new account base = %q, want EUR", created.BaseCurrency)
	}
	again, err := portfolios.FindOrCreateManualAccount(ctx, db, user, eur)
	if err != nil || again.ID != created.ID || again.BaseCurrency != "EUR" {
		t.Fatalf("second call: %+v %v", again, err)
	}

	// A legacy portfolio-less account is adopted with its label unchanged.
	other := createUser(t, app, "manual-legacy@example.com")
	legacy := uuid.New()
	exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at) VALUES ($1, $2, $3, 'manual', 'USD', now())`,
		legacy, other, "manual-"+other.String())
	eur2 := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'Euro', 'EUR', now())`, eur2, other)
	adopted, err := portfolios.FindOrCreateManualAccount(ctx, db, other, eur2)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.ID != legacy || adopted.BaseCurrency != "USD" {
		t.Fatalf("legacy adopted as %+v, want its own id and USD", adopted)
	}
}

// An IBKR ledger's BASE row is the account total in its base currency, so it
// is not added on top of the per-currency rows it already contains. A lone
// BASE row still counts.
func TestTotalCashBalanceSkipsBaseBesidePerCurrency(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := createUser(t, app, "base-skip@example.com")
	list := func(name string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO portfolio_lists (id, user_id, name, created_at) VALUES ($1, $2, $3, now())`, id, user, name)
		return id
	}
	account := func(external string, portfolio uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, portfolio_id, created_at) VALUES ($1, $2, $3, 'ibkr', 'USD', $4, now())`,
			id, user, external+"-"+id.String()[:8], portfolio)
		return id
	}
	cash := func(acct uuid.UUID, currency string, balance float64) {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, current_date, now())`,
			uuid.New(), acct, currency, balance)
	}

	both := list("Both")
	a := account("both", both)
	cash(a, "BASE", 300)
	cash(a, "USD", 300)
	exec(`INSERT INTO portfolio_cash_positions (id, portfolio_id, label, currency, balance, as_of) VALUES ($1, $2, 'x', 'USD', 25, now())`, uuid.New(), both)

	lone := list("Lone")
	b := account("lone", lone)
	cash(b, "BASE", 300)

	got := func(p *uuid.UUID) float64 {
		t.Helper()
		v, err := portfolios.TotalCashBalance(ctx, db, user, p)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := got(&both); v != 325 {
		t.Fatalf("BASE beside USD, plus a manual position: %v, want 325", v)
	}
	if v := got(&lone); v != 300 {
		t.Fatalf("lone BASE: %v, want 300", v)
	}
	if v := got(nil); v != 600 {
		t.Fatalf("all accounts: %v, want 600", v)
	}
}
