package marketbrief

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/platform/yahoochart"
)

// EditionSchemaVersion is bumped when Edition changes shape incompatibly.
const EditionSchemaVersion = 2

// Edition kinds: the publication names for the two slots.
const (
	EditionKindOpen  = "open"
	EditionKindClose = "close"
)

// Asset classes and units of an EditionInstrument.
const (
	AssetIndex      = "index"
	AssetFuture     = "future"
	AssetRate       = "rate"
	AssetCommodity  = "commodity"
	AssetFX         = "fx"
	AssetVolatility = "volatility"
	AssetCrypto     = "crypto"

	UnitPoints  = "points"
	UnitPercent = "percent"
	UnitUSDBbl  = "usd_bbl"
	UnitUSDOz   = "usd_oz"
	UnitUSDLb   = "usd_lb"
	UnitUSD     = "usd"
	UnitFX      = "fx"
)

// editionTimezone is where Norviq publishes: the brief's dates and slots
// are Lisbon's.
const editionTimezone = "Europe/Lisbon"

// Edition is the structured, language-neutral market data a brief was
// written from. Every surface (web page, app, exports) renders its numbers
// from here, so they agree with each other and name the same revision.
// Numbers are computed from the provider's raw values, then rounded once.
type Edition struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	// Revision is 1 for a slot's first brief, one more per regeneration.
	Revision    int    `json:"revision"`
	Status      string `json:"status"`
	PublishedAt string `json:"publishedAt"`
	// MarketDataAsOf is the newest exchange time among the displayed rows.
	MarketDataAsOf *string             `json:"marketDataAsOf,omitempty"`
	Timezone       string              `json:"timezone"`
	Instruments    []EditionInstrument `json:"instruments"`
	Series         []EditionSeries     `json:"series"`
	// Movers are the US large-cap session movers; Close edition only, absent
	// when missing (see MissingMovers).
	Movers  *EditionMovers `json:"movers,omitempty"`
	Quality EditionQuality `json:"quality"`
	// MarketSessions lists the markets closed or on a shortened session on
	// the trading date; absent on a regular day.
	MarketSessions []MarketSession `json:"marketSessions,omitempty"`
	// Provenance says how the narrative was written: every attempt in
	// order, the winner's searches, the items the validator dropped and how
	// long it all took. Absent on editions saved before it existed.
	Provenance *EditionProvenance `json:"provenance,omitempty"`
	// Curve is the US 5s10s slope, set only when both yields are quoted
	// within curveMaxSkew of each other; absent otherwise.
	Curve *EditionCurve `json:"curve,omitempty"`
	// Sources are the sources the kept items cite, de-duplicated by
	// canonical URL, in item order (en items first, then pt-PT).
	Sources []EditionSource `json:"sources,omitempty"`
	// Catalysts are the scheduled events the next session may react to,
	// built by the server; absent when there are none. Earnings rows are
	// only the companies the kept earnings items name (pickedEarnings).
	Catalysts []EditionCatalyst `json:"catalysts,omitempty"`
}

// EditionCurve is the US 10-year minus 5-year yield, in basis points.
type EditionCurve struct {
	// Name is "5s10s".
	Name string `json:"name"`
	// Bps is the 10-year yield minus the 5-year, one decimal.
	Bps float64 `json:"bps"`
	// ChangeBps is the 10-year's move minus the 5-year's, one decimal.
	ChangeBps float64 `json:"changeBps"`
	// AsOf is the later of the two quotes' exchange times.
	AsOf string `json:"asOf"`
}

// curveMaxSkew is how far apart the two yields' stamps may be.
const curveMaxSkew = 60 * time.Minute

// curveFrom is the 5s10s curve from ^TNX and ^FVX, or nil unless both are
// present (first of each symbol wins, as in buildEdition) and stamped within
// curveMaxSkew of each other.
func curveFrom(quotes []yahoochart.Quote) *EditionCurve {
	var tnx, fvx *yahoochart.Quote
	for i := range quotes {
		switch quotes[i].Symbol {
		case "^TNX":
			if tnx == nil {
				tnx = &quotes[i]
			}
		case "^FVX":
			if fvx == nil {
				fvx = &quotes[i]
			}
		}
	}
	if tnx == nil || fvx == nil || tnx.MarketTime.Sub(fvx.MarketTime).Abs() > curveMaxSkew {
		return nil
	}
	asOf := tnx.MarketTime
	if fvx.MarketTime.After(asOf) {
		asOf = fvx.MarketTime
	}
	return &EditionCurve{
		Name:      "5s10s",
		Bps:       roundTo((tnx.Price-fvx.Price)*100, 1),
		ChangeBps: roundTo(changeBps(*tnx)-changeBps(*fvx), 1),
		AsOf:      formatISOSeconds(asOf),
	}
}

// Outcomes of a ProvenanceAttempt.
const (
	AttemptOK     = "ok"
	AttemptFailed = "failed"
)

// EditionProvenance records how an edition's narrative was written.
type EditionProvenance struct {
	// Attempts lists every writer tried, in order; the last is the one
	// that wrote the brief.
	Attempts []ProvenanceAttempt `json:"attempts"`
	// WebSearches is the web searches the winning attempt's model ran
	// (billed, or returned with results, whichever is higher), when its
	// provider reports a count.
	WebSearches *int `json:"webSearches,omitempty"`
	// DroppedItems counts, per language, the drafted items removed because
	// a figure was not in the data the model was given; only languages with
	// at least one are listed.
	DroppedItems map[string]int `json:"droppedItems,omitempty"`
	// UntranslatedItems counts the items dropped from both languages
	// because their pt-PT headline or summary was over its limit or its
	// numbers differed from the English.
	UntranslatedItems int `json:"untranslatedItems,omitempty"`
	// OmittedAnalysis counts the analysis fields (regime, read, watch
	// entries, whyItMatters) left out, by the English checks or by the
	// translation's.
	OmittedAnalysis int   `json:"omittedAnalysis,omitempty"`
	DurationMs      int64 `json:"durationMs"`
}

// ProvenanceAttempt is one writer's try.
type ProvenanceAttempt struct {
	// Model is the attempt's label. A write attempt carries ClaudeWebModel,
	// WebModel or "fallback-chain", as Quality.Model does for the winner. A
	// translate attempt carries its translator's label (e.g.
	// "claude-haiku-5-5", or the OpenRouter model without ":online", or
	// "fallback-chain"), which need not appear in Quality.Model.
	Model string `json:"model"`
	// Outcome is "ok" or "failed".
	Outcome string `json:"outcome"`
	// Error is a failure's class, never its message (see attemptErrorClass).
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"durationMs"`
	// Stage names the pass an attempt belongs to: "translate" for the pt-PT
	// translation. Omitted means the write pass.
	Stage string `json:"stage,omitempty"`
}

// EditionInstrument is one quote with its raw numbers and provenance.
type EditionInstrument struct {
	Symbol     string `json:"symbol"`
	Name       string `json:"name"`
	AssetClass string `json:"assetClass"`
	// Region is an ISO 3166 code, or "EU" for euro-area aggregates.
	Region string `json:"region"`
	// Group is the brief group the row is shown in (eu_close, us_close…);
	// nil for context instruments (rates, commodities, Asia).
	Group    *string `json:"group,omitempty"`
	Unit     string  `json:"unit"`
	Currency *string `json:"currency,omitempty"`
	// Precision is the number of decimals Last, PreviousClose and Change
	// are rounded to.
	Precision     int     `json:"precision"`
	Last          float64 `json:"last"`
	PreviousClose float64 `json:"previousClose"`
	Change        float64 `json:"change"`
	// ChangePct is the relative move, two decimals.
	ChangePct float64 `json:"changePct"`
	// ChangeBps is set for yields only: the move in basis points, one
	// decimal. A yield's ChangePct is a relative change and must never be
	// shown as its move.
	ChangeBps *float64 `json:"changeBps,omitempty"`
	AsOf      string   `json:"asOf"`
	Source    string   `json:"source"`
	// DayLow and DayHigh are the session's range, YearLow and YearHigh the
	// 52-week range, rounded to Precision. Each pair is kept only when both
	// ends are present, low <= high and Last lies inside. The day range is
	// also kept only for a quote from the edition's trading date, so a
	// context row still carrying the previous session (^TNX on an Open, or
	// on a US holiday) never shows that session's range.
	DayLow   *float64 `json:"dayLow,omitempty"`
	DayHigh  *float64 `json:"dayHigh,omitempty"`
	YearLow  *float64 `json:"yearLow,omitempty"`
	YearHigh *float64 `json:"yearHigh,omitempty"`
	// Volume is contracts traded, for futures and commodities only, from a
	// quote on the edition's trading date; nil otherwise or when the
	// provider reported none.
	Volume *int64 `json:"volume,omitempty"`
	// Session is the row's own market status on the trading date, "closed"
	// or "early_close"; nil on a regular day or when no calendar is sourced.
	Session *string `json:"session,omitempty"`
}

// EditionSeries is one instrument's intraday bars, oldest first. Points are
// [unix seconds, value] pairs to keep the payload small.
type EditionSeries struct {
	Symbol   string       `json:"symbol"`
	Interval string       `json:"interval"`
	Timezone string       `json:"timezone,omitempty"`
	Points   [][2]float64 `json:"points"`
	AsOf     string       `json:"asOf"`
	Source   string       `json:"source"`
}

// Reasons a requested quote or series is in EditionQuality.Missing.
const (
	ReasonUnavailable     = "unavailable"
	ReasonPreOpen         = "pre_open"
	ReasonPreviousSession = "previous_session"
	ReasonNoBars          = "no_bars"
	// ReasonHoliday: the instrument's own market is closed on the trading
	// date. It takes precedence over every other reason.
	ReasonHoliday = "holiday"
)

// EditionQuality says how complete the edition is, so readers can be told.
type EditionQuality struct {
	Degraded bool `json:"degraded"`
	// Model is the label of the attempt that wrote the narrative.
	Model string `json:"model"`
	// Missing lists the requested instruments and series that did not
	// arrive, as "quote:^NDX" or "series:^NDX".
	Missing []string `json:"missing"`
	// MissingReasons says why, keyed exactly like Missing: "unavailable",
	// "pre_open", "previous_session", "no_bars" or "holiday".
	MissingReasons map[string]string `json:"missingReasons,omitempty"`
}

// instrumentMeta classifies each catalog symbol.
type instrumentMeta struct {
	assetClass, region, unit string
	precision                int
	// exchangeTZ is the IANA zone of the instrument's session, set only for
	// the charted symbols.
	exchangeTZ string
	// closeHour and closeMinute are the regular close in exchangeTZ, set only
	// for the charted cash indices: their series end there when Yahoo does
	// not report the session's end.
	closeHour, closeMinute int
	// market is the key of the instrument's own session calendar in
	// sessions.go ("" when none is sourced).
	market string
	// contextMarket is the calendar that explains a futures contract's
	// underlying cash session (nyse for NQ=F and ES=F). Futures trade
	// through most cash holidays, so it is context, not their own session.
	contextMarket string
}

var instrumentMetas = map[string]instrumentMeta{
	"^GDAXI":    {AssetIndex, "DE", UnitPoints, 2, "Europe/Berlin", 17, 30, "xetra", ""},
	"^FCHI":     {AssetIndex, "FR", UnitPoints, 2, "", 0, 0, "euronext_paris", ""},
	"^STOXX50E": {AssetIndex, "EU", UnitPoints, 2, "", 0, 0, "", ""},
	"NQ=F":      {AssetFuture, "US", UnitPoints, 2, "America/New_York", 0, 0, "", "nyse"},
	"ES=F":      {AssetFuture, "US", UnitPoints, 2, "America/New_York", 0, 0, "", "nyse"},
	"^NDX":      {AssetIndex, "US", UnitPoints, 2, "America/New_York", 16, 0, "nyse", ""},
	"^GSPC":     {AssetIndex, "US", UnitPoints, 2, "America/New_York", 16, 0, "nyse", ""},
	"^DJI":      {AssetIndex, "US", UnitPoints, 2, "America/New_York", 16, 0, "nyse", ""},
	"^N225":     {AssetIndex, "JP", UnitPoints, 2, "", 0, 0, "jpx", ""},
	"^HSI":      {AssetIndex, "HK", UnitPoints, 2, "", 0, 0, "hkex", ""},
	"BZ=F":      {AssetCommodity, "", UnitUSDBbl, 2, "", 0, 0, "", ""},
	"^KS11":     {AssetIndex, "KR", UnitPoints, 2, "", 0, 0, "", ""},
	"000300.SS": {AssetIndex, "CN", UnitPoints, 2, "", 0, 0, "", ""},
	"^TWII":     {AssetIndex, "TW", UnitPoints, 2, "", 0, 0, "", ""},
	"^FVX":      {AssetRate, "US", UnitPercent, 3, "", 0, 0, "sifma", ""},
	"DX-Y.NYB":  {AssetFX, "US", UnitPoints, 2, "", 0, 0, "", ""},
	"EURUSD=X":  {AssetFX, "", UnitFX, 4, "", 0, 0, "", ""},
	"USDJPY=X":  {AssetFX, "", UnitFX, 3, "", 0, 0, "", ""},
	"CL=F":      {AssetCommodity, "", UnitUSDBbl, 2, "", 0, 0, "", ""},
	"GC=F":      {AssetCommodity, "", UnitUSDOz, 2, "", 0, 0, "", ""},
	"HG=F":      {AssetCommodity, "", UnitUSDLb, 4, "", 0, 0, "", ""},
	"^VIX":      {AssetVolatility, "US", UnitPoints, 2, "", 0, 0, "", ""},
	"BTC-USD":   {AssetCrypto, "", UnitUSD, 0, "", 0, 0, "", ""},
	// ^TNX's price is the yield in percent (4.91 means 4.91%).
	"^TNX": {AssetRate, "US", UnitPercent, 3, "", 0, 0, "sifma", ""},
}

// futuresReopen is the hour (New York) CME equity futures reopen each day.
const futuresReopen = 18

// maxSeriesGap is how far the last intraday bar may trail the series' end
// (the quote, or a cash index's session close) before the series is
// dropped: a chart that stops hours short of the scorecard would end
// somewhere the scorecard does not.
const maxSeriesGap = 30 * time.Minute

// seriesWindowStart is where a symbol's chart begins for a brief made at
// `at`: a future's session opens at the latest 18:00 New York strictly
// before `at`, a cash index's at midnight of `at`'s date in its own zone.
// False for a symbol that is not charted.
func seriesWindowStart(symbol string, at time.Time) (time.Time, bool) {
	meta := instrumentMetas[symbol]
	if meta.exchangeTZ == "" {
		return time.Time{}, false
	}
	loc, err := time.LoadLocation(meta.exchangeTZ)
	if err != nil {
		return time.Time{}, false
	}
	local := at.In(loc)
	y, m, d := local.Date()
	if meta.assetClass != AssetFuture {
		return time.Date(y, m, d, 0, 0, 0, 0, loc), true
	}
	start := time.Date(y, m, d, futuresReopen, 0, 0, 0, loc)
	if !start.Before(at) {
		start = time.Date(y, m, d-1, futuresReopen, 0, 0, 0, loc)
	}
	return start, true
}

// seriesSessionEnd is where a cash index's chart ends at the latest. On a day
// the calendar has a verified early-close time for (the first bar's
// exchange-local date), it is that time, or Yahoo's reported end of the
// regular session when that is earlier: a reported end can never outlast the
// exchange's own published close. Otherwise it is the reported end, and
// failing that the static close on that date. A reported end counts when it
// is set, after the first bar and not after `at`. False for a future, whose
// chart ends at its quote, and for a symbol that is not charted.
func seriesSessionEnd(symbol string, reported, firstBar, at time.Time) (time.Time, bool) {
	meta := instrumentMetas[symbol]
	if meta.assetClass != AssetIndex || meta.exchangeTZ == "" {
		return time.Time{}, false
	}
	loc, err := time.LoadLocation(meta.exchangeTZ)
	if err != nil {
		return time.Time{}, false
	}
	validReported := !reported.IsZero() && reported.After(firstBar) && !reported.After(at)
	local := firstBar.In(loc)
	if ms, ok, _ := sessionOn(marketOf(symbol), local.Format(time.DateOnly)); ok && ms.CloseAt != nil {
		if closeAt, err := time.Parse(time.RFC3339, *ms.CloseAt); err == nil {
			if validReported && reported.Before(closeAt) {
				return reported, true
			}
			return closeAt, true
		}
	}
	if validReported {
		return reported, true
	}
	y, m, d := local.Date()
	return time.Date(y, m, d, meta.closeHour, meta.closeMinute, 0, 0, loc), true
}

// sessionsFor lists, sorted by market, the non-regular sessions on day of the
// markets the slot's instruments belong to: their own market and their
// contextMarket. nil on a regular day.
func sessionsFor(slot, day string) []MarketSession {
	seen := map[string]bool{}
	var out []MarketSession
	for _, in := range catalogInstruments(slot) {
		meta := instrumentMetas[in.Symbol]
		for _, market := range []string{meta.market, meta.contextMarket} {
			if market == "" || seen[market] {
				continue
			}
			seen[market] = true
			if s, ok, _ := sessionOn(market, day); ok {
				out = append(out, s)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Market < out[j].Market })
	return out
}

// seriesSymbols are the instruments charted intraday, lead index first.
func seriesSymbols(slot string) []string {
	if slot == SlotMorning {
		return []string{"NQ=F", "ES=F", "^GDAXI"}
	}
	return []string{"^NDX", "^GSPC", "^DJI"}
}

// editionKind maps a slot to its publication name.
func editionKind(slot string) string {
	if slot == SlotMorning {
		return EditionKindOpen
	}
	return EditionKindClose
}

// EditionID is the deterministic edition identifier, "MI-2026-11-20-C".
func EditionID(tradingDate, slot string) string {
	suffix := "C"
	if slot == SlotMorning {
		suffix = "O"
	}
	return "MI-" + tradingDate + "-" + suffix
}

// roundTo rounds half away from zero to the given decimals.
func roundTo(v float64, decimals int) float64 {
	scale := math.Pow(10, float64(decimals))
	return math.Round(v*scale) / scale
}

// isYield is true for the instruments whose move is quoted in basis points.
func isYield(symbol string) bool { return instrumentMetas[symbol].assetClass == AssetRate }

// changeBps is a yield's move in basis points, one decimal.
func changeBps(q yahoochart.Quote) float64 { return roundTo((q.Price-q.PreviousClose)*100, 1) }

// curveFor is curveFrom, withheld while the US bond market is closed: both
// yields are then the previous session's, and a curve would read as today's.
func curveFor(quotes []yahoochart.Quote, sessions []MarketSession) *EditionCurve {
	for _, s := range sessions {
		if s.Market == "sifma" && s.Status == SessionClosed {
			return nil
		}
	}
	return curveFrom(quotes)
}

// buildEdition assembles the edition from the quotes the brief was written
// from (dropped says why a quote was left out) and the intraday series that arrived. Revision is set when saving.
func buildEdition(due Due, quotes []yahoochart.Quote, dropped map[string]string, series map[string]*yahoochart.Intraday, sessions []MarketSession, model string, degraded bool, prov *EditionProvenance, catalysts []EditionCatalyst, at time.Time) Edition {
	groupOf := map[string]string{}
	for _, g := range catalogGroups(due.Slot) {
		for _, in := range g.instruments {
			groupOf[in.Symbol] = g.id
		}
	}
	closed := map[string]bool{}
	sessionStatus := map[string]string{}
	for _, s := range sessions {
		sessionStatus[s.Market] = s.Status
		if s.Status == SessionClosed {
			closed[s.Market] = true
		}
	}
	// reasonFor says why symbol's row is missing: its own market being shut
	// beats every other cause.
	reasonFor := func(symbol, otherwise string) string {
		if closed[marketOf(symbol)] {
			return ReasonHoliday
		}
		return otherwise
	}
	bySymbol := map[string]yahoochart.Quote{}
	for _, q := range quotes {
		if _, ok := bySymbol[q.Symbol]; !ok {
			bySymbol[q.Symbol] = q
		}
	}
	e := Edition{
		SchemaVersion: EditionSchemaVersion,
		ID:            EditionID(due.TradingDate, due.Slot),
		Kind:          editionKind(due.Slot),
		Status:        "published",
		PublishedAt:   formatISOSeconds(at),
		Timezone:      editionTimezone,
		Instruments:   []EditionInstrument{},
		Series:        []EditionSeries{},
		Quality:       EditionQuality{Degraded: degraded, Model: model, Missing: []string{}},
		Provenance:    prov,
		Curve:         curveFor(quotes, sessions),
		Catalysts:     catalysts,
	}
	if len(sessions) > 0 {
		e.MarketSessions = sessions
	}
	var asOf time.Time
	for _, in := range catalogInstruments(due.Slot) {
		q, ok := bySymbol[in.Symbol]
		if !ok {
			reason := dropped[in.Symbol]
			if reason == "" {
				reason = ReasonUnavailable
			}
			e.missing("quote:"+in.Symbol, reasonFor(in.Symbol, reason))
			continue
		}
		meta := instrumentMetas[in.Symbol]
		row := EditionInstrument{
			Symbol: in.Symbol, Name: in.Name,
			AssetClass: meta.assetClass, Region: meta.region, Unit: meta.unit,
			Currency:      q.Currency,
			Precision:     meta.precision,
			Last:          roundTo(q.Price, meta.precision),
			PreviousClose: roundTo(q.PreviousClose, meta.precision),
			Change:        roundTo(q.Price-q.PreviousClose, meta.precision),
			ChangePct:     round2(q.ChangePercent()),
			AsOf:          formatISOSeconds(q.MarketTime),
			Source:        "yahoo",
		}
		if g, ok := groupOf[in.Symbol]; ok {
			row.Group = &g
			if q.MarketTime.After(asOf) {
				asOf = q.MarketTime
			}
		}
		if isYield(in.Symbol) {
			bps := changeBps(q)
			row.ChangeBps = &bps
		}
		// The day fields belong to the quote's session: shown only when that
		// is the edition's trading date. The 52-week range is not
		// session-bound.
		if quoteInSession(q, due.TradingDate) {
			row.DayLow, row.DayHigh = consistentRange(q.DayLow, q.DayHigh, q.Price, meta.precision)
			if meta.assetClass == AssetFuture || meta.assetClass == AssetCommodity {
				row.Volume = q.Volume
			}
		}
		row.YearLow, row.YearHigh = consistentRange(q.YearLow, q.YearHigh, q.Price, meta.precision)
		if status, ok := sessionStatus[marketOf(in.Symbol)]; ok {
			row.Session = &status
		}
		e.Instruments = append(e.Instruments, row)
	}
	if !asOf.IsZero() {
		s := formatISOSeconds(asOf)
		e.MarketDataAsOf = &s
	}
	for _, symbol := range seriesSymbols(due.Slot) {
		d := series[symbol]
		if d == nil || len(d.Points) == 0 {
			e.missing("series:"+symbol, reasonFor(symbol, ReasonNoBars))
			continue
		}
		precision := instrumentMetas[symbol].precision
		points := make([][2]float64, 0, len(d.Points))
		for _, p := range d.Points {
			points = append(points, [2]float64{float64(p.Time.Unix()), roundTo(p.Value, precision)})
		}
		e.Series = append(e.Series, EditionSeries{
			Symbol: symbol, Interval: d.Interval, Timezone: d.Timezone,
			Points: points, AsOf: formatISOSeconds(d.Last().Time), Source: "yahoo",
		})
	}
	return e
}

// quoteInSession reports whether q was last traded on the trading date, the
// condition under which its day fields are shown or quoted.
func quoteInSession(q yahoochart.Quote, tradingDate string) bool {
	return LocalDate(q.MarketTime) == tradingDate
}

// consistentRange rounds a low/high pair to precision, or returns nils unless
// both ends are present, positive, low <= high and last lies inside.
func consistentRange(low, high *float64, last float64, precision int) (*float64, *float64) {
	if low == nil || high == nil || !finitePositiveF(*low) || !finitePositiveF(*high) || *low > *high || last < *low || last > *high {
		return nil, nil
	}
	l, h := roundTo(*low, precision), roundTo(*high, precision)
	return &l, &h
}

func finitePositiveF(v float64) bool { return !math.IsInf(v, 0) && !math.IsNaN(v) && v > 0 }

// missing records one instrument or series that did not arrive, with why.
func (e *Edition) missing(key, reason string) {
	e.Quality.Missing = append(e.Quality.Missing, key)
	if e.Quality.MissingReasons == nil {
		e.Quality.MissingReasons = map[string]string{}
	}
	e.Quality.MissingReasons[key] = reason
}

// editionJSON is the stored form of an edition; nil stays SQL NULL.
func editionJSON(e *Edition) (json.RawMessage, error) {
	if e == nil {
		return nil, nil
	}
	return json.Marshal(e)
}

// decodeEdition reads a stored edition; nil for a legacy row (SQL NULL) or
// one that no longer decodes, which renders as a legacy brief.
func decodeEdition(raw json.RawMessage) *Edition {
	if len(raw) == 0 || isNull(raw) {
		return nil
	}
	var e Edition
	if err := json.Unmarshal(raw, &e); err != nil || e.ID == "" {
		return nil
	}
	return &e
}

// contentHash fingerprints what a slot publishes: every language payload
// plus the edition. Exports key their caches on it.
func contentHash(payloads []string, edition json.RawMessage) string {
	h := sha256.New()
	h.Write([]byte(strings.Join(payloads, "\x00")))
	h.Write([]byte{0})
	h.Write(edition)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// EditionMovers is the US large caps that led and lagged the session.
type EditionMovers struct {
	Universe string         `json:"universe"` // "us_large_cap"
	AsOf     string         `json:"asOf"`     // newest mover timestamp
	Gainers  []EditionMover `json:"gainers"`
	Losers   []EditionMover `json:"losers"`
}

// EditionMover is one row of EditionMovers.
type EditionMover struct {
	Symbol       string  `json:"symbol"`
	Name         string  `json:"name"`
	Price        float64 `json:"price"`
	ChangePct    float64 `json:"changePct"`
	CatalystItem *int    `json:"catalystItem,omitempty"`
}
