package marketbrief

import (
	"time"

	"norviq-api/internal/features/macro"
)

// maxEarningsCatalysts caps the earnings rows an edition lists.
const maxEarningsCatalysts = 10

// Catalyst sources.
const (
	catalystSourceCalendar = "calendar"
	catalystSourceEarnings = "earnings"
)

// Earnings sessions.
const (
	SessionBeforeOpen = "before_open"
	SessionDuring     = "during"
	SessionAfterClose = "after_close"
)

// EditionCatalyst is one scheduled event the next session may react to,
// built by the server from the release calendars and the earnings calendar.
type EditionCatalyst struct {
	Key  string `json:"key"`
	Date string `json:"date"`
	// Time is "HH:MM" in Timezone; absent when the issuer fixes no time.
	Time     string `json:"time,omitempty"`
	Timezone string `json:"timezone"`
	Symbol   string `json:"symbol,omitempty"`
	// Session is before_open, during or after_close, for earnings only.
	Session string `json:"session,omitempty"`
	// Source is calendar or earnings.
	Source string `json:"source"`
}

// catalystsFor lists what is still ahead. The open edition covers today's
// releases not yet past at and today's earnings, in the order given (up to
// maxEarningsCatalysts with a known session); the close edition covers the
// next weekday's releases. FACTS passes the whole calendar; the edition
// passes only the companies its earnings items picked (pickedEarnings).
func catalystsFor(slot, tradingDate string, earnings []FactEarnings, at time.Time) []EditionCatalyst {
	day := tradingDate
	if slot != SlotMorning {
		day = nextWeekday(tradingDate)
		if day == "" {
			return nil
		}
	}
	var out []EditionCatalyst
	for _, r := range macro.Releases(day, day) {
		if slot == SlotMorning && r.Time != "" {
			loc, err := time.LoadLocation(r.Timezone)
			if err != nil {
				continue
			}
			when, err := time.ParseInLocation("2006-01-02 15:04", r.Date+" "+r.Time, loc)
			if err != nil || when.Before(at) {
				continue
			}
		}
		out = append(out, EditionCatalyst{Key: r.Key, Date: r.Date, Time: r.Time, Timezone: r.Timezone, Source: catalystSourceCalendar})
	}
	if slot == SlotMorning {
		n := 0
		for _, e := range earnings {
			if n == maxEarningsCatalysts {
				break
			}
			if e.Hour == nil {
				continue
			}
			session, ok := earningsSession(*e.Hour)
			if !ok {
				continue
			}
			out = append(out, EditionCatalyst{Key: "earnings", Date: tradingDate, Timezone: "America/New_York", Symbol: e.Symbol, Session: session, Source: catalystSourceEarnings})
			n++
		}
	}
	return out
}

func earningsSession(hour string) (string, bool) {
	switch hour {
	case "bmo":
		return SessionBeforeOpen, true
	case "dmh":
		return SessionDuring, true
	case "amc":
		return SessionAfterClose, true
	}
	return "", false
}

// nextWeekday is the first Monday-to-Friday date after date, or "" when date
// does not parse.
func nextWeekday(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	for {
		t = t.AddDate(0, 0, 1)
		if wd := t.Weekday(); wd != time.Saturday && wd != time.Sunday {
			return t.Format("2006-01-02")
		}
	}
}

var catalystTitles = map[string][2]string{
	"us_cpi":     {"US CPI", "IPC dos EUA"},
	"fomc":       {"Fed rate decision (FOMC)", "Decisão de taxas da Fed (FOMC)"},
	"ecb":        {"ECB rate decision", "Decisão de taxas do BCE"},
	"hicp_flash": {"Euro-area inflation flash (HICP)", "Estimativa rápida da inflação na zona euro (IHPC)"},
	"boj":        {"Bank of Japan rate decision", "Decisão de taxas do Banco do Japão"},
	"japan_cpi":  {"Japan CPI", "IPC do Japão"},
	"china_cpi":  {"China CPI", "IPC da China"},
}

// catalystTitle is the display title of a catalyst in language ("en" or
// "pt-PT"); an unknown key falls back to the key.
func catalystTitle(key, symbol, language string) string {
	pt := language == "pt-PT"
	if key == "earnings" {
		if pt {
			return "Resultados de " + symbol
		}
		return symbol + " earnings"
	}
	t, ok := catalystTitles[key]
	if !ok {
		return key
	}
	if pt {
		return t[1]
	}
	return t[0]
}
