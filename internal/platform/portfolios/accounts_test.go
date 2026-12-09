package portfolios_test

import (
	"context"
	"maps"
	"strings"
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

	// A legacy portfolio-less account adopted into a non-USD portfolio gets
	// migration 00013's relabel: its USD cash merges into or becomes the base
	// currency, and so does its label. A preview of it shows the same.
	other := createUser(t, app, "manual-legacy@example.com")
	legacy := uuid.New()
	exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at) VALUES ($1, $2, $3, 'manual', 'USD', now())`,
		legacy, other, "manual-"+other.String())
	for _, c := range []struct {
		currency string
		balance  float64
		asOf     string
	}{{"USD", 100, "2026-01-05"}, {"EUR", 40, "2026-01-05"}, {"USD", 30, "2026-01-04"}} {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, $5, now())`,
			uuid.New(), legacy, c.currency, c.balance, c.asOf)
	}
	eur2 := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'Euro', 'EUR', now())`, eur2, other)
	peeked, err := portfolios.PeekManualAccount(ctx, db, other, eur2)
	if err != nil || peeked == nil || peeked.ID != legacy || peeked.BaseCurrency != "EUR" {
		t.Fatalf("peek of the legacy account: %+v %v, want its id and EUR", peeked, err)
	}
	if n := count(t, app, `SELECT count(*) FROM cash_balances WHERE account_id = $1 AND currency = 'USD'`, legacy); n != 2 {
		t.Fatalf("peek wrote: %d USD rows left, want 2", n)
	}
	adopted, err := portfolios.FindOrCreateManualAccount(ctx, db, other, eur2)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.ID != legacy || adopted.BaseCurrency != "EUR" {
		t.Fatalf("legacy adopted as %+v, want its own id and EUR", adopted)
	}
	if got := cashRows(t, app, legacy); got != "EUR 30 2026-01-04; EUR 140 2026-01-05" {
		t.Fatalf("adopted account's cash = %s", got)
	}

	// Adopted into a USD portfolio, nothing changes.
	third := createUser(t, app, "manual-legacy-usd@example.com")
	legacyUSD := uuid.New()
	exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at) VALUES ($1, $2, $3, 'manual', 'USD', now())`,
		legacyUSD, third, "manual-"+third.String())
	exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', 60, '2026-01-05', now())`, uuid.New(), legacyUSD)
	usd := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'Dollar', 'USD', now())`, usd, third)
	if a, err := portfolios.FindOrCreateManualAccount(ctx, db, third, usd); err != nil || a.ID != legacyUSD || a.BaseCurrency != "USD" {
		t.Fatalf("USD adoption: %+v %v", a, err)
	}
	if got := cashRows(t, app, legacyUSD); got != "USD 60 2026-01-05" {
		t.Fatalf("USD-adopted account's cash = %s", got)
	}

	// A base that is not a three-letter code falls back to USD.
	odd := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, 'Odd', 'EURO', now())`, odd, user)
	if c, err := portfolios.ManualAccountCurrency(ctx, db, odd); err != nil || c != "USD" {
		t.Fatalf("non-code base: %q %v, want USD", c, err)
	}
	if c, err := portfolios.ManualAccountCurrency(ctx, db, eur); err != nil || c != "EUR" {
		t.Fatalf("EUR base: %q %v, want EUR", c, err)
	}
}

func count(t *testing.T, app *testutil.App, q string, args ...any) int {
	t.Helper()
	var n int
	if err := app.Deps.DB.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// cashRows is the account's cash rows as "CUR balance as_of", by as_of.
func cashRows(t *testing.T, app *testutil.App, account uuid.UUID) string {
	t.Helper()
	rows, err := app.Deps.DB.Query(context.Background(),
		`SELECT currency || ' ' || balance::text || ' ' || to_char(as_of, 'YYYY-MM-DD') FROM cash_balances WHERE account_id = $1 ORDER BY as_of, currency`, account)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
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

// CashByCurrency reads the rows TotalCashBalance sums, split by currency: the
// latest row per account and currency, each floored at zero, an account's
// BASE row dropped beside its other currencies, plus the portfolio's manual
// cash positions, keyed by the trimmed, uppercased code. A lone BASE row is
// keyed by its account's base currency. Its values always sum to the total.
func TestCashByCurrencyMatchesTotal(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := createUser(t, app, "cash-by-currency@example.com")
	list := func(name string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO portfolio_lists (id, user_id, name, created_at) VALUES ($1, $2, $3, now())`, id, user, name)
		return id
	}
	account := func(broker, base string, portfolio uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, portfolio_id, created_at) VALUES ($1, $2, $3, $4, $5, $6, now())`,
			id, user, broker+"-"+id.String(), broker, base, portfolio)
		return id
	}
	cash := func(acct uuid.UUID, currency string, balance float64, back int) {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, current_date - $5::int, now())`,
			uuid.New(), acct, currency, balance, back)
	}
	position := func(portfolio uuid.UUID, currency string, balance float64) {
		exec(`INSERT INTO portfolio_cash_positions (id, portfolio_id, label, currency, balance, as_of) VALUES ($1, $2, 'x', $3, $4, now())`,
			uuid.New(), portfolio, currency, balance)
	}

	mixed := list("Mixed")
	broker := account("ibkr", "USD", mixed)
	cash(broker, "USD", 100, 1) // older: the latest row wins
	cash(broker, "USD", 300, 0)
	cash(broker, "BASE", 330, 0) // beside per-currency rows: skipped
	cash(broker, "EUR", -40, 0)  // overdrawn: floored at zero
	manual := account("manual", "EUR", mixed)
	cash(manual, "EUR", 50, 0)
	cash(manual, "USD", 20, 0)
	position(mixed, " gbp", 25)
	position(mixed, "GBP", -10) // floored at zero

	lone := list("Lone")
	cash(account("ibkr", "CHF", lone), "BASE", 300, 0)

	empty := list("Empty")

	for name, tc := range map[string]struct {
		portfolio uuid.UUID
		want      map[string]float64
	}{
		"mixed": {mixed, map[string]float64{"USD": 320, "EUR": 50, "GBP": 25}},
		"lone":  {lone, map[string]float64{"CHF": 300}},
		"empty": {empty, map[string]float64{}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := portfolios.CashByCurrency(ctx, db, user, tc.portfolio)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("CashByCurrency = %v, want %v", got, tc.want)
			}
			total, err := portfolios.TotalCashBalance(ctx, db, user, &tc.portfolio)
			if err != nil {
				t.Fatal(err)
			}
			sum := 0.0
			for _, v := range got {
				sum += v
			}
			if sum != total {
				t.Fatalf("sum %v, TotalCashBalance %v", sum, total)
			}
		})
	}
}

// A minor-unit code is normalised before it is keyed: pence and cents scale
// to pounds and rand, instead of being read as pounds or as an unknown code.
func TestCashByCurrencyScalesMinorUnits(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := createUser(t, app, "cash-minor-units@example.com")
	list := uuid.New()
	exec(`INSERT INTO portfolio_lists (id, user_id, name, created_at) VALUES ($1, $2, 'Minor', now())`, list, user)
	for _, c := range []struct {
		currency string
		balance  float64
	}{{"GBP", 3}, {"GBp", 250}, {" ZAc", 1000}} {
		acct := uuid.New()
		exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, portfolio_id, created_at) VALUES ($1, $2, $3, 'manual', 'GBP', $4, now())`,
			acct, user, "minor-"+acct.String(), list)
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, current_date, now())`,
			uuid.New(), acct, c.currency, c.balance)
	}
	got, err := portfolios.CashByCurrency(ctx, db, user, list)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]float64{"GBP": 5.5, "ZAR": 10}; !maps.Equal(got, want) {
		t.Fatalf("CashByCurrency = %v, want %v", got, want)
	}
}
