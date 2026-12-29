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

// receiptExpense is a scanned expense: its receipt names a currency, unless
// currency is empty.
func receiptExpense(title string, amount float64, occurredOn, currency string) map[string]any {
	meta := map[string]any{"source": "qr", "taxIdentifier": "500000001", "total": amount}
	if currency != "" {
		meta["currency"] = currency
	}
	body := expense(title, amount, "fundamentals", occurredOn)
	body["receiptMetadata"] = meta
	return body
}

// An expense's amount is in the currency of its month's budget. A receipt
// scanned before the user has any budget creates that budget, which must then
// be in the receipt's currency: 12 euros are not 12 dollars.
func TestFirstBudgetTakesTheReceiptCurrency(t *testing.T) {
	with := func(body map[string]any, extra map[string]any) map[string]any {
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"receipt in EUR", receiptExpense("Lunch", 12, "2025-03-10", "EUR"), "EUR"},
		{"lower case", receiptExpense("Lunch", 12, "2025-03-10", "eur"), "EUR"},
		{"surrounding space", receiptExpense("Lunch", 12, "2025-03-10", " eur\n"), "EUR"},
		{"no currency on the receipt", receiptExpense("Lunch", 12, "2025-03-10", ""), "USD"},
		{"a symbol", receiptExpense("Lunch", 12, "2025-03-10", "€"), "USD"},
		{"too long", receiptExpense("Lunch", 12, "2025-03-10", "EURO"), "USD"},
		{"blank", receiptExpense("Lunch", 12, "2025-03-10", "   "), "USD"},
		{"no receipt", expense("Lunch", 12, "fundamentals", "2025-03-10"), "USD"},
		// The amount of these was converted, so it is not in the receipt's currency.
		{"foreign amount", with(receiptExpense("Lunch", 13.2, "2025-03-10", "EUR"),
			map[string]any{"foreignAmount": 12, "foreignCurrency": "EUR", "exchangeRate": 1.1}), "USD"},
		{"foreign amount only", with(receiptExpense("Lunch", 13.2, "2025-03-10", "EUR"),
			map[string]any{"foreignAmount": 12, "exchangeRate": 1.1}), "USD"},
		{"foreign currency only", with(receiptExpense("Lunch", 13.2, "2025-03-10", "EUR"),
			map[string]any{"foreignCurrency": "EUR"}), "USD"},
		{"exchange rate only", with(receiptExpense("Lunch", 13.2, "2025-03-10", "EUR"),
			map[string]any{"exchangeRate": 1.1}), "USD"},
	}
	e := newEnv(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token, _ := e.user()
			e.createExpense(token, tc.body)
			if got := e.snapshotCurrencies(token); got["2025-03-01"] != tc.want {
				t.Errorf("budgets %v, want 2025-03-01 in %s", got, tc.want)
			}
		})
	}
}

// Only the first budget takes a receipt's currency: a user who has one, in
// any month, keeps budgeting in it.
func TestReceiptDoesNotChangeTheBudgetCurrency(t *testing.T) {
	for _, tc := range []struct{ name, month, budget, receipt string }{
		{"USD budget, EUR receipt", "2025-01-01", "USD", "EUR"},
		{"EUR budget, USD receipt", "2025-01-01", "EUR", "USD"},
		{"budget in a later month", "2025-06-01", "USD", "EUR"},
		{"budget in the receipt's month", "2025-03-01", "USD", "EUR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			token, _ := e.user()
			e.createSnapshot(token, withCurrency(snapshot(tc.month, 3000, nil), tc.budget))
			e.createExpense(token, receiptExpense("Lunch", 12, "2025-03-10", tc.receipt))
			got := e.snapshotCurrencies(token)
			if got["2025-03-01"] != tc.budget || got[tc.month] != tc.budget {
				t.Errorf("budgets %v, want all in %s", got, tc.budget)
			}
		})
	}
}

// The second scan finds the budget the first one made and keeps its currency.
func TestSecondReceiptKeepsTheFirstBudgetCurrency(t *testing.T) {
	e := newEnv(t)
	token, _ := e.user()
	e.createExpense(token, receiptExpense("Lunch", 12, "2025-03-10", "EUR"))
	e.createExpense(token, receiptExpense("Coffee", 4, "2025-04-10", "USD"))
	got := e.snapshotCurrencies(token)
	if got["2025-03-01"] != "EUR" || got["2025-04-01"] != "EUR" {
		t.Errorf("budgets %v, want both in EUR", got)
	}
}

// A CSV row has no receipt, so a first budget made by a CSV import is in USD.
func TestFirstBudgetFromCSVIsUSD(t *testing.T) {
	e := newEnv(t)
	token, _ := e.user()
	e.importCSV(token, "dry_run=false", "title,amount,pillar,occurred_on\nCoffee,4.50,fundamentals,2025-04-05")
	if got := e.snapshotCurrencies(token); got["2025-04-01"] != "USD" {
		t.Errorf("budgets %v, want 2025-04-01 in USD", got)
	}
}
