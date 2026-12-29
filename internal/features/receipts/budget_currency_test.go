package receipts

import (
	"net/http"
	"testing"

	"norviq-api/internal/features/expenses"
)

// scannedItem is a commit item whose receipt names a currency.
func scannedItem(title string, amount float64, day, currency string) map[string]any {
	item := commitItem(title, amount, day, nil)
	item["expense"].(map[string]any)["receiptMetadata"] = map[string]any{
		"source": "qr", "taxIdentifier": "500000001", "currency": currency, "total": amount,
	}
	return item
}

// convertedItem is a commit item whose amount was converted from the
// receipt's currency.
func convertedItem(title string, amount float64, day, currency string) map[string]any {
	item := scannedItem(title, amount, day, currency)
	exp := item["expense"].(map[string]any)
	exp["foreignAmount"], exp["foreignCurrency"], exp["exchangeRate"] = amount/2, currency, 2
	return item
}

// ratedItem is a commit item that says its amount was converted only by its
// exchange rate.
func ratedItem(title string, amount float64, day, currency string) map[string]any {
	item := scannedItem(title, amount, day, currency)
	item["expense"].(map[string]any)["exchangeRate"] = 2
	return item
}

// Receipts committed before the user has any budget create it in the
// receipts' currency; every month after the first copies it.
func TestReceiptCommitFirstBudgetCurrency(t *testing.T) {
	e := newReceiptEnv(t, nil, nil)
	for _, tc := range []struct {
		name   string
		budget string // currency of an existing 2026-01 budget, if any
		items  []any
		want   map[string]string
	}{
		{
			"one receipt", "",
			[]any{scannedItem("Pão", 12, "2026-09-01", "EUR")},
			map[string]string{"2026-09-01": "EUR"},
		},
		{
			"lower case", "",
			[]any{scannedItem("Pão", 12, "2026-09-01", "eur")},
			map[string]string{"2026-09-01": "EUR"},
		},
		{
			"invalid currency", "",
			[]any{scannedItem("Pão", 12, "2026-09-01", "€")},
			map[string]string{"2026-09-01": "USD"},
		},
		{
			"no receipt metadata", "",
			[]any{commitItem("Pão", 12, "2026-09-01", nil)},
			map[string]string{"2026-09-01": "USD"},
		},
		{
			"converted amount", "",
			[]any{convertedItem("Pão", 12, "2026-09-01", "EUR")},
			map[string]string{"2026-09-01": "USD"},
		},
		{
			"exchange rate only", "",
			[]any{ratedItem("Pão", 12, "2026-09-01", "EUR")},
			map[string]string{"2026-09-01": "USD"},
		},
		{
			"first qualifying receipt of the month", "",
			[]any{
				commitItem("Typed in", 1, "2026-09-01", nil),
				convertedItem("Converted", 2, "2026-09-01", "GBP"),
				scannedItem("Unreadable", 3, "2026-09-02", "€"),
				scannedItem("Pão", 12, "2026-09-03", "EUR"),
				scannedItem("Leite", 4, "2026-09-04", "USD"),
			},
			map[string]string{"2026-09-01": "EUR"},
		},
		{
			"later months copy the first", "",
			[]any{
				scannedItem("Pão", 12, "2026-08-01", "EUR"),
				scannedItem("Leite", 4, "2026-09-01", "EUR"),
				commitItem("Typed in", 1, "2026-10-01", nil),
			},
			map[string]string{"2026-08-01": "EUR", "2026-09-01": "EUR", "2026-10-01": "EUR"},
		},
		{
			// A known limit: one batch in two currencies. The earliest month
			// decides, whatever the order of the items.
			"two currencies, earliest month wins", "",
			[]any{
				scannedItem("Coffee", 4, "2026-09-01", "USD"),
				scannedItem("Pão", 12, "2026-08-01", "EUR"),
			},
			map[string]string{"2026-08-01": "EUR", "2026-09-01": "EUR"},
		},
		{
			// Without this the first month would be made in USD and the
			// receipt's month would copy it, turning 12 euros into 12 dollars.
			"only a later month has a receipt", "",
			[]any{
				commitItem("Typed in", 1, "2026-08-01", nil),
				scannedItem("Pão", 12, "2026-09-01", "EUR"),
			},
			map[string]string{"2026-08-01": "EUR", "2026-09-01": "EUR"},
		},
		{
			"existing USD budget", "USD",
			[]any{scannedItem("Pão", 12, "2026-09-01", "EUR")},
			map[string]string{"2026-01-01": "USD", "2026-09-01": "USD"},
		},
		{
			"existing EUR budget", "EUR",
			[]any{scannedItem("Coffee", 4, "2026-09-01", "USD")},
			map[string]string{"2026-01-01": "EUR", "2026-09-01": "EUR"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := e.user(true)
			if tc.budget != "" {
				r := e.app.Do(http.MethodPost, "/v1/budget/snapshots", token, map[string]any{
					"monthStart": "2026-01-01", "netSalary": 3000, "targetShares": map[string]float64{}, "currencyCode": tc.budget,
				})
				if r.Status != http.StatusCreated {
					t.Fatalf("budget: %d %s", r.Status, r.Body)
				}
			}
			r := e.app.Do(http.MethodPost, "/v1/expenses/import/receipts/commit", token, map[string]any{"items": tc.items})
			var resp CommitResponse
			r.JSON(t, &resp)
			if r.Status != http.StatusOK || resp.Imported != len(tc.items) {
				t.Fatalf("commit: %d %s", r.Status, r.Body)
			}
			var snaps []expenses.BudgetSnapshotResponse
			e.app.Do(http.MethodGet, "/v1/budget/snapshots", token, nil).JSON(t, &snaps)
			got := map[string]string{}
			for k := range snaps {
				got[snaps[k].MonthStart] = snaps[k].CurrencyCode
			}
			// Listing the budgets also rolls them into the current month.
			for month, want := range tc.want {
				if got[month] != want {
					t.Errorf("%s: %q, want %s (%v)", month, got[month], want, got)
				}
			}
		})
	}
}
