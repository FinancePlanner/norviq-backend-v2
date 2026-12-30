package migrate_test

import (
	"context"
	"testing"

	"norviq-api/internal/platform/marketdata"
)

// The migration picks US listings in SQL and the providers pick them in Go:
// both are held to the same symbols.
func TestUSListingCurrencyMigration(t *testing.T) {
	pool, conn := freshDB(t)
	p := gooseProvider(t, conn)
	ctx := context.Background()
	if _, err := p.UpTo(ctx, 26); err != nil {
		t.Fatal(err)
	}
	symbols := map[string]bool{
		"TSM": true, "BRK.B": true, "BF.B": true, "BRK.A": true,
		"NOVO-B.CO": false, "SHEL.L": false, "7203.T": false, "BRK.C": false,
		"BRK.BA": false, "A.B.CO": false, "SHOP.A.TO": false, "X.A.B": false,
		".B": false, "BINANCE:BTCUSDT": false, "BRK.B:X": false,
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	quote := func(provider, symbol, currency string) {
		exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 1, now(), now())`, provider, symbol, currency)
	}
	bar := func(provider, symbol, currency string) {
		exec(`INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
			VALUES ($1, '2024-06-06', 1, 1, 1, 1, 1, $2, $3)`, symbol, currency, provider)
	}
	for symbol := range symbols {
		quote("finnhub", symbol, "TWD")
		bar("fmp", symbol, "TWD")
	}
	bar("finnhub", "ASML", "EUR")
	// Other providers name their own currency.
	quote("ibkr", "SAP", "EUR")
	quote("yahoo", "SAP2", "EUR")
	bar("yahoo", "NVO", "EUR")
	bar("ibkr", "SAP", "EUR")

	if _, err := p.UpTo(ctx, 27); err != nil {
		t.Fatal(err)
	}
	check := func(table, column, provider, symbol, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT currency FROM `+table+` WHERE provider = $1 AND `+column+` = $2`, provider, symbol).Scan(&got); err != nil {
			t.Fatalf("%s %s %s: %v", table, provider, symbol, err)
		}
		if got != want {
			t.Errorf("%s %s %s currency %q, want %q", table, provider, symbol, got, want)
		}
	}
	for symbol, us := range symbols {
		if got := marketdata.IsUSListing(symbol); got != us {
			t.Errorf("IsUSListing(%q) = %v, want %v", symbol, got, us)
		}
		want := "TWD"
		if us {
			want = "USD"
		}
		check("quote_cache", "symbol", "finnhub", symbol, want)
		check("market_price_bars", "instrument_key", "fmp", symbol, want)
	}
	check("market_price_bars", "instrument_key", "finnhub", "ASML", "USD")
	check("quote_cache", "symbol", "ibkr", "SAP", "EUR")
	check("quote_cache", "symbol", "yahoo", "SAP2", "EUR")
	check("market_price_bars", "instrument_key", "yahoo", "NVO", "EUR")
	check("market_price_bars", "instrument_key", "ibkr", "SAP", "EUR")
}
