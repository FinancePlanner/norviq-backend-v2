package portfolio_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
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
	return h.unpricedWith(email, now, previousWeekday(now), "USD")
}

// unpricedWith is unpricedFixture with B's close dated barDay in barCcy.
func (h *jobHarness) unpricedWith(email string, now, barDay time.Time, barCcy string) unpricedFixture {
	h.T.Helper()
	user := h.CreateUser(email)
	l := h.listRow(user, "Main", "actual")
	h.stockIn(user, l.ID, "A", 10, 90, ptr("USD"))
	h.stockIn(user, l.ID, "B", 4, 40, ptr("USD"))
	h.stockIn(user, l.ID, "C", 2, 30, ptr("USD"))
	h.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES (gen_random_uuid(), 'test', 'A', 'USD', 100, $1, now())`, now)
	h.barIn("B", barDay, 50, barCcy)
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

// MARK: - one unpriced-holding rule (flag on)

// closeAt stores a close for symbol on day in currency.
func (h *harness) closeAt(symbol string, day time.Time, close float64, currency string) {
	h.T.Helper()
	h.exec(`INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ($1, $2, $3, $3, $3, $3, $3, $4, 'test')`, symbol, portfolio.StartOfDay(day).Format("2006-01-02"), close, currency)
}

type unpricedSummary struct {
	BaseCurrency  string      `json:"baseCurrency"`
	TotalValue    float64     `json:"totalValue"`
	TotalCost     float64     `json:"totalCost"`
	UnrealizedPnl float64     `json:"unrealizedPnl"`
	RealizedPnl   float64     `json:"realizedPnl"`
	DayChange     *float64    `json:"dayChange"`
	Allocation    []liveAlloc `json:"allocation"`
	FxMissing     []string    `json:"fxMissing"`
	Unpriced      []string    `json:"unpriced"`
	raw           map[string]any
}

func (h *harness) unpricedSummary(t *testing.T, user uuid.UUID, query string) unpricedSummary {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/summary"+query, h.Token(user), nil)
	ok(t, r, 200)
	var s unpricedSummary
	r.JSON(t, &s)
	r.JSON(t, &s.raw)
	return s
}

// live is the single-list live valuation the summary runs, read directly.
func (h *harness) live(t *testing.T, user, list uuid.UUID, rates fx.Rates) portfolio.Valuation {
	t.Helper()
	stocks, err := portfoliodb.New(h.Deps.DB).StocksForUserList(context.Background(), portfoliodb.StocksForUserListParams{UserID: user, PortfolioListID: list})
	if err != nil {
		t.Fatal(err)
	}
	svc := portfolio.ValuationService{Quotes: h.quotes, Closes: portfolio.SnapshotValuator{DB: h.Deps.DB}}
	v, err := svc.Value(context.Background(), stocks, 0, "USD", rates, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// snapshot is the nightly snapshot's valuation of the list, read directly.
func (h *harness) snapshot(t *testing.T, user, list uuid.UUID, rates fx.Rates, now time.Time) portfolio.SnapshotValuation {
	t.Helper()
	v, err := portfolio.SnapshotValuator{DB: h.Deps.DB, Rates: rates}.Value(context.Background(), user, list, now, portfolio.PricingLive, "USD")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func liveHolding(v portfolio.Valuation, symbol string) *portfolio.HoldingValuation {
	for i := range v.Holdings {
		if v.Holdings[i].Symbol == symbol {
			return &v.Holdings[i]
		}
	}
	return nil
}

// A live quote, else the latest stored close, else left out and listed: A at
// its quote, B at its close of 50, C out of every total (value, cost, P&L, day
// change) and in unpriced, in the live summary and the snapshot alike. With
// the flag off nothing changes.
func TestUnpricedRuleFlagOn(t *testing.T) {
	t.Run("flag on", func(t *testing.T) {
		t.Setenv("FX_VALUATION_ENABLED", "true")
		h := newJobHarness(t)
		now := time.Now().UTC()
		f := h.unpricedFixture("unpriced-on@example.com", now)
		h.fxToday("USD", "1.25")
		change := 2.0
		h.quoteSet(map[string]marketdata.QuoteResponse{"A": {Symbol: "A", Currency: "USD", CurrentPrice: 100, Change: &change}})

		one := h.unpricedSummary(t, f.user, "?portfolioId="+f.list.String())
		if one.TotalValue != 1200 || one.TotalCost != 1060 || one.UnrealizedPnl != 140 || one.DayChange == nil || *one.DayChange != 20 {
			t.Fatalf("single %+v", one)
		}
		if !slices.Equal(one.Unpriced, []string{"C"}) || len(one.FxMissing) != 0 {
			t.Fatalf("unpriced %v fxMissing %v", one.Unpriced, one.FxMissing)
		}
		if len(one.Allocation) != 2 || alloc(liveSummary{Allocation: one.Allocation}, "B").Value != 200 || alloc(liveSummary{Allocation: one.Allocation}, "C").Symbol != "?" {
			t.Fatalf("allocation %+v", one.Allocation)
		}

		v := h.live(t, f.user, f.list, h.ecb())
		b := liveHolding(v, "B")
		if b == nil || b.CurrentPrice == nil || *b.CurrentPrice != 50 || b.HasLiveQuote || b.DayChange != nil || b.DayChangePercent != nil ||
			b.MarketValue != 200 || b.Currency != "USD" || b.Shares != 4 {
			t.Fatalf("B %+v", b)
		}
		if liveHolding(v, "C") != nil || !slices.Equal(v.Unpriced, []string{"C"}) || v.TotalCost != 1060 {
			t.Fatalf("C left out: %+v unpriced %v cost %v", liveHolding(v, "C"), v.Unpriced, v.TotalCost)
		}

		h.displayCurrency(f.user, "EUR")
		all := h.unpricedSummary(t, f.user, "")
		if all.BaseCurrency != "EUR" || all.TotalValue != 960 || all.TotalCost != 848 || !slices.Equal(all.Unpriced, []string{"C"}) {
			t.Fatalf("all %+v", all)
		}

		snap := h.snapshot(t, f.user, f.list, h.ecb(), now)
		if snap.MarketValue != 1200 || snap.CostBasis != 1060 || snap.PricedSymbols != 2 || snap.MissingSymbols != 1 || !slices.Equal(snap.Unpriced, []string{"C"}) {
			t.Fatalf("snapshot %+v", snap)
		}
		out := h.capture(f.row, now)
		if out.Kind != portfolio.CaptureCapturedPartial || out.Priced != 2 || out.Missing != 1 {
			t.Fatalf("capture %+v", out)
		}
		row := h.fxSnapshot(f.user)
		if row.market != one.TotalValue || row.cost != one.TotalCost || row.nMiss != 1 || len(row.missing) != 0 {
			t.Fatalf("snapshot row %+v, live %v / %v", row, one.TotalValue, one.TotalCost)
		}
	})
	t.Run("flag off", func(t *testing.T) {
		t.Setenv("FX_VALUATION_ENABLED", "false")
		h := newJobHarness(t)
		now := time.Now().UTC()
		f := h.unpricedFixture("unpriced-flag-off@example.com", now)
		one := h.unpricedSummary(t, f.user, "?portfolioId="+f.list.String())
		if one.TotalValue != 1220 || one.TotalCost != 1120 || one.UnrealizedPnl != 100 || len(one.Allocation) != 3 {
			t.Fatalf("single %+v", one)
		}
		if _, present := one.raw["unpriced"]; present {
			t.Fatalf("unpriced present with the flag off: %v", one.raw["unpriced"])
		}
		all := h.unpricedSummary(t, f.user, "")
		if all.TotalValue != 1220 || all.TotalCost != 1120 {
			t.Fatalf("all %+v", all)
		}
		if _, present := all.raw["unpriced"]; present {
			t.Fatalf("all: unpriced present with the flag off")
		}
	})
}

// A close counts when it is at most 31 days old and its currency is a code
// fx.Normalize accepts; otherwise the holding is left out, live and snapshot.
func TestUnpricedCloseAgeAndCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	today := portfolio.StartOfDay(time.Now())
	cases := []struct {
		name   string
		barDay time.Time
		ccy    string
		priced bool
	}{
		{"31 days old", today.AddDate(0, 0, -31), "USD", true},
		{"32 days old", today.AddDate(0, 0, -32), "USD", false},
		{"empty currency", previousWeekday(today), "", false},
		{"unknown currency", previousWeekday(today), "N/A", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newJobHarness(t)
			now := time.Now().UTC()
			f := h.unpricedWith("unpriced-age@example.com", now, tc.barDay, tc.ccy)
			v := h.live(t, f.user, f.list, h.ecb())
			snap := h.snapshot(t, f.user, f.list, h.ecb(), now)
			want, wantCost, wantUnpriced := 1200.0, 1060.0, []string{"C"}
			if !tc.priced {
				want, wantCost, wantUnpriced = 1000, 900, []string{"B", "C"}
			}
			if v.TotalValue != want || v.TotalCost != wantCost || !slices.Equal(v.Unpriced, wantUnpriced) || (liveHolding(v, "B") != nil) != tc.priced {
				t.Fatalf("live %v / %v unpriced %v", v.TotalValue, v.TotalCost, v.Unpriced)
			}
			if snap.MarketValue != want || snap.CostBasis != wantCost || !slices.Equal(snap.Unpriced, wantUnpriced) {
				t.Fatalf("snapshot %+v", snap)
			}
		})
	}
}

// A close in a minor unit (GBp) on a holding with no stored currency converts
// as a quote would (R25b): pence to pounds, then into the base.
func TestUnpricedMinorUnitClose(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newJobHarness(t)
	now := time.Now().UTC()
	user := h.CreateUser("unpriced-gbp@example.com")
	l := h.listRow(user, "UK", "actual")
	h.stockIn(user, l.ID, "VOD.L", 100, 0.5, nil)
	h.barIn("VOD.L", previousWeekday(now), 72, "GBp")
	h.fxToday("USD", "1.25")
	h.fxToday("GBP", "0.85")
	h.quoteSet(map[string]marketdata.QuoteResponse{})
	v := h.live(t, user, l.ID, h.ecb())
	x := liveHolding(v, "VOD.L")
	if x == nil || x.Currency != "GBP" || x.CurrentPrice == nil || !near2(*x.CurrentPrice, 0.72) || !near2(x.MarketValue, 72) ||
		x.MarketValueInBase == nil || !near2(*x.MarketValueInBase, 72*1.25/0.85) {
		t.Fatalf("VOD.L %+v", x)
	}
	snap := h.snapshot(t, user, l.ID, h.ecb(), now)
	if cents(snap.MarketValue) != cents(v.HoldingsMarketValue) || len(snap.Unpriced) != 0 {
		t.Fatalf("snapshot %+v live %v", snap, v.HoldingsMarketValue)
	}
}

// Across lists each lot is priced by its own rule; a left-out lot is not
// merged, and unpriced lists every symbol with a left-out lot once, sorted. A
// quote at price 0 is no quote.
func TestValueAcrossUnpricedAcrossLists(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-unpriced@example.com")
	h.displayCurrency(user, "USD")
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.stockCcy(user, a, "X", 2, 50, "USD")
	h.stockCcy(user, a, "C", 1, 10, "USD")
	h.stockCcy(user, b, "X", 3, 300, "DKK")
	h.stockCcy(user, b, "C", 1, 10, "USD")
	h.stockCcy(user, b, "D", 1, 10, "USD")
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"X": {Symbol: "X", Currency: "USD", CurrentPrice: 60},
		"D": {Symbol: "D", Currency: "USD", CurrentPrice: 0},
	})
	cv := h.across(t, user, h.ecb())
	if !slices.Equal(cv.Unpriced, []string{"C", "D", "X"}) {
		t.Fatalf("unpriced %v", cv.Unpriced)
	}
	if len(cv.Holdings) != 1 {
		t.Fatalf("holdings %+v", cv.Holdings)
	}
	x := cv.Holdings[0]
	if x.Symbol != "X" || x.Currency != "USD" || x.Shares != 2 || x.MarketValue != 120 || cv.TotalCost != 100 || cv.TotalValue != 120 || len(cv.FxMissing) != 0 {
		t.Fatalf("x %+v total %v cost %v fxMissing %v", x, cv.TotalValue, cv.TotalCost, cv.FxMissing)
	}
}

// A symbol in two lists whose higher-valued lot is left out: the surviving row
// carries the symbol's realized P&L.
func TestPnlAllPortfoliosRealizedOnSurvivingRow(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("cross-realized-survivor@example.com")
	h.displayCurrency(user, "EUR")
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.stockCcy(user, a, "XOM", 2, 50, "USD")
	h.stockCcy(user, b, "XOM", 3, 300, "DKK")
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")
	h.quoteSet(map[string]marketdata.QuoteResponse{"XOM": {Symbol: "XOM", Currency: "USD", CurrentPrice: 60}})
	xom := uuid.New()
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'x1', 'XOM', 'NYSE', 'USD', now())`, xom)
	acct := h.account(user, &a, "manual")
	h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
		VALUES ($1, $2, $3, 'sell', 1, 1, 'USD', '2026-03-01', 125, now())`, uuid.New(), acct, xom)

	p := h.allPnl(t, user)
	if len(p.Items) != 1 || p.Items[0].Symbol != "XOM" || p.Items[0].Currency != "USD" || p.Items[0].RealizedPnl != 100 {
		t.Fatalf("items %+v", p.Items)
	}
	s := h.unpricedSummary(t, user, "")
	if s.RealizedPnl != 100 || !slices.Equal(s.Unpriced, []string{"XOM"}) {
		t.Fatalf("summary %+v", s)
	}
}

// History uses the same 31-day cap: a symbol whose last bar is 40 days before
// a series day is left out of that day with the flag on, and still priced at
// that bar with the flag off, as before.
func TestHistoricalSeriesCloseAgeCap(t *testing.T) {
	h := newJobHarness(t)
	user := h.CreateUser("series-age@example.com")
	l := h.listRow(user, "Main", "actual")
	h.stockIn(user, l.ID, "A", 1, 10, ptr("USD"))
	h.stockIn(user, l.ID, "B", 1, 10, ptr("USD"))
	d0 := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	d1 := d0.AddDate(0, 0, 40)
	h.barIn("A", d0, 100, "USD")
	h.barIn("A", d1, 110, "USD")
	h.barIn("B", d0, 50, "USD")

	on, err := portfolio.SnapshotValuator{DB: h.Deps.DB, Rates: h.ecb()}.HistoricalSeries(h.ctx, user, l.ID, d0, d1, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if len(on) != 2 || on[0].Valuation.MarketValue != 150 || on[1].Valuation.MarketValue != 110 || on[1].Valuation.CostBasis != 10 ||
		!slices.Equal(on[1].Valuation.Unpriced, []string{"B"}) {
		t.Fatalf("flag on %+v", on)
	}
	off, err := portfolio.SnapshotValuator{DB: h.Deps.DB}.HistoricalSeries(h.ctx, user, l.ID, d0, d1, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if len(off) != 2 || off[1].Valuation.MarketValue != 160 || off[1].Valuation.CostBasis != 20 || len(off[1].Valuation.Unpriced) != 0 {
		t.Fatalf("flag off %+v", off)
	}
}

// A cached quote for another listing (USD on a DKK holding) is no quote: the
// snapshot prices the holding at its DKK close, as the live valuation does,
// and does not report it as a listing mismatch.
func TestValuateMismatchedQuoteFallsBackToClose(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newJobHarness(t)
	now := time.Now().UTC()
	user := h.CreateUser("mismatch-close@example.com")
	l := h.listRow(user, "Main", "actual")
	h.stockIn(user, l.ID, "XOM", 3, 280, ptr("DKK"))
	h.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES (gen_random_uuid(), 'test', 'XOM', 'USD', 60, $1, now())`, now)
	h.quoteSet(map[string]marketdata.QuoteResponse{"XOM": {Symbol: "XOM", Currency: "USD", CurrentPrice: 60}})
	h.barIn("XOM", previousWeekday(now), 300, "DKK")
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")

	live := h.live(t, user, l.ID, h.ecb())
	x := liveHolding(live, "XOM")
	if x == nil || x.Currency != "DKK" || x.MarketValue != 900 || x.HasLiveQuote || len(live.Unpriced) != 0 {
		t.Fatalf("live %+v unpriced %v", x, live.Unpriced)
	}
	snap := h.snapshot(t, user, l.ID, h.ecb(), now)
	want := cents(900 * 1.25 / 7.0)
	if snap.MarketValue != want || snap.CostBasis != cents(840*1.25/7.0) || snap.PricedSymbols != 1 || snap.MissingSymbols != 0 ||
		len(snap.Unpriced) != 0 || len(snap.ListingMismatches) != 0 {
		t.Fatalf("snapshot %+v want %v", snap, want)
	}
	// Parity: the snapshot and the live run agree to the cent.
	if snap.MarketValue != cents(live.HoldingsMarketValue) || snap.CostBasis != cents(live.TotalCost) {
		t.Fatalf("snapshot %v / %v, live %v / %v", snap.MarketValue, snap.CostBasis, live.HoldingsMarketValue, live.TotalCost)
	}
}
