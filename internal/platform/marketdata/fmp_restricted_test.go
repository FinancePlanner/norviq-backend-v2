package marketdata

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"norviq-api/internal/platform/cache"
)

// FMP's own words for its two kinds of 402.
const (
	fmpRestrictedBody    = "Restricted Endpoint: This endpoint is not available under your current subscription please visit our subscription page to upgrade your plan at https://financialmodelingprep.com/"
	fmpPremiumSymbolBody = "Premium Query Parameter: 'Special Endpoint : This value set for 'symbol' is not available under your current subscription please visit our subscription page to upgrade your plan at https://financialmodelingprep.com/"
)

func restrictedClient(s *stub) *FMP {
	return &FMP{BaseURL: s.srv.URL, APIKey: "test", Cache: cache.NewMemory(), Client: s.srv.Client(), Logger: slog.New(slog.DiscardHandler)}
}

func TestFMPAsksOnceForAnEndpointOutsideThePlan(t *testing.T) {
	s := newStub(t)
	s.on("/stable/senate-trades", http.StatusPaymentRequired, fmpRestrictedBody)
	s.on("/stable/earnings", http.StatusOK, []any{})
	f := restrictedClient(s)
	ctx := context.Background()

	_, first := f.SenateTrades(ctx, "AAPL")
	_, second := f.SenateTrades(ctx, "MSFT")
	if Status(first) != http.StatusPaymentRequired || second == nil || second.Error() != first.Error() {
		t.Fatalf("first %v, second %v: want the same 402", first, second)
	}
	if n := s.count("/stable/senate-trades"); n != 1 {
		t.Errorf("asked FMP %d times for an endpoint outside the plan, want 1", n)
	}
	var out []any
	if err := f.Get(ctx, "/stable/earnings", nil, &out); err != nil {
		t.Errorf("another endpoint: %v", err)
	}
}

func TestFMPSymbolOutsideThePlanBlocksNoOtherSymbol(t *testing.T) {
	const path = "/stable/historical-price-eod/light"
	s := newStub(t)
	s.routes[path] = func(r *http.Request) (int, any) {
		if r.URL.Query().Get("symbol") == "XLE" {
			return http.StatusPaymentRequired, fmpPremiumSymbolBody
		}
		return http.StatusOK, []any{}
	}
	f := restrictedClient(s)
	ctx := context.Background()
	var out []any

	if err := f.Get(ctx, path, Query{Q("symbol", "XLE")}, &out); Status(err) != http.StatusPaymentRequired {
		t.Fatalf("XLE: %v, want 402", err)
	}
	if err := f.Get(ctx, path, Query{Q("symbol", "AAPL")}, &out); err != nil {
		t.Errorf("AAPL after XLE was refused: %v", err)
	}
}

// Stocks and crypto share the intraday endpoint; the plan may treat them apart.
func TestFMPRestrictedStockChartDoesNotBlockCrypto(t *testing.T) {
	const path = "/stable/historical-chart/5min"
	s := newStub(t)
	s.routes[path] = func(r *http.Request) (int, any) {
		if r.URL.Query().Get("symbol") == "AAPL" {
			return http.StatusPaymentRequired, fmpRestrictedBody
		}
		return http.StatusOK, []any{}
	}
	f := restrictedClient(s)
	ctx := context.Background()
	var out []any

	if err := f.Get(ctx, path, Query{Q("symbol", "AAPL")}, &out); Status(err) != http.StatusPaymentRequired {
		t.Fatalf("AAPL: %v, want 402", err)
	}
	if err := f.Get(ctx, path, Query{Q("symbol", "BTCUSD")}, &out); err != nil {
		t.Errorf("BTCUSD after AAPL was refused: %v", err)
	}
}

func TestFMPRestrictedEndpointStays402DuringARateLimit(t *testing.T) {
	s := newStub(t)
	s.on("/stable/senate-trades", http.StatusPaymentRequired, fmpRestrictedBody)
	f := restrictedClient(s)
	ctx := context.Background()

	_, _ = f.SenateTrades(ctx, "AAPL")
	f.Cache.Set(ctx, FMPRateLimitedKey, 60, 60)
	if _, err := f.SenateTrades(ctx, "MSFT"); Status(err) != http.StatusPaymentRequired {
		t.Errorf("restricted endpoint during a rate limit: %v, want 402", err)
	}
	if _, err := f.HouseTrades(ctx, "MSFT"); Status(err) == http.StatusPaymentRequired || err == nil {
		t.Errorf("another endpoint during a rate limit: %v, want the rate limit error", err)
	}
}

// The stock page asks for these for every company, and robots read many pages.
func TestOwnershipOutsideThePlanCostsOneCallPerEndpoint(t *testing.T) {
	s := newStub(t)
	svc := NewFromSettings(Settings{FMPBaseURL: s.srv.URL, FMPAPIKey: "test"}, nil, nil, s.srv.Client(), slog.New(slog.DiscardHandler))
	svc.Cache = cache.NewMemory()
	svc.FMP.Cache = svc.Cache
	ctx := context.Background()
	paths := []string{
		"/stable/insider-trading/search",
		"/stable/senate-trades",
		"/stable/house-trades",
		"/stable/institutional-ownership/extract-analytics/holder",
		"/stable/institutional-ownership/symbol-positions-summary",
	}
	for _, p := range paths {
		s.on(p, http.StatusPaymentRequired, fmpRestrictedBody)
	}
	for _, symbol := range []string{"AAPL", "MSFT", "XLE"} {
		if resp, err := svc.InsiderActivity(ctx, symbol, 365); err != nil || len(resp.Trades) != 0 {
			t.Errorf("%s insider %+v %v", symbol, resp, err)
		}
		if resp, err := svc.CongressTrades(ctx, symbol); err != nil || len(resp.Trades) != 0 {
			t.Errorf("%s congress %+v %v", symbol, resp, err)
		}
		if _, err := svc.InstitutionalOwnership(ctx, symbol); err != nil {
			t.Errorf("%s institutional %v", symbol, err)
		}
	}
	for _, p := range paths {
		if n := s.count(p); n != 1 {
			t.Errorf("%s asked %d times, want 1", p, n)
		}
	}
}

func TestInsiderActivitySaysWhenTheProviderGaveNothing(t *testing.T) {
	const path = "/stable/insider-trading/search"
	s := newStub(t)
	svc := NewFromSettings(Settings{FMPBaseURL: s.srv.URL, FMPAPIKey: "test"}, nil, nil, s.srv.Client(), slog.New(slog.DiscardHandler))
	svc.Cache = cache.NewMemory()
	svc.FMP.Cache = cache.NewMemory()
	ctx := context.Background()

	s.on(path, http.StatusPaymentRequired, fmpPremiumSymbolBody)
	if resp, err := svc.InsiderActivity(ctx, "AAPL", 180); err != nil || !resp.Degraded {
		t.Errorf("refused: degraded=%v err=%v, want degraded", resp.Degraded, err)
	}
	s.on(path, http.StatusOK, []any{})
	for _, from := range []string{"provider", "cache"} {
		if resp, err := svc.InsiderActivity(ctx, "AAPL", 180); err != nil || resp.Degraded {
			t.Errorf("no trades, from the %s: degraded=%v err=%v, want a complete answer", from, resp.Degraded, err)
		}
	}
}
