package marketdata

import (
	"context"
	"errors"
	"testing"
	"time"

	"norviq-api/internal/store/marketdatadb"

	"github.com/google/uuid"
)

func TestIsUSListing(t *testing.T) {
	for symbol, want := range map[string]bool{
		"TSM": true, "AAPL": true, "BRK.B": true, "BF.B": true, "BRK.A": true,
		"NOVO-B.CO": false, "SHEL.L": false, "7203.T": false, "BRK.C": false,
		"BRK.BA": false, "A.B.CO": false, "SHOP.A.TO": false, "X.A.B": false,
		".B": false, "": false,
		"BINANCE:BTCUSDT": false, "BRK.B:X": false,
	} {
		if got := IsUSListing(symbol); got != want {
			t.Errorf("IsUSListing(%q) = %v, want %v", symbol, got, want)
		}
	}
}

// profile2's currency is the one the company reports in, not the one its US
// listing trades in.
func TestFinnhubPricesUSListingInDollarsWithoutProfile(t *testing.T) {
	for name, status := range map[string]int{"profile says TWD": 200, "profile rate limited": 429} {
		t.Run(name, func(t *testing.T) {
			st := newStub(t)
			st.on("/quote", 200, map[string]any{"c": 340.75, "pc": 338, "t": float64(time.Now().Unix())})
			st.on("/stock/candle", 200, map[string]any{"s": "ok", "t": []int64{1709251200}, "o": []float64{1}, "h": []float64{1}, "l": []float64{1}, "c": []float64{1}, "v": []float64{1}})
			st.on("/stock/profile2", status, map[string]any{"currency": "TWD"})
			// The constant is USD, not the configured default.
			p := &Finnhub{BaseURL: st.srv.URL, APIKey: "stub", DefaultCurrency: "EUR", Client: st.srv.Client()}
			ctx := context.Background()

			q, err := p.Quote(ctx, "tsm")
			if err != nil || q.Currency != "USD" || !q.CurrencyKnown {
				t.Fatalf("quote %+v %v, want known USD", q, err)
			}
			h, err := p.History(ctx, "TSM", nil, nil)
			if err != nil || h.Currency != "USD" || !h.CurrencyKnown || len(h.Bars) != 1 {
				t.Fatalf("history %+v %v, want known USD", h, err)
			}
			st.on("/stock/candle", 500, "down")
			h, err = p.History(ctx, "TSM", nil, nil)
			if err != nil || h.Currency != "USD" || !h.CurrencyKnown {
				t.Fatalf("failed history %+v %v, want known USD", h, err)
			}
			if n := st.count("/stock/profile2"); n != 0 {
				t.Fatalf("profile calls = %d, want 0", n)
			}
		})
	}
}

// Stored TWD labels give way to the next quote and the next ingest.
func TestServiceReplacesStoredForeignLabelOfUSListing(t *testing.T) {
	fx := newFixture(t, true, false)
	ctx := context.Background()
	fx.stub.on("/quote", 200, map[string]any{"c": 340.75, "pc": 338, "t": float64(time.Now().Unix())})
	fx.stub.on("/stock/profile2", 200, map[string]any{"currency": "TWD"})
	day := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	fx.stub.on("/stock/candle", 200, map[string]any{"s": "ok", "t": []int64{day.Unix(), day.AddDate(0, 0, 3).Unix()}, "o": []float64{1, 2}, "h": []float64{1, 2}, "l": []float64{1, 2}, "c": []float64{1, 2}, "v": []float64{1, 2}})

	if _, err := fx.q.UpsertQuoteCache(ctx, marketdatadb.UpsertQuoteCacheParams{ID: uuid.New(), Provider: "finnhub", Symbol: "TSM", Currency: "TWD", CurrencyKnown: true, Price: 300, AsOf: day}); err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.UpsertMarketPriceBars(ctx, "TSM", "TWD", "finnhub", true, []PriceBarResponse{{Date: "2024-03-01", Open: 1, High: 1, Low: 1, Close: 1}}); err != nil {
		t.Fatal(err)
	}
	fx.svc.Config.QuoteTTL = -3600 // the stored quote is stale

	q, err := fx.svc.Quote(ctx, "TSM")
	if err != nil || q.Currency != "USD" {
		t.Fatalf("quote %+v %v, want USD", q, err)
	}
	row, err := fx.q.GetQuoteCache(ctx, marketdatadb.GetQuoteCacheParams{Provider: "finnhub", Symbol: "TSM"})
	if err != nil || row.Currency != "USD" || row.Price != 340.75 {
		t.Fatalf("quote row %+v %v, want USD 340.75", row, err)
	}
	from, to := "2024-03-01", "2024-03-04"
	if _, err := fx.svc.FetchAndStoreProviderHistory(ctx, "TSM", &from, &to); err != nil {
		t.Fatal(err)
	}
	got := fx.barRows(t, "TSM")
	if len(got) != 2 || got["2024-03-01"] != "USD" || got["2024-03-04"] != "USD" {
		t.Fatalf("bar currencies %v, want both USD", got)
	}
}

// The configured default currency does not label a US listing when FMP stands
// in for an empty quote, or on a history served from storage.
func TestServiceUSListingIgnoresDefaultCurrency(t *testing.T) {
	fx := newFixture(t, true, true)
	fx.svc.Tier = TierPremium
	fx.svc.Config.DefaultCurrency = "EUR"
	ctx := context.Background()
	fx.stub.on("/quote", 200, map[string]any{"c": 0, "pc": 0, "t": 0})
	fx.stub.on("/stable/quote", 200, []map[string]any{{"symbol": "MSFT", "name": "Microsoft", "price": 400.5, "changePercentage": 1.2, "change": 4, "timestamp": 1730000000}})

	q, err := fx.svc.Quote(ctx, "MSFT")
	if err != nil || q.Currency != "USD" {
		t.Fatalf("fallback quote %+v %v, want USD", q, err)
	}
	for symbol, want := range map[string]string{"MSFT": "USD", "SAP.DE": "EUR"} {
		h, err := fx.svc.ArchivedHistory(ctx, symbol, nil, nil)
		if err != nil || h.Currency != want {
			t.Fatalf("%s archived currency %q %v, want %s", symbol, h.Currency, err, want)
		}
	}
}

// The FMP stand-in for an empty quote is known to be in USD, so it replaces a
// stored label that was recorded as known.
func TestFMPFallbackQuoteReplacesStoredForeignLabel(t *testing.T) {
	fx := newFixture(t, true, true)
	fx.svc.Tier = TierPremium
	fx.svc.Config.QuoteTTL = -3600 // the stored quote is stale
	ctx := context.Background()
	fx.stub.on("/quote", 200, map[string]any{"c": 0, "pc": 0, "t": 0})
	fx.stub.on("/stable/quote", 200, []map[string]any{{"symbol": "TSM", "name": "TSM", "price": 340.75, "changePercentage": 1.2, "change": 4, "timestamp": 1730000000}})
	if _, err := fx.q.UpsertQuoteCache(ctx, marketdatadb.UpsertQuoteCacheParams{ID: uuid.New(), Provider: "finnhub", Symbol: "TSM", Currency: "TWD", CurrencyKnown: true, Price: 300, AsOf: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.Quote(ctx, "TSM"); err != nil {
		t.Fatal(err)
	}
	row, err := fx.q.GetQuoteCache(ctx, marketdatadb.GetQuoteCacheParams{Provider: "finnhub", Symbol: "TSM"})
	if err != nil || row.Currency != "USD" || row.Price != 340.75 {
		t.Fatalf("quote row %+v %v, want USD 340.75", row, err)
	}
}

// failingHistory is a provider whose history call fails.
type failingHistory struct{ Provider }

func (failingHistory) History(context.Context, string, *time.Time, *time.Time) (History, error) {
	return History{}, errors.New("down")
}

// Both answers History gives from stored bars label a US listing USD, whatever
// the default currency.
func TestHistoryFromStorageOfUSListingIsDollars(t *testing.T) {
	for name, age := range map[string]int{"fresh": 0, "stale after a failed fetch": 400} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t, true, false)
			fx.svc.Config.DefaultCurrency = "EUR"
			fx.svc.Provider = failingHistory{fx.svc.Provider}
			ctx := context.Background()
			day := StartOfDay(time.Now().UTC().AddDate(0, 0, -age))
			for symbol, want := range map[string]string{"TSM": "USD", "SAP.DE": "EUR"} {
				if err := fx.svc.upsertPriceHistory(ctx, symbol, []PriceBar{{Date: day, Open: 1, High: 1, Low: 1, Close: 1}}); err != nil {
					t.Fatal(err)
				}
				h, err := fx.svc.History(ctx, symbol, nil, nil)
				if err != nil || h.Currency != want || len(h.Bars) != 1 {
					t.Fatalf("%s history %+v %v, want %s", symbol, h, err, want)
				}
			}
		})
	}
}
