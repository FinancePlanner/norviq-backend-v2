package market_test

import (
	"context"
	"slices"
	"testing"

	"norviq-api/internal/features/market"
	"norviq-api/internal/store/marketdatadb"
	"norviq-api/internal/testutil"
)

func TestParseHistorySource(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want market.HistorySource
		ok   bool
	}{
		{"", market.SourceFMP, true},
		{"fmp", market.SourceFMP, true},
		{" FMP_then_Yahoo ", market.SourceFMPThenYahoo, true},
		{"yahoo", market.SourceYahoo, true},
		{"yaho", market.SourceFMP, false},
	} {
		if got, ok := market.ParseHistorySource(c.raw); got != c.want || ok != c.ok {
			t.Errorf("ParseHistorySource(%q) = %q, %v, want %q, %v", c.raw, got, ok, c.want, c.ok)
		}
	}
}

func ingestionSymbols(t *testing.T, app *testutil.App, cadence bool, source market.HistorySource) []market.IngestionSymbol {
	t.Helper()
	got, err := market.IngestionSymbols(context.Background(), marketdatadb.New(app.Deps.DB), cadence, source)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestIngestionSymbols(t *testing.T) {
	app := testutil.NewApp(t, nil)
	addWatchlistSymbol(t, app, "ZETA")
	addWatchlistSymbol(t, app, "aapl")

	got := ingestionSymbols(t, app, true, market.SourceYahoo)
	// 150 large caps, AAPL among them, plus ZETA.
	if len(got) != 151 {
		t.Fatalf("%d symbols, want 151", len(got))
	}
	if got[0] != (market.IngestionSymbol{Symbol: "AAPL"}) || got[1] != (market.IngestionSymbol{Symbol: "ZETA"}) {
		t.Errorf("first two %+v, want the user's AAPL and ZETA", got[:2])
	}
	seen := map[string]bool{}
	for i, s := range got {
		if seen[s.Symbol] {
			t.Errorf("%s listed twice", s.Symbol)
		}
		seen[s.Symbol] = true
		if i >= 2 && !s.LargeCapOnly {
			t.Errorf("%s is nobody's, want LargeCapOnly", s.Symbol)
		}
		if i >= 3 && got[i-1].Symbol > s.Symbol {
			t.Errorf("large caps not sorted: %s before %s", got[i-1].Symbol, s.Symbol)
		}
	}
	if !seen["BRK.B"] || seen["BRK-B"] {
		t.Error("the large cap must be spelled BRK.B, as the app does")
	}

	if got := ingestionSymbols(t, app, true, market.SourceFMPThenYahoo); len(got) != 151 {
		t.Errorf("fmp_then_yahoo: %d symbols, want 151", len(got))
	}
	if got := ingestionSymbols(t, app, true, market.SourceFMP); len(got) != 2 {
		t.Errorf("fmp: %d symbols, want only the user's 2", len(got))
	}
	if got := ingestionSymbols(t, app, false, market.SourceYahoo); len(got) != 0 {
		t.Errorf("Cadence off: %d symbols, want none", len(got))
	}
}

// Portfolio, tax and zones look bars up under the symbol as the user wrote it,
// so a user's BRK-B keeps its own history beside the large cap's BRK.B.
func TestIngestionSymbolsKeepsTheUsersShareClassSpelling(t *testing.T) {
	app := testutil.NewApp(t, nil)
	addWatchlistSymbol(t, app, "BRK-B")

	got := ingestionSymbols(t, app, true, market.SourceYahoo)
	if len(got) != 151 || got[0] != (market.IngestionSymbol{Symbol: "BRK-B"}) {
		t.Fatalf("%d symbols starting with %+v, want 151 starting with the user's BRK-B", len(got), got[0])
	}
	if !slices.Contains(got, market.IngestionSymbol{Symbol: "BRK.B", LargeCapOnly: true}) {
		t.Error("the large cap BRK.B is missing")
	}
}
