package portfolio_test

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (h *harness) ccyStock(user, list uuid.UUID, price float64, currency *string) {
	h.T.Helper()
	h.exec(`INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, 'AAA', 10, $3, '2023-11-14', now(), $4, $5)`, uuid.New(), user, price, list, currency)
}

// mainRows is every stock row of the list as symbol:shares@price:currency.
func (h *harness) mainRows(list uuid.UUID) []string {
	h.T.Helper()
	rows, err := h.Deps.DB.Query(context.Background(),
		`SELECT symbol || ':' || shares || '@' || buy_price || ':' || coalesce(currency, 'NULL') FROM stocks WHERE portfolio_list_id = $1`, list)
	if err != nil {
		h.T.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			h.T.Fatal(err)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestDeletePortfolioKeepsDifferentCurrenciesApart(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "") // flag off, whatever the shell exports
	s := func(v string) *string { return &v }
	for _, tc := range []struct {
		name        string
		dest, moved *string
		want        string
	}{
		{"different currencies stay two rows", s("USD"), s("DKK"), "AAA:10@100:USD,AAA:10@200:DKK"},
		{"pence and pounds stay apart", s("GBP"), s("GBp"), "AAA:10@100:GBP,AAA:10@200:GBp"},
		{"equal currencies merge", s("USD"), s("USD"), "AAA:20@150:USD"},
		{"destination NULL takes the moved currency", nil, s("DKK"), "AAA:20@150:DKK"},
		{"moved NULL keeps the destination currency", s("USD"), nil, "AAA:20@150:USD"},
		{"both NULL stay NULL", nil, nil, "AAA:20@150:NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user := h.CreateUser("cm@example.com")
			tok := h.Token(user)
			main := h.list(user, "Main", true)
			side := h.list(user, "Side", false)
			h.ccyStock(user, main, 100, tc.dest)
			h.ccyStock(user, side, 200, tc.moved)
			ok(t, h.Do(http.MethodDelete, "/v1/portfolio/lists/"+side.String(), tok, nil), 204)
			if got := strings.Join(h.mainRows(main), ","); got != tc.want && got != reverseJoin(tc.want) {
				t.Fatalf("rows %s, want %s", got, tc.want)
			}
		})
	}
}

// reverseJoin accepts the two-row expectation in either sorted order.
func reverseJoin(s string) string {
	p := strings.Split(s, ",")
	sort.Strings(p)
	return strings.Join(p, ",")
}

// Characterisation, not a promise: one portfolio holding a symbol in two
// currencies is two stock rows, but the portfolio valuation groups by symbol,
// so the summary shows one allocation item, sums the shares and costs, and
// takes the first stored currency for the group. Pinned so a change to this
// is deliberate (see the Task 7 report).
func TestSummaryGroupsTwoCurrencyRowsBySymbol(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "") // flag off, whatever the shell exports
	h := newHarness(t)
	user := h.CreateUser("twoccy@example.com")
	list := h.list(user, "Main", true)
	dkk, sek := "DKK", "SEK"
	h.ccyStock(user, list, 100, &dkk)
	h.ccyStock(user, list, 200, &sek)
	r := h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	ok(t, r, 200)
	var s struct {
		TotalCost  float64 `json:"totalCost"`
		Allocation []struct {
			Symbol string `json:"symbol"`
		} `json:"allocation"`
	}
	r.JSON(t, &s)
	if s.TotalCost != 3000 || len(s.Allocation) != 1 || s.Allocation[0].Symbol != "AAA" {
		t.Fatalf("%s", r.Body)
	}
}

// The default list already holds the symbol in two currencies: the deleted
// portfolio's row merges into the one of its own currency, whichever the
// database would return first, and no third row appears.
func TestDeletePortfolioMergesIntoTheMatchingCurrencyRow(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "") // flag off, whatever the shell exports
	s := func(v string) *string { return &v }
	for _, moved := range []string{"USD", "EUR"} {
		t.Run(moved, func(t *testing.T) {
			h := newHarness(t)
			user := h.CreateUser("match@example.com")
			tok := h.Token(user)
			main := h.list(user, "Main", true)
			side := h.list(user, "Side", false)
			h.ccyStock(user, main, 100, s("USD"))
			h.ccyStock(user, main, 300, s("EUR"))
			h.ccyStock(user, side, 200, s(moved))
			ok(t, h.Do(http.MethodDelete, "/v1/portfolio/lists/"+side.String(), tok, nil), 204)
			want := map[string]string{"USD": "AAA:10@300:EUR,AAA:20@150:USD", "EUR": "AAA:10@100:USD,AAA:20@250:EUR"}[moved]
			if got := strings.Join(h.mainRows(main), ","); got != want {
				t.Fatalf("rows %s, want %s", got, want)
			}
		})
	}
}
