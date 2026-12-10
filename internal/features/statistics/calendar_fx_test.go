package statistics_test

import (
	"slices"
	"testing"

	"norviq-api/internal/features/statistics"

	"github.com/google/uuid"
)

// A calendar row left out for want of a rate for the currency its closes are
// quoted in lists that currency in the overview's fxMissing (the calendar's
// own list, kept apart from the run's and merged only into a response that
// carries the calendar). NESN is priced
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
	if len(m.FxMissing) != 0 || !slices.Equal(m.CalendarFxMissing, []string{"CHF", "EURO"}) || !slices.Equal(m.DTO().FxMissing, []string{"CHF", "EURO"}) || len(m.Unpriced) != 0 {
		t.Fatalf("run %v calendar %v unpriced %v", m.FxMissing, m.CalendarFxMissing, m.Unpriced)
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
	// The calendar's misses stay with the calendar: a response that carries
	// it lists them, one trimmed of it does not.
	var cal, alloc statistics.StatisticsDTO
	e.get(t, "/v1/statistics/stocks/calendar-performance", &cal)
	e.get(t, "/v1/statistics/stocks/allocation", &alloc)
	if !slices.Equal(cal.FxMissing, []string{"CHF", "EURO"}) || len(alloc.FxMissing) != 0 {
		t.Fatalf("calendar endpoint %v, allocation endpoint %v", cal.FxMissing, alloc.FxMissing)
	}
}

// When no row adds a stored close, the calendar is one fallback point over
// every row's market value, which is already converted. A row out of the
// calendar for want of a rate for its closes' unit loses nothing then, so
// its currency is not listed. Here the only holding, NESN, is priced from its
// EUR live quote but its closes' unit (cached quote CHF) has no rate.
func TestCalendarFallbackPointCountsConvertedValue(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newFxEnv(t)
	list := uuid.New()
	e.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, is_default, base_currency, created_at) VALUES ($1, $2, 'A', true, 'EUR', now())`, list, e.user)
	e.exec(t, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, e.user)
	e.stock(t, list, "NESN", 1, 80)
	e.cachedQuote(t, "NESN", "CHF", 95)
	e.quotes["NESN"] = live("NESN", "EUR", 100, 0)

	m := e.overview(t)
	if v := summaryOf(m, "NESN"); v.MarketValue != 100 {
		t.Fatalf("nesn %+v", v)
	}
	if cal := m.ImportedStocks.CalendarPerformance; len(cal) != 1 || cal[0].Pnl != 0 {
		t.Fatalf("calendar %+v", cal)
	}
	if dto := m.DTO(); len(dto.FxMissing) != 0 || len(m.CalendarFxMissing) != 0 {
		t.Fatalf("fxMissing %v, calendar %v", dto.FxMissing, m.CalendarFxMissing)
	}
}
