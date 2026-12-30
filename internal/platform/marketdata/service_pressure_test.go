package marketdata

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// pressureInsiderFrom serves rows from the FMP stub and returns the card's
// insider section. Rows are {transaction type, acquired/disposed, shares}. It
// needs no database, so these tests never skip.
func pressureInsiderFrom(t *testing.T, rows ...[3]any) *MarketPressureInsider {
	t.Helper()
	st := newStub(t)
	svc := NewFromSettings(Settings{FMPBaseURL: st.srv.URL, FMPAPIKey: "test-fmp"}, nil, nil, st.srv.Client(), slog.New(slog.DiscardHandler))
	now := time.Now().UTC()
	wire := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		wire = append(wire, map[string]any{
			"symbol": "AAPL", "transactionDate": FormatDateOnly(now.AddDate(0, 0, -10)),
			"transactionType": r[0], "acquisitionOrDisposition": r[1], "securitiesTransacted": r[2],
		})
	}
	st.on("/stable/insider-trading/search", 200, wire)
	got := svc.pressureInsider(context.Background(), "AAPL", now)
	if got == nil {
		t.Fatal("no insider section")
	}
	return got
}

func TestPressureInsiderCountsOnlyPurchasesAndSales(t *testing.T) {
	got := pressureInsiderFrom(t,
		[3]any{"P-Purchase", "A", 100},
		[3]any{"S-Sale", "D", 40},
		[3]any{"A-Award", "A", 1000},
		[3]any{"M-Exempt", "A", 2000},
		[3]any{"F-InKind", "D", 3000},
		[3]any{"G-Gift", "D", 4000},
		[3]any{"C-Conversion", "A", 5000},
		[3]any{"D-Return", "D", 6000},
	)
	if got.BuyCount != 1 || got.SellCount != 1 || got.NetShares != 60 {
		t.Fatalf("buys %d sells %d net %v", got.BuyCount, got.SellCount, got.NetShares)
	}
	if len(got.Notable) != 2 ||
		got.Notable[0].Side != "buy" || got.Notable[0].Shares != 100 ||
		got.Notable[1].Side != "sell" || got.Notable[1].Shares != 40 {
		t.Fatalf("notable %+v", got.Notable)
	}
}

func TestPressureInsiderAwardsOnly(t *testing.T) {
	got := pressureInsiderFrom(t,
		[3]any{"A-Award", "A", 1000},
		[3]any{"A-Award", "A", 500},
	)
	if got.BuyCount != 0 || got.SellCount != 0 || got.NetShares != 0 || got.LastActivityAt != nil || len(got.Notable) != 0 {
		t.Fatalf("insider %+v", got)
	}
	if with, without := PressureTemperature(2, 1, got), PressureTemperature(2, 1, nil); with != without {
		t.Fatalf("temperature %v, without insiders %v", with, without)
	}
}

func TestPressureInsiderCodeDecides(t *testing.T) {
	got := pressureInsiderFrom(t, [3]any{"S-Sale", "A", 40})
	if got.BuyCount != 0 || got.SellCount != 1 || got.NetShares != -40 {
		t.Fatalf("insider %+v", got)
	}
}
