package portfolio_test

import (
	"context"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// /v1/portfolio/summary and /v1/pnl answered realizedPnl 0 always. Now they
// sum broker lot disposals and manual/ledger sells (transactions.realized_pnl)
// over the portfolio's accounts, converted into its base currency; a sell a
// disposal already accounts for is counted once.
func TestRealizedPnlFromDisposalsAndSellsFlagOn(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	q := &stubQuotes{fail: true}
	app := testutil.NewApp(t, []server.Feature{portfolio.Feature{Quotes: q}})
	h := &harness{App: app, quotes: q}
	h.fxToday("USD", "1.1")
	user := h.CreateUser("realized@example.com")
	main := h.list(user, "Main", true)
	other := h.list(user, "Other", false)
	h.stock(user, main, "AAPL", 4, 100)
	// Priced, so the /pnl row exists: an unpriced holding is left out.
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100}})

	aapl, sap := uuid.New(), uuid.New()
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'r1', 'AAPL', 'NASDAQ', 'USD', now())`, aapl)
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'r2', 'SAP', 'XETRA', 'EUR', now())`, sap)
	broker := h.account(user, &main, "ibkr")
	manual := h.account(user, &main, "manual")
	elsewhere := h.account(user, &other, "manual")

	tx := func(account, instrument uuid.UUID, currency string, realized *float64) uuid.UUID {
		id := uuid.New()
		h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
			VALUES ($1, $2, $3, 'sell', 1, 1, $4, '2026-03-01', $5, now())`, id, account, instrument, currency, realized)
		return id
	}
	disposal := func(account, instrument uuid.UUID, currency string, sale uuid.UUID, realized float64) {
		lot := uuid.New()
		h.exec(`INSERT INTO lots (id, account_id, instrument_id, open_date, open_quantity, remaining_quantity, open_price, currency, status, created_at)
			VALUES ($1, $2, $3, '2025-01-10', 1, 0, 1, $4, 'closed', now())`, lot, account, instrument, currency)
		h.exec(`INSERT INTO lot_disposals (id, lot_id, transaction_id, quantity, proceeds, cost_basis, realized_pnl, holding_period, created_at)
			VALUES ($1, $2, $3, 1, 0, 0, $4, 'long_term', now())`, uuid.New(), lot, sale, realized)
	}
	// Broker sales: AAPL +5 USD, SAP +10 EUR (11 USD).
	disposal(broker, aapl, "USD", tx(broker, aapl, "USD", nil), 5)
	disposal(broker, sap, "EUR", tx(broker, sap, "EUR", nil), 10)
	// Manual sell: AAPL +7.
	tx(manual, aapl, "USD", fp(7))
	// A sell with both a stored P&L (3) and a disposal (2): the disposal wins.
	disposal(manual, aapl, "USD", tx(manual, aapl, "USD", fp(3)), 2)
	// Another portfolio's sale: only in the all-portfolios summary.
	tx(elsewhere, aapl, "USD", fp(100))

	var s struct {
		RealizedPnl float64 `json:"realizedPnl"`
	}
	r := h.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+main.String(), h.Token(user), nil)
	ok(t, r, 200)
	r.JSON(t, &s)
	if math.Abs(s.RealizedPnl-25) > 1e-9 {
		t.Fatalf("main realizedPnl = %v, want 25: %s", s.RealizedPnl, r.Body)
	}
	r = h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	ok(t, r, 200)
	r.JSON(t, &s)
	if math.Abs(s.RealizedPnl-125) > 1e-9 {
		t.Fatalf("all realizedPnl = %v, want 125: %s", s.RealizedPnl, r.Body)
	}

	r = h.Do(http.MethodGet, "/v1/pnl?portfolioId="+main.String(), h.Token(user), nil)
	ok(t, r, 200)
	var p struct {
		Items []struct {
			Symbol      string  `json:"symbol"`
			RealizedPnl float64 `json:"realizedPnl"`
		} `json:"items"`
	}
	r.JSON(t, &p)
	if len(p.Items) != 1 || p.Items[0].Symbol != "AAPL" || math.Abs(p.Items[0].RealizedPnl-14) > 1e-9 {
		t.Fatalf("pnl items: %s", r.Body)
	}

	// No sales at all: still the 0 the contract always had.
	fresh := h.CreateUser("realized-none@example.com")
	h.list(fresh, "Main", true)
	r = h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(fresh), nil)
	ok(t, r, 200)
	if !strings.Contains(string(r.Body), `"realizedPnl":0`) {
		t.Fatalf("%s", r.Body)
	}
}

// A disposal in a currency with no rate is left out and reported, never
// counted 1:1; with a rate it converts at EUR->base over EUR->currency.
func TestRealizedPnlMissingRateNotOneToOne(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("realized-missing@example.com")
	main := h.list(user, "Main", true)
	h.stock(user, main, "AAPL", 1, 100)
	h.fxToday("USD", "1.05")
	novo := uuid.New()
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'r9', 'NOVO', 'CPH', 'DKK', now())`, novo)
	acct := h.account(user, &main, "manual")
	h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
		VALUES ($1, $2, $3, 'sell', 1, 1, 'DKK', '2026-03-01', 746, now())`, uuid.New(), acct, novo)

	s := h.summary(t, user, main)
	if s.RealizedPnl != 0 || len(s.FxMissing) != 1 || s.FxMissing[0] != "DKK" {
		t.Fatalf("missing: %+v", s)
	}
	h.fxToday("DKK", "7.46")
	s = h.summary(t, user, main)
	if math.Abs(s.RealizedPnl-746*1.05/7.46) > 0.011 || len(s.FxMissing) != 0 {
		t.Fatalf("with rate: %+v", s)
	}
}

type stubFx map[string]float64

func (s stubFx) Fx(_ context.Context, pair string) (marketdata.FxRateResponse, error) {
	rate, ok := s[strings.ToUpper(pair)]
	if !ok {
		return marketdata.FxRateResponse{}, context.DeadlineExceeded
	}
	return marketdata.FxRateResponse{Base: pair[:3], Quote: pair[3:], Rate: rate}, nil
}

// R28: with the flag unset the Finnhub FxSource path runs as it always did.
// /v1/portfolio/summary and /v1/pnl answered realizedPnl 0 always. Now they
// sum broker lot disposals and manual/ledger sells (transactions.realized_pnl)
// over the portfolio's accounts, converted into its base currency; a sell a
// disposal already accounts for is counted once.
func TestRealizedPnlFromDisposalsAndSellsFlagOff(t *testing.T) {
	q := &stubQuotes{fail: true}
	app := testutil.NewApp(t, []server.Feature{portfolio.Feature{Quotes: q, Fx: stubFx{"EURUSD": 1.1}}})
	h := &harness{App: app, quotes: q}
	user := h.CreateUser("realized@example.com")
	main := h.list(user, "Main", true)
	other := h.list(user, "Other", false)
	h.stock(user, main, "AAPL", 4, 100)

	aapl, sap := uuid.New(), uuid.New()
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'r1', 'AAPL', 'NASDAQ', 'USD', now())`, aapl)
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'r2', 'SAP', 'XETRA', 'EUR', now())`, sap)
	broker := h.account(user, &main, "ibkr")
	manual := h.account(user, &main, "manual")
	elsewhere := h.account(user, &other, "manual")

	tx := func(account, instrument uuid.UUID, currency string, realized *float64) uuid.UUID {
		id := uuid.New()
		h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
			VALUES ($1, $2, $3, 'sell', 1, 1, $4, '2026-03-01', $5, now())`, id, account, instrument, currency, realized)
		return id
	}
	disposal := func(account, instrument uuid.UUID, currency string, sale uuid.UUID, realized float64) {
		lot := uuid.New()
		h.exec(`INSERT INTO lots (id, account_id, instrument_id, open_date, open_quantity, remaining_quantity, open_price, currency, status, created_at)
			VALUES ($1, $2, $3, '2025-01-10', 1, 0, 1, $4, 'closed', now())`, lot, account, instrument, currency)
		h.exec(`INSERT INTO lot_disposals (id, lot_id, transaction_id, quantity, proceeds, cost_basis, realized_pnl, holding_period, created_at)
			VALUES ($1, $2, $3, 1, 0, 0, $4, 'long_term', now())`, uuid.New(), lot, sale, realized)
	}
	// Broker sales: AAPL +5 USD, SAP +10 EUR (11 USD).
	disposal(broker, aapl, "USD", tx(broker, aapl, "USD", nil), 5)
	disposal(broker, sap, "EUR", tx(broker, sap, "EUR", nil), 10)
	// Manual sell: AAPL +7.
	tx(manual, aapl, "USD", fp(7))
	// A sell with both a stored P&L (3) and a disposal (2): the disposal wins.
	disposal(manual, aapl, "USD", tx(manual, aapl, "USD", fp(3)), 2)
	// Another portfolio's sale: only in the all-portfolios summary.
	tx(elsewhere, aapl, "USD", fp(100))

	var s struct {
		RealizedPnl float64 `json:"realizedPnl"`
	}
	r := h.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+main.String(), h.Token(user), nil)
	ok(t, r, 200)
	r.JSON(t, &s)
	if math.Abs(s.RealizedPnl-25) > 1e-9 {
		t.Fatalf("main realizedPnl = %v, want 25: %s", s.RealizedPnl, r.Body)
	}
	r = h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	ok(t, r, 200)
	r.JSON(t, &s)
	if math.Abs(s.RealizedPnl-125) > 1e-9 {
		t.Fatalf("all realizedPnl = %v, want 125: %s", s.RealizedPnl, r.Body)
	}

	r = h.Do(http.MethodGet, "/v1/pnl?portfolioId="+main.String(), h.Token(user), nil)
	ok(t, r, 200)
	var p struct {
		Items []struct {
			Symbol      string  `json:"symbol"`
			RealizedPnl float64 `json:"realizedPnl"`
		} `json:"items"`
	}
	r.JSON(t, &p)
	if len(p.Items) != 1 || p.Items[0].Symbol != "AAPL" || math.Abs(p.Items[0].RealizedPnl-14) > 1e-9 {
		t.Fatalf("pnl items: %s", r.Body)
	}

	// No sales at all: still the 0 the contract always had.
	fresh := h.CreateUser("realized-none@example.com")
	h.list(fresh, "Main", true)
	r = h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(fresh), nil)
	ok(t, r, 200)
	if !strings.Contains(string(r.Body), `"realizedPnl":0`) {
		t.Fatalf("%s", r.Body)
	}
}

// recordingFx is a stub FX source that remembers every pair it was asked for.
type recordingFx struct {
	rates map[string]float64
	mu    sync.Mutex
	asked []string
}

func (f *recordingFx) Fx(_ context.Context, pair string) (marketdata.FxRateResponse, error) {
	f.mu.Lock()
	f.asked = append(f.asked, pair)
	f.mu.Unlock()
	rate, ok := f.rates[pair]
	if !ok {
		return marketdata.FxRateResponse{}, context.DeadlineExceeded
	}
	return marketdata.FxRateResponse{Base: pair[:3], Quote: pair[3:], Rate: rate}, nil
}

// Owner decision 2026-12-10 ("Normalise now"): flag-off realized P&L converts
// a minor-unit row (pence) through its major currency, scaled by the minor
// factor; the source is never asked for a pence pair. Every other code keeps
// the legacy path: upper-cased, blank is the base, 1:1 (logged) without a rate.
func TestRealizedLegacyNormalisesMinorUnits(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "") // flag off, whatever the shell exports
	const gbpusd = 1.25
	cases := []struct {
		name     string
		base     string
		currency string
		want     float64
		asked    []string
	}{
		{"GBp pence to pounds", "USD", "GBp", 10 * gbpusd, []string{"GBPUSD"}},
		{"GBX pence to pounds", "USD", "GBX", 10 * gbpusd, []string{"GBPUSD"}},
		{"USD label unchanged", "USD", "USD", 1000, nil},
		{"lower-case usd as today", "USD", "usd", 1000, nil},
		{"upper-case GBP not scaled", "USD", "GBP", 1000 * gbpusd, []string{"GBPUSD"}},
		{"lower-case gbp not scaled", "USD", "gbp", 1000 * gbpusd, []string{"GBPUSD"}},
		{"blank is base", "USD", "", 1000, nil},
		{"odd-length code as today", "USD", "USDX", 1000, []string{"USDXUSD"}},
		{"base GBP with GBp row, no FX", "GBP", "GBp", 10, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &recordingFx{rates: map[string]float64{"GBPUSD": gbpusd}}
			q := &stubQuotes{fail: true}
			app := testutil.NewApp(t, []server.Feature{portfolio.Feature{Quotes: q, Fx: src}})
			h := &harness{App: app, quotes: q}
			user := h.CreateUser("realized-minor@example.com")
			list := h.listIn(user, "Main", tc.base, true)
			h.stock(user, list, "AAPL", 1, 100)
			inst := uuid.New()
			h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'm1', 'AAPL', 'NASDAQ', 'USD', now())`, inst)
			acct := h.account(user, &list, "manual")
			h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
				VALUES ($1, $2, $3, 'sell', 1, 1, $4, '2026-03-01', 1000, now())`, uuid.New(), acct, inst, tc.currency)

			var s struct {
				RealizedPnl float64 `json:"realizedPnl"`
			}
			r := h.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+list.String(), h.Token(user), nil)
			ok(t, r, 200)
			r.JSON(t, &s)
			if math.Abs(s.RealizedPnl-tc.want) > 1e-9 {
				t.Fatalf("realizedPnl = %v, want %v: %s", s.RealizedPnl, tc.want, r.Body)
			}
			src.mu.Lock()
			defer src.mu.Unlock()
			if strings.Join(src.asked, ",") != strings.Join(tc.asked, ",") {
				t.Fatalf("FX pairs asked = %v, want %v", src.asked, tc.asked)
			}
		})
	}
}
