package statistics_test

import (
	"slices"
	"testing"

	"norviq-api/internal/features/statistics"
)

// A calendar row left out for want of a rate for the currency its closes are
// quoted in lists that currency in the overview's fxMissing. NESN is priced
// from its EUR live quote (no conversion), but its cached quote, the unit of
// its stored closes, is CHF, which has no rate: the holding counts in every
// total and only the calendar leaves it out. A row left out for want of a
// cached quote (SAP) keeps today's behavior: it is not a rate problem, so it
// is not in fxMissing, and its holding is priced, so it is not in unpriced
// either; nothing lists it. A cached quote in a code fx.Normalize rejects
// (EURO) is listed, trimmed and uppercased, as converted cash lists one; a
// blank one (BLNK) is like no cached quote and is not. A rate-missing row
// with no stored closes in the window (NOKC, NOK) loses no calendar point
// and is not listed. Sector gains build no calendar and list nothing new.
func TestCalendarLeftOutRowsListed(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	listA := e.fxSeed(t)
	e.bar(t, "AAPL", "2026-03-14", 96)
	e.bar(t, "NOVO", "2026-03-14", 672)
	for _, h := range []struct {
		symbol, cached string
		quoted, bars   bool
	}{
		{"NESN", "CHF", true, true},
		{"SAP", "", false, true},
		{"ACME", " euro ", true, true},
		{"BLNK", "", true, true},
		{"NOKC", "NOK", true, false},
	} {
		e.stock(t, listA, h.symbol, 1, 80)
		if h.quoted {
			e.cachedQuote(t, h.symbol, h.cached, 95)
		}
		if h.bars {
			e.bar(t, h.symbol, "2026-03-14", 90)
			e.bar(t, h.symbol, "2026-03-15", 100)
		}
		e.quotes[h.symbol] = live(h.symbol, "EUR", 100, 0)
	}

	m := e.overview(t)
	for _, sym := range []string{"NESN", "SAP", "ACME", "BLNK", "NOKC"} {
		if v := summaryOf(m, sym); v.MarketValue != 100 {
			t.Fatalf("%s %+v", sym, v)
		}
	}
	// AAPL 16 + NOVO 4: the other rows are out of the calendar.
	if cal := m.ImportedStocks.CalendarPerformance; len(cal) != 2 || cal[1].Pnl != 20 {
		t.Fatalf("calendar %+v", cal)
	}
	if !slices.Equal(m.FxMissing, []string{"CHF", "EURO"}) || len(m.Unpriced) != 0 {
		t.Fatalf("fxMissing %v unpriced %v", m.FxMissing, m.Unpriced)
	}
	var out statistics.StatisticsDTO
	e.get(t, "/v1/statistics/overview", &out)
	if !slices.Equal(out.FxMissing, []string{"CHF", "EURO"}) {
		t.Fatalf("http fxMissing %v", out.FxMissing)
	}
	var gains statistics.SectorGainsResponse
	e.get(t, "/v1/statistics/stocks/sector-gains", &gains)
	if len(gains.FxMissing) != 0 {
		t.Fatalf("gains fxMissing %v", gains.FxMissing)
	}
}
