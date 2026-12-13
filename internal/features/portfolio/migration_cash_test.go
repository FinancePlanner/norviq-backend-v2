package portfolio_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// manualCashUpSQL is every statement of the migration's Up section, in file
// order, read from the migration itself so the test runs what production runs.
func manualCashUpSQL(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("../../../db/migrations/00013_manual_cash_in_portfolio_base.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, ok := strings.Cut(string(b), "-- +goose Down")
	if !ok {
		t.Fatal("no Down section in 00013_manual_cash_in_portfolio_base.sql")
	}
	var out []string
	for _, block := range strings.Split(up, "-- +goose StatementBegin")[1:] {
		stmt, _, ok := strings.Cut(block, "-- +goose StatementEnd")
		if !ok {
			t.Fatal("unterminated statement block")
		}
		out = append(out, strings.TrimSpace(stmt))
	}
	if len(out) == 0 {
		t.Fatal("no statement blocks in the Up section")
	}
	return out
}

func TestMigrationRelabelsManualCash(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	db := app.Deps.DB
	uid := app.CreateUser("manual-cash-migration@example.com")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	list := func(base string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1, $2, $3, $4, now())`, id, uid, "m-"+id.String()[:6], base)
		return id
	}
	account := func(broker string, portfolio uuid.UUID) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, portfolio_id, created_at) VALUES ($1, $2, $3, $4, 'USD', $5, now())`,
			id, uid, broker+"-"+id.String(), broker, portfolio)
		return id
	}
	cash := func(acct uuid.UUID, currency string, balance float64, asOf string) {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, $5, now())`,
			uuid.New(), acct, currency, balance, asOf)
	}
	type row struct {
		Currency string
		Balance  float64
		AsOf     string
	}
	rows := func(acct uuid.UUID) []row {
		t.Helper()
		rs, err := db.Query(ctx, `SELECT currency, balance, to_char(as_of, 'YYYY-MM-DD') FROM cash_balances WHERE account_id = $1 ORDER BY as_of, currency`, acct)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.Currency, &r.Balance, &r.AsOf); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	base := func(acct uuid.UUID) string {
		t.Helper()
		var b string
		if err := db.QueryRow(ctx, `SELECT base_currency FROM accounts WHERE id = $1`, acct).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	eur := list("EUR")
	manual := account("manual", eur)
	cash(manual, "USD", 100, "2026-01-05")
	cash(manual, "EUR", 40, "2026-01-05")
	cash(manual, "USD", 30, "2026-01-04")
	broker := account("ibkr", eur)
	cash(broker, "USD", 10, "2026-01-05")
	usd := list("USD")
	usdManual := account("manual", usd)
	cash(usdManual, "USD", 60, "2026-01-05")

	for _, stmt := range manualCashUpSQL(t) {
		exec(stmt)
	}

	if got, want := rows(manual), []row{{"EUR", 30, "2026-01-04"}, {"EUR", 140, "2026-01-05"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("manual account on a EUR portfolio: %+v, want %+v", got, want)
	}
	if b := base(manual); b != "EUR" {
		t.Fatalf("manual account base = %q, want EUR", b)
	}
	if got, want := rows(broker), []row{{"USD", 10, "2026-01-05"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("broker account: %+v, want %+v untouched", got, want)
	}
	if b := base(broker); b != "USD" {
		t.Fatalf("broker account base = %q, want USD untouched", b)
	}
	if got, want := rows(usdManual), []row{{"USD", 60, "2026-01-05"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("manual account on a USD portfolio: %+v, want %+v untouched", got, want)
	}
	if b := base(usdManual); b != "USD" {
		t.Fatalf("USD portfolio's manual account base = %q, want USD", b)
	}
}
