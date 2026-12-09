package brokers

import (
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The IBKR ledger is keyed by currency, plus BASE: the account total in its
// base currency. Every currency is stored; BASE only when the ledger reports
// nothing else, so it is never counted on top of the rows it sums.
func TestGatewayStoresEveryLedgerCurrencyButBase(t *testing.T) {
	h := newHarness(t, nil)
	userID, _ := h.user(t)
	symbol := strings.ToUpper("LDC" + uuid.NewString()[:4])
	h.instrument(t, symbol)
	h.connection(t, userID)
	h.gateway.positions = []stubPosition{{ticker: symbol, quantity: 1, avgCost: 10}}

	stored := func() map[string]float64 {
		t.Helper()
		rows, err := h.app.Deps.DB.Query(bg, `SELECT cb.currency, cb.balance FROM cash_balances cb
			JOIN accounts a ON a.id = cb.account_id WHERE a.user_id = $1`, userID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]float64{}
		for rows.Next() {
			var c string
			var b float64
			if err := rows.Scan(&c, &b); err != nil {
				t.Fatal(err)
			}
			out[c] += b
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	h.gateway.ledger = `{"BASE":{"cashbalance":175},"USD":{"cashbalance":100},"SEK":{"cashbalance":800}}`
	h.sync(t, userID)
	if got, want := stored(), map[string]float64{"USD": 100, "SEK": 800}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BASE beside currencies: stored %v, want %v", got, want)
	}

	h.gateway.ledger = `{"BASE":{"cashbalance":300}}`
	h.sync(t, userID)
	if got, want := stored(), map[string]float64{"BASE": 300}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lone BASE: stored %v, want %v", got, want)
	}
}
