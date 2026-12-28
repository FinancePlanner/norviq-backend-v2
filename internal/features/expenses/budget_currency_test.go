package expenses

import (
	"net/http"
	"testing"
)

// snapshotCurrencies is the currency of each budget month the user has.
func (e *env) snapshotCurrencies(token string) map[string]string {
	e.t.Helper()
	var snaps []BudgetSnapshotResponse
	e.do(http.MethodGet, "/v1/budget/snapshots", token, nil, http.StatusOK).JSON(e.t, &snaps)
	out := map[string]string{}
	for k := range snaps {
		out[snaps[k].MonthStart] = snaps[k].CurrencyCode
	}
	return out
}

func withCurrency(body map[string]any, code string) map[string]any {
	body["currencyCode"] = code
	return body
}

// The clients create a month without naming a currency: it keeps the one the
// user already budgets in.
func TestNewMonthKeepsTheBudgetCurrency(t *testing.T) {
	e := newEnv(t)
	token, _ := e.user()
	e.createSnapshot(token, withCurrency(snapshot("2025-01-01", 3000, nil), "USD"))
	e.createSnapshot(token, withCurrency(snapshot("2025-02-01", 3000, nil), "EUR"))

	if got := e.createSnapshot(token, snapshot("2025-03-01", 3000, nil)).CurrencyCode; got != "EUR" {
		t.Errorf("month without a currency: %s, want EUR", got)
	}
	if got := e.createSnapshot(token, withCurrency(snapshot("2025-04-01", 3000, nil), "gbp")).CurrencyCode; got != "GBP" {
		t.Errorf("month with a currency: %s, want GBP", got)
	}
}

func TestFirstBudgetWithoutCurrencyIsUSD(t *testing.T) {
	e := newEnv(t)
	other, _ := e.user()
	e.createSnapshot(other, withCurrency(snapshot("2025-02-01", 3000, nil), "EUR"))

	token, _ := e.user()
	if got := e.createSnapshot(token, snapshot("2025-03-01", 3000, nil)).CurrencyCode; got != "USD" {
		t.Errorf("first budget: %s, want USD", got)
	}
}

// Saving a month again without a currency must not change the one it has.
func TestResavedMonthKeepsItsOwnCurrency(t *testing.T) {
	e := newEnv(t)
	token, _ := e.user()
	e.createSnapshot(token, withCurrency(snapshot("2025-01-01", 3000, nil), "USD"))
	e.createSnapshot(token, withCurrency(snapshot("2025-02-01", 3000, nil), "EUR"))

	if got := e.createSnapshot(token, snapshot("2025-01-01", 3500, nil)).CurrencyCode; got != "USD" {
		t.Errorf("resaved month: %s, want USD", got)
	}
}

// Spending in a month without a budget creates one from the latest budget.
func TestExpenseInNewMonthKeepsTheBudgetCurrency(t *testing.T) {
	e := newEnv(t)
	token, _ := e.user()
	e.createSnapshot(token, withCurrency(snapshot("2025-02-01", 3000, nil), "EUR"))
	e.createExpense(token, map[string]any{
		"title": "Groceries", "amount": 12.3, "pillar": "fundamentals", "occurredOn": "2025-03-10",
	})
	e.importCSV(token, "dry_run=false", "title,amount,pillar,occurred_on\nCoffee,4.50,fundamentals,2025-04-05")

	got := e.snapshotCurrencies(token)
	for _, month := range []string{"2025-03-01", "2025-04-01"} {
		if got[month] != "EUR" {
			t.Errorf("%s: %q, want EUR (%v)", month, got[month], got)
		}
	}
}
