package marketdata

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"norviq-api/internal/platform/cache"
)

const finnhubRefusedBody = `{"error":"You don't have access to this resource."}`

func refusedHistoryClient(s *stub) *Finnhub {
	return &Finnhub{BaseURL: s.srv.URL, APIKey: "test", DefaultCurrency: "USD", Cache: cache.NewMemory(), Client: s.srv.Client(), Logger: slog.New(slog.DiscardHandler)}
}

func emptyHistory(t *testing.T, f *Finnhub, symbol string) {
	t.Helper()
	h, err := f.History(context.Background(), symbol, nil, nil)
	if err != nil || h.Symbol != symbol || h.Bars == nil || len(h.Bars) != 0 {
		t.Fatalf("history of %s: %+v, %v; want an empty history and no error", symbol, h, err)
	}
}

func TestFinnhubAsksOnceForHistoryOutsideThePlan(t *testing.T) {
	s := newStub(t)
	s.on("/stock/candle", http.StatusForbidden, finnhubRefusedBody)
	s.on("/quote", http.StatusOK, map[string]any{"c": 101.5})
	s.on("/stock/profile2", http.StatusOK, map[string]any{"currency": "EUR"})
	f := refusedHistoryClient(s)

	for _, symbol := range []string{"AAPL", "MSFT", "BRK.B", "SAP.DE"} {
		emptyHistory(t, f, symbol)
	}
	if n := s.count("/stock/candle"); n != 1 {
		t.Errorf("asked Finnhub %d times for history outside the plan, want 1", n)
	}
	if q, err := f.Quote(context.Background(), "AAPL"); err != nil || q.Price != 101.5 {
		t.Errorf("quote after history was refused: %+v, %v", q, err)
	}
}

// The same words refuse one foreign symbol on a plan that covers US history.
func TestFinnhubRefusedForeignSymbolBlocksNoOther(t *testing.T) {
	s := newStub(t)
	s.routes["/stock/candle"] = func(r *http.Request) (int, any) {
		if r.URL.Query().Get("symbol") == "SAP.DE" {
			return http.StatusForbidden, finnhubRefusedBody
		}
		return http.StatusOK, map[string]any{"s": "ok", "t": []int64{1_780_000_000}, "o": []float64{1}, "h": []float64{2}, "l": []float64{1}, "c": []float64{2}, "v": []float64{10}}
	}
	f := refusedHistoryClient(s)

	emptyHistory(t, f, "SAP.DE")
	if h, err := f.History(context.Background(), "AAPL", nil, nil); err != nil || len(h.Bars) != 1 {
		t.Errorf("AAPL after SAP.DE was refused: %+v, %v; want its bar", h, err)
	}
}

// A wrong key, a throttle and an outage pass; they say nothing about the plan.
func TestFinnhubPassingHistoryFailureIsNotRemembered(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusBadGateway} {
		s := newStub(t)
		s.on("/stock/candle", status, "{}")
		f := refusedHistoryClient(s)
		emptyHistory(t, f, "AAPL")
		emptyHistory(t, f, "MSFT")
		if n := s.count("/stock/candle"); n != 2 {
			t.Errorf("after status %d: asked %d times, want 2", status, n)
		}
	}
}

func TestFinnhubHistoryWorksWithoutACache(t *testing.T) {
	s := newStub(t)
	s.on("/stock/candle", http.StatusForbidden, finnhubRefusedBody)
	f := refusedHistoryClient(s)
	f.Cache = nil
	emptyHistory(t, f, "AAPL")
}
