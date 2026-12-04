package export

import (
	"strconv"
	"strings"
)

// Doc is everything a layout needs to draw one brief: every string already
// localized and formatted, so the exports agree with the web page. It is
// built by marketbrief.BuildDoc; this package must not import marketbrief.
type Doc struct {
	Lang, EditionName, EditionID, DateLong, Headline, Dek string
	// Revision is 0 for a legacy brief (no edition).
	Revision int
	// Published and DataAsOf are "22:33" in Lisbon time; DataAsOf is ""
	// for a legacy brief.
	Published, DataAsOf string
	// Cards lists the lead group first, catalog order inside each group.
	Cards []Card
	// Chart is nil without series.
	Chart   *ChartData
	Lead    *Story
	Stories []Story
	// CrossAsset holds rates (in bp), currencies, commodities, volatility,
	// crypto and Asia.
	CrossAsset []Row
	// MarketNotes are extra lines for the "Market data" block of the
	// methodology, one paragraph each; nil when the brief needs none.
	MarketNotes []string
	// Sources are cited hosts, de-duplicated, in item order.
	Sources []string
	// SourceList is every source the edition cites, in full. When set it is
	// drawn instead of Sources; nil for an edition that stored none.
	SourceList []DocSource
	// Provenance is the one-line credit, e.g.
	// "Market data: Yahoo Finance · Published 22:33 Lisbon · MI-2026-11-20-C r1".
	Provenance string
	// URL is canonical, query-free except ?lang=pt-PT.
	URL      string
	Degraded bool
	// Sessions are today's closed or shortened markets, one line each, e.g.
	// "US stocks — shortened session (closes 13:00 ET)". Empty on a regular
	// day, when the report prints nothing for them.
	Sessions []string
	// Missing names what did not arrive. Rows missing because their market
	// is closed are folded into that market's Sessions line instead.
	Missing []string
	// Earnings are the morning's earnings items, ranked from 1 like the
	// stories. Empty in the evening, and the report then has no section.
	Earnings []Story
	// Written says how the narrative was written, one line each, e.g.
	// "Written by claude-haiku-5-5 · generated in 41 s". Empty for an edition saved
	// before its provenance was recorded.
	Written []string
	// Narrative is the structured, themed brief. Nil for a brief written
	// before narratives (and for any export without one): the report then
	// draws the lead story and the stories exactly as before.
	Narrative *DocNarrative
	// Catalysts are the scheduled events the next session may react to,
	// soonest first as stored. Empty when the edition lists none.
	Catalysts []DocCatalyst
	// Movers are the session's US large-cap gainers and losers. Nil unless
	// the edition has at least one row; the report then draws no section.
	Movers *DocMovers
}

// DocMovers is the movers section: gainers and losers, biggest first.
type DocMovers struct {
	Gainers, Losers []DocMover
}

// DocMover is one row. Price and Change are localized ("182.40", "+4.12%" /
// "+4,12%"). Catalyst is the linked item's headline in the doc's language,
// "" when unconfirmed; SourceNo is that item's source's 1-based position in
// SourceList, 0 when it has none.
type DocMover struct {
	Symbol, Name, Price, Change string
	Catalyst                    string
	SourceNo                    int
}

// DocNarrative is the structured narrative of one brief. Regime, Read, Watch
// and each item's Why are analysis, drawn under the analysis label.
type DocNarrative struct {
	Regime, Read string
	Watch        []string
	Items        []DocNarrativeItem
}

// DocNarrativeItem is one themed item. Category is the localized kicker, ""
// when the item has none; Why is "" when the model gave no reason;
// SourceHost is the cited page's host without "www.", "" when there is none.
type DocNarrativeItem struct {
	Category, Headline, Summary, Why string
	Kind                             string
	Tickers                          []string
	SourceHost                       string
}

// DocCatalyst is one row of the catalysts table. Time is "14:15 CET" in the
// release's own zone ("09:30 Beijing" for China, whose CST would read as US
// Central), or "" when it fixes none; Note is the earnings session ("Before
// the open") or the untimed copy, and "" for a timed release. Date is the
// localized short date ("Mon 23 Nov", "seg., 23 nov."): the table's heading
// shows it when every row shares one, and each row shows its own otherwise.
type DocCatalyst struct{ Time, Title, Note, Date string }

// CategoryLabel is the localized kicker for a narrative category key
// ("equities", "rates_macro", "cross_asset" or "policy"); "" for any other.
func CategoryLabel(lang, key string) string {
	str := reportStringsFor(lang)
	switch key {
	case "equities":
		return str.catEquities
	case "rates_macro":
		return str.catRatesMacro
	case "cross_asset":
		return str.catCrossAsset
	case "policy":
		return str.catPolicy
	}
	return ""
}

// SessionNote is the localized note for an earnings session ("before_open",
// "during" or "after_close") and, for key "untimed", the copy for a release
// with no fixed time; "" for anything else.
func SessionNote(lang, key string) string {
	str := reportStringsFor(lang)
	switch key {
	case "before_open":
		return str.beforeOpen
	case "during":
		return str.during
	case "after_close":
		return str.afterClose
	case "untimed":
		return str.untimed
	}
	return ""
}

// Card is one instrument's scorecard.
type Card struct {
	Name, Meta, Level, Change, ChangePct string
	// Dir is "up", "down" or "flat".
	Dir string
	// Spark holds the instrument's intraday values, nil when it has none.
	Spark     []float64
	PrevClose float64
	// Ranges is the day and 52-week ranges and the volume on one line, e.g.
	// "Day 8,093.24–8,144.54 · 52w 7,120.10–8,755.03 · Vol 8,281"; "" when
	// none is known, and the row then has no second line.
	Ranges string
	// Session tags a row whose market is closed or shortened today
	// ("Closed", "Shortened session"); "" on a regular day.
	Session string
}

// ChartData is the comparative intraday chart, in percent from the
// previous close.
type ChartData struct {
	Series []ChartSeries
	// T0 and T1 are unix seconds; TZ is the series' time zone.
	T0, T1 int64
	TZ     string
}

// ChartSeries is one line of the chart.
type ChartSeries struct {
	Name string
	// Points are [unix seconds, percent from previous close].
	Points [][2]float64
	Last   string
}

// Story is one ranked narrative item.
type Story struct {
	Rank       int
	Text       string
	Tickers    []string
	SourceHost string
}

// Row is one cross-asset line. Section is "Rates", "Currencies",
// "Commodities", "Volatility", "Crypto" or "Asia", localized.
type Row struct{ Section, Name, Level, Change, Dir string }

// DocSource is one cited source, ready to draw.
type DocSource struct {
	Title     string // drawable-rune filtered, capped at 140 runes with "…"; "" when none
	Publisher string
	Date      string // localized date, or ""
	Model     bool   // via "model": drawn with the "unverified" label
}

// SourceLine is entry n of the source list: "n. Title — Publisher · Date",
// leaving out empty parts and their separators, and ending in the
// "unverified" label for a source the model cited unchecked.
func SourceLine(lang string, n int, s DocSource) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(n) + ". ")
	if s.Title != "" {
		b.WriteString(s.Title)
		if s.Publisher != "" {
			b.WriteString(" \u2014 " + s.Publisher)
		}
	} else {
		b.WriteString(s.Publisher)
	}
	if s.Date != "" {
		if s.Title != "" || s.Publisher != "" {
			b.WriteString(" \u00b7 ")
		}
		b.WriteString(s.Date)
	}
	if s.Model {
		b.WriteString(" (" + reportStringsFor(lang).unverified + ")")
	}
	return b.String()
}
