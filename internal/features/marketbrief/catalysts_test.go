package marketbrief

import (
	"reflect"
	"testing"
	"time"

	"norviq-api/internal/platform/yahoochart"
)

func keysOf(cs []EditionCatalyst) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Key)
	}
	return out
}

func TestCatalystsFor(t *testing.T) {
	amc, bmo, odd := "amc", "bmo", "xyz"
	tests := []struct {
		name     string
		slot     string
		date     string
		earnings []FactEarnings
		at       time.Time
		want     []EditionCatalyst
		wantKeys []string
	}{
		{
			name: "open on an ECB day lists the decision", slot: SlotMorning, date: "2026-12-17",
			at:   time.Date(2026, 12, 17, 8, 25, 0, 0, lisbon),
			want: []EditionCatalyst{{Key: "ecb", Date: "2026-12-17", Time: "14:15", Timezone: "Europe/Berlin", Source: "calendar"}},
		},
		{
			name: "open drops a release already past", slot: SlotMorning, date: "2026-12-18",
			at: time.Date(2026, 12, 18, 8, 25, 0, 0, lisbon), wantKeys: []string{"boj"},
		},
		{
			name: "close on a Friday lists Monday only", slot: SlotEvening, date: "2026-11-06",
			at: time.Date(2026, 11, 6, 21, 35, 0, 0, lisbon), wantKeys: []string{"china_cpi"},
		},
		{
			name: "close on Friday skips its own day", slot: SlotEvening, date: "2026-12-18",
			at: time.Date(2026, 12, 18, 21, 35, 0, 0, lisbon),
		},
		{
			name: "close on 2026-12-11 sees an empty Monday", slot: SlotEvening, date: "2026-12-11",
			at: time.Date(2026, 12, 11, 21, 35, 0, 0, lisbon),
		},
		{
			name: "BoJ keeps an empty time", slot: SlotMorning, date: "2026-12-18",
			at:   time.Date(2026, 12, 18, 8, 25, 0, 0, lisbon),
			want: []EditionCatalyst{{Key: "boj", Date: "2026-12-18", Timezone: "Asia/Tokyo", Source: "calendar"}},
		},
		{
			name: "open lists mapped earnings only", slot: SlotMorning, date: "2026-12-04",
			earnings: []FactEarnings{{Symbol: "AVGO", Hour: &amc}, {Symbol: "LULU", Hour: &odd}, {Symbol: "NOHR"}},
			at:       time.Date(2026, 12, 4, 8, 25, 0, 0, lisbon),
			want:     []EditionCatalyst{{Key: "earnings", Date: "2026-12-04", Timezone: "America/New_York", Symbol: "AVGO", Session: "after_close", Source: "earnings"}},
		},
		{
			name: "close has no earnings", slot: SlotEvening, date: "2026-12-04",
			earnings: []FactEarnings{{Symbol: "AVGO", Hour: &bmo}},
			at:       time.Date(2026, 12, 4, 21, 35, 0, 0, lisbon),
		},
		{
			name: "nothing returns nil", slot: SlotMorning, date: "2026-12-02",
			at: time.Date(2026, 12, 2, 8, 25, 0, 0, lisbon),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := catalystsFor(tc.slot, tc.date, tc.earnings, tc.at)
			if tc.want != nil || tc.wantKeys == nil {
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got %+v want %+v", got, tc.want)
				}
				return
			}
			if !reflect.DeepEqual(keysOf(got), tc.wantKeys) {
				t.Fatalf("got %+v want keys %v", got, tc.wantKeys)
			}
		})
	}
}

func TestCatalystsForCapsEarnings(t *testing.T) {
	bmo := "bmo"
	var cal []FactEarnings
	for i := range 15 {
		cal = append(cal, FactEarnings{Symbol: string(rune('A' + i)), Hour: &bmo})
	}
	got := catalystsFor(SlotMorning, "2026-12-02", cal, time.Date(2026, 12, 2, 8, 25, 0, 0, lisbon))
	if len(got) != 10 || got[9].Symbol != "J" {
		t.Fatalf("%d %+v", len(got), got)
	}
}

func TestCatalystTitle(t *testing.T) {
	for _, tc := range []struct{ key, symbol, lang, want string }{
		{"fomc", "", "pt-PT", "Decisão de taxas da Fed (FOMC)"},
		{"earnings", "AVGO", "en", "AVGO earnings"},
		{"earnings", "AVGO", "pt-PT", "Resultados de AVGO"},
		{"us_cpi", "", "en", "US CPI"},
	} {
		if got := catalystTitle(tc.key, tc.symbol, tc.lang); got != tc.want {
			t.Errorf("%s/%s: %q", tc.key, tc.lang, got)
		}
	}
}

func TestGroundedNumbersIncludesRanges(t *testing.T) {
	lo, hi, ylo, yhi := 6712.4, 6790.0, 5100.25, 7001.5
	f := buildFacts(SlotMorning, "2026-12-02",
		[]yahoochart.Quote{{Symbol: "^GSPC", Price: 6750, PreviousClose: 6700, MarketTime: time.Date(2026, 12, 2, 7, 0, 0, 0, lisbon), DayLow: &lo, DayHigh: &hi, YearLow: &ylo, YearHigh: &yhi}},
		nil, nil, nil, time.Date(2026, 12, 2, 8, 25, 0, 0, lisbon))
	q := f.Quotes[0]
	if q.DayLow == nil || *q.DayLow != 6712.4 || q.YearHigh == nil || *q.YearHigh != 7001.5 {
		t.Fatalf("%+v", q)
	}
	grounded := f.GroundedNumbers()
	for _, text := range []string{"6,712.4", "6.712,4", "7,001.5"} {
		toks := numberTokens(text)
		ok := false
		for _, tok := range toks {
			for _, r := range tok.readings {
				for _, g := range grounded {
					if r-g <= tok.tolerance && g-r <= tok.tolerance {
						ok = true
					}
				}
			}
		}
		if !ok {
			t.Errorf("%s not grounded", text)
		}
	}
}

func TestFactsCarryCatalysts(t *testing.T) {
	f := buildFacts(SlotMorning, "2026-12-17", nil, nil, nil, nil, time.Date(2026, 12, 17, 8, 25, 0, 0, lisbon))
	want := []FactCatalyst{{Title: "ECB rate decision", Date: "2026-12-17", Time: "14:15", Timezone: "Europe/Berlin"}}
	if !reflect.DeepEqual(f.Catalysts, want) {
		t.Fatalf("%+v", f.Catalysts)
	}
}

func TestFactsRangesFollowEditionRules(t *testing.T) {
	at := time.Date(2026, 12, 2, 8, 25, 0, 0, lisbon)
	lo, hi, ylo, yhi := 6712.4, 6790.0, 5100.25, 7001.5
	badLo, badHi := 6800.0, 6790.0
	quote := func(mt time.Time, dl, dh *float64) Facts {
		return buildFacts(SlotMorning, "2026-12-02",
			[]yahoochart.Quote{{Symbol: "^GSPC", Price: 6750, PreviousClose: 6700, MarketTime: mt, DayLow: dl, DayHigh: dh, YearLow: &ylo, YearHigh: &yhi}},
			nil, nil, nil, at)
	}
	has := func(f Facts, v float64) bool {
		for _, g := range f.GroundedNumbers() {
			if g == v {
				return true
			}
		}
		return false
	}

	stale := quote(time.Date(2026, 12, 1, 21, 0, 0, 0, lisbon), &lo, &hi)
	q := stale.Quotes[0]
	if q.DayLow != nil || q.DayHigh != nil || has(stale, 6712.4) || has(stale, 6790) {
		t.Fatalf("previous-session day range leaked: %+v", q)
	}
	if q.YearLow == nil || q.YearHigh == nil || !has(stale, 5100.25) {
		t.Fatalf("52-week range dropped: %+v", q)
	}

	swapped := quote(at, &badLo, &badHi).Quotes[0]
	if swapped.DayLow != nil || swapped.DayHigh != nil {
		t.Fatalf("low > high kept: %+v", swapped)
	}
	below, above := 6000.0, 6100.0
	outside := quote(at, &below, &above).Quotes[0]
	if outside.DayLow != nil || outside.DayHigh != nil {
		t.Fatalf("price outside range kept: %+v", outside)
	}
}
