package portfolio_test

import (
	"net/http"
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// unpricedFixture is one list (base USD) holding A 10 × 90 (quoted 100, also
// in the quote cache today), B 4 × 40 (no quote; a USD close of 50 on the
// previous weekday) and C 2 × 30 (neither), all stored in USD.
type unpricedFixture struct {
	user uuid.UUID
	list uuid.UUID
	row  portfoliodb.PortfolioList
}

// previousWeekday is the last Monday-Friday before t's day.
func previousWeekday(t time.Time) time.Time {
	d := t.UTC().AddDate(0, 0, -1)
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

func (h *jobHarness) unpricedFixture(email string, now time.Time) unpricedFixture {
	h.T.Helper()
	user := h.CreateUser(email)
	l := h.listRow(user, "Main", "actual")
	h.stockIn(user, l.ID, "A", 10, 90, ptr("USD"))
	h.stockIn(user, l.ID, "B", 4, 40, ptr("USD"))
	h.stockIn(user, l.ID, "C", 2, 30, ptr("USD"))
	h.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES (gen_random_uuid(), 'test', 'A', 'USD', 100, $1, now())`, now)
	h.barIn("B", previousWeekday(now), 50, "USD")
	h.quoteSet(map[string]marketdata.QuoteResponse{"A": {Symbol: "A", Currency: "USD", CurrentPrice: 100}})
	return unpricedFixture{user: user, list: l.ID, row: l}
}

// Characterisation: with the flag off an unpriced holding counts at its buy
// price in the live summary (B and C both), while the snapshot prices B at its
// stored close, leaves C out of market value and keeps C in cost basis.
func TestUnpricedFlagOffLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newJobHarness(t)
	now := time.Now().UTC()
	f := h.unpricedFixture("unpriced-off@example.com", now)

	one := h.summary(t, f.user, f.list)
	if one.TotalValue != 1220 || one.TotalCost != 1120 || one.UnrealizedPnl != 100 || len(one.Allocation) != 3 {
		t.Fatalf("single %+v", one)
	}
	if b := alloc(one, "B"); b.Value != 160 {
		t.Fatalf("B %+v", b)
	}
	if c := alloc(one, "C"); c.Value != 60 {
		t.Fatalf("C %+v", c)
	}
	all := h.allSummary(t, f.user)
	if all.TotalValue != 1220 || all.TotalCost != 1120 || len(all.Allocation) != 3 {
		t.Fatalf("all %+v", all)
	}

	out := h.capture(f.row, now)
	if out.Priced != 2 || out.Missing != 1 {
		t.Fatalf("capture %+v", out)
	}
	row := h.fxSnapshot(f.user)
	if row.market != 1200 || row.cost != 1120 || row.nMiss != 1 || row.asOf != nil || len(row.missing) != 0 {
		t.Fatalf("snapshot %+v", row)
	}
}

// Characterisation: the all-portfolios cash with the flag off counts a legacy
// account linked to no portfolio and leaves out a portfolio's manual cash
// positions, which only the single-portfolio summary counts.
func TestAllPortfoliosFlagOffCashSet(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newHarness(t)
	user := h.CreateUser("cashset-off@example.com")
	list := h.list(user, "Main", true)
	h.cash(user, list, 100)
	legacy := h.account(user, nil, "manual")
	h.exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', 40, now(), now())`, uuid.New(), legacy)
	h.exec(`INSERT INTO portfolio_cash_positions (id, portfolio_id, label, currency, balance, as_of) VALUES ($1, $2, 'Cash', 'USD', 25, now())`, uuid.New(), list)

	r := h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	ok(t, r, 200)
	var all struct {
		TotalValue  float64 `json:"totalValue"`
		CashBalance float64 `json:"cashBalance"`
	}
	r.JSON(t, &all)
	if all.CashBalance != 140 || all.TotalValue != 140 {
		t.Fatalf("all %+v", all)
	}
	r = h.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+list.String(), h.Token(user), nil)
	ok(t, r, 200)
	var one struct {
		TotalValue  float64 `json:"totalValue"`
		CashBalance float64 `json:"cashBalance"`
	}
	r.JSON(t, &one)
	if one.CashBalance != 125 || one.TotalValue != 125 {
		t.Fatalf("single %+v", one)
	}
}
