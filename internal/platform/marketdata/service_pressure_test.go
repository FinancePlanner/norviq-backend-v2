package marketdata

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"norviq-api/internal/platform/cache"
)

// newPressureService is a stubbed FMP service without a database, so these
// tests never skip.
func newPressureService(t *testing.T) (*Service, *stub, *cache.Memory) {
	t.Helper()
	st := newStub(t)
	mem := cache.NewMemory()
	svc := NewFromSettings(Settings{FMPBaseURL: st.srv.URL, FMPAPIKey: "test-fmp"}, nil, nil, st.srv.Client(), slog.New(slog.DiscardHandler))
	svc.Cache = mem
	svc.FMP.Cache = mem
	return svc, st, mem
}

// insiderRow is one FMP insider row dated daysAgo days before now.
func insiderRow(daysAgo int, code, acquiredDisposed string, shares float64) map[string]any {
	return map[string]any{
		"symbol": "AAPL", "transactionDate": FormatDateOnly(time.Now().UTC().AddDate(0, 0, -daysAgo)),
		"transactionType": code, "acquisitionOrDisposition": acquiredDisposed, "securitiesTransacted": shares,
	}
}

// pressureInsiderFrom serves rows from the FMP stub and returns the card's
// insider section.
func pressureInsiderFrom(t *testing.T, rows ...map[string]any) *MarketPressureInsider {
	t.Helper()
	svc, st, _ := newPressureService(t)
	st.on("/stable/insider-trading/search", 200, rows)
	return svc.pressureInsider(context.Background(), "AAPL", time.Now().UTC())
}

func TestPressureInsiderCountsOnlyPurchasesAndSales(t *testing.T) {
	got := pressureInsiderFrom(t,
		insiderRow(10, "P-Purchase", "A", 100),
		insiderRow(10, "S-Sale", "D", 40),
		insiderRow(10, "A-Award", "A", 1000),
		insiderRow(10, "M-Exempt", "A", 2000),
		insiderRow(10, "F-InKind", "D", 3000),
		insiderRow(10, "G-Gift", "D", 4000),
		insiderRow(10, "C-Conversion", "A", 5000),
		insiderRow(10, "D-Return", "D", 6000),
	)
	if got == nil || got.BuyCount != 1 || got.SellCount != 1 || got.NetShares != 60 {
		t.Fatalf("insider %+v", got)
	}
	if len(got.Notable) != 2 ||
		got.Notable[0].Side != "buy" || got.Notable[0].Shares != 100 ||
		got.Notable[1].Side != "sell" || got.Notable[1].Shares != 40 {
		t.Fatalf("notable %+v", got.Notable)
	}
}

// The apps would show a section of zeros as "net buying 0", so there is none.
func TestPressureInsiderAwardsOnly(t *testing.T) {
	got := pressureInsiderFrom(t,
		insiderRow(10, "A-Award", "A", 1000),
		insiderRow(10, "A-Award", "A", 500),
	)
	if got != nil {
		t.Fatalf("insider %+v", got)
	}
}

func TestPressureInsiderTradesOnlyOutsideWindow(t *testing.T) {
	got := pressureInsiderFrom(t,
		insiderRow(pressureInsiderWindowDays+10, "P-Purchase", "A", 100),
		insiderRow(pressureInsiderWindowDays+10, "S-Sale", "D", 40),
		insiderRow(10, "A-Award", "A", 1000),
	)
	if got != nil {
		t.Fatalf("insider %+v", got)
	}
}

func TestPressureInsiderCodeDecides(t *testing.T) {
	got := pressureInsiderFrom(t, insiderRow(10, "S-Sale", "A", 40))
	if got == nil || got.BuyCount != 0 || got.SellCount != 1 || got.NetShares != -40 {
		t.Fatalf("insider %+v", got)
	}
}

func TestPressureCountsAndCachesInsiderTrades(t *testing.T) {
	svc, st, mem := newPressureService(t)
	ctx := context.Background()
	st.on("/stable/quote", 200, []map[string]any{{"symbol": "AAPL", "name": "Apple", "price": 100, "changePercentage": 2, "change": 2, "volume": 300, "timestamp": 1730000000}})
	st.on("/stable/historical-price-eod/light", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2024-01-02", "price": 99, "volume": 100},
		{"symbol": "AAPL", "date": "2024-01-03", "price": 100, "volume": 100},
	})
	st.on("/stable/insider-trading/search", 200, []map[string]any{
		insiderRow(10, "P-Purchase", "A", 100),
		insiderRow(10, "S-Sale", "D", 40),
		insiderRow(10, "A-Award", "A", 1000),
	})

	got, err := svc.Pressure(ctx, "aapl")
	if err != nil {
		t.Fatal(err)
	}
	if got.Insider == nil || got.Insider.BuyCount != 1 || got.Insider.SellCount != 1 || got.Insider.NetShares != 60 {
		t.Fatalf("insider %+v", got.Insider)
	}
	var cached MarketPressureResponse
	if !mem.Get(ctx, "market:pressure:v2:AAPL", &cached) || cached.Insider == nil || cached.Insider.NetShares != 60 {
		t.Fatalf("cached %+v", cached)
	}
}
