package marketbrief

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/platform/ai"
)

// BuildDoc turns a stored brief and its language-neutral edition into the
// strings every export layout draws. It ports editionPageVM
// (norviq-web-v2, brief/edition/map.ts) so the exports and the web page say
// the same thing. Change one, change the other. e may be nil (a legacy
// brief): the blocks that need numbers are then left out, never invented.
//
// Every text field passes through drawable: model-written text can carry
// emoji, which fpdf cannot embed and no export face draws. The web page
// still shows them.
func BuildDoc(r Response, e *Edition, baseURL string) export.Doc {
	lang := r.Language
	if lang != LanguagePtPT {
		lang = LanguageEn
	}
	if e != nil && e.ID == "" {
		e = nil // an edition without an id is not one, as on the web
	}
	slot := SlotEvening
	if r.Slot != nil {
		slot = *r.Slot
	}
	date := ""
	if r.TradingDate != nil {
		date = *r.TradingDate
	}
	open := slot == SlotMorning
	str := docStringsFor(lang)

	editionName := str.theClose
	if open {
		editionName = str.theOpen
	}
	id := EditionID(date, slot)
	revision := 0
	dataAsOf := ""
	if e != nil {
		id, revision = e.ID, e.Revision
		if e.MarketDataAsOf != nil {
			dataAsOf = lisbonClock(*e.MarketDataAsOf)
		}
	}
	published := ""
	if r.GeneratedAt != nil {
		published = lisbonClock(*r.GeneratedAt)
	}

	headline := drawable(Headline(r, e))
	if headline == "" {
		headline = editionName
	}
	// The dek is chosen on the stored greeting, as the web page chooses it,
	// and only then made drawable.
	dek := ""
	if g := derefString(r.Greeting); utf8.RuneCountInString(g) >= 40 && strings.ContainsAny(g[len(g)-1:], ".!?") {
		dek = drawable(g)
	}

	want := KindStory
	if open {
		want = KindHighlight
	}
	narrative := rankedItems(r.Items, want)
	doc := export.Doc{
		Lang:        lang,
		EditionName: editionName,
		EditionID:   id,
		DateLong:    formatLongDate(date, lang),
		Headline:    headline,
		Dek:         dek,
		Revision:    revision,
		Published:   published,
		DataAsOf:    dataAsOf,
		Cards:       docCards(r, e, lang, str),
		Sources:     docSources(r.Items),
		Provenance:  drawable(provenance(str, published, id, revision)),
		URL:         docURL(baseURL, date, slot, lang),
		Degraded:    r.Degraded,
	}
	if e != nil {
		doc.SourceList = docSourceList(e, r.Items, lang)
		doc.Chart = docChart(e, open, lang, str)
		doc.CrossAsset = docCrossAsset(e, lang, str)
		doc.MarketNotes = docMarketNotes(e, str)
		doc.Sessions = docSessions(e, str)
		doc.Missing = docMissing(e, str)
		doc.Written = docWritten(e.Provenance, lang, str)
	}
	if open {
		doc.Earnings = rankedItems(r.Items, KindEarnings)
	}
	if r.Narrative != nil {
		// The structured narrative replaces the lead story and the stories.
		doc.Narrative = docNarrative(r.Narrative, lang)
		if e != nil {
			doc.Catalysts = docCatalysts(e.Catalysts, lang)
			doc.Movers = docMovers(e, r.Narrative, r.Items, lang)
			if doc.Movers != nil {
				// The movers are Yahoo figures for a fixed large-cap list; say so.
				doc.MarketNotes = append(doc.MarketNotes, str.moversNote)
			}
		}
	} else if len(narrative) > 0 {
		lead := narrative[0]
		doc.Lead = &lead
		doc.Stories = narrative[1:]
	}
	return doc
}

// docNarrative maps the narrative to the report's. Earnings items are left
// out: the open edition's earnings section draws them, from Response.Items.
func docNarrative(n *Narrative, lang string) *export.DocNarrative {
	out := &export.DocNarrative{
		Regime: drawable(derefString(n.Regime)),
		Read:   drawable(derefString(n.Read)),
	}
	for _, w := range n.Watch {
		if w = drawable(w); w != "" {
			out.Watch = append(out.Watch, w)
		}
	}
	for _, it := range n.Items {
		if it.Kind == KindEarnings {
			continue
		}
		tickers := make([]string, len(it.Tickers))
		for i, t := range it.Tickers {
			tickers[i] = drawable(t)
		}
		out.Items = append(out.Items, export.DocNarrativeItem{
			Category: export.CategoryLabel(lang, it.Category),
			Headline: drawable(it.Headline),
			Summary:  drawable(it.Summary),
			Why:      drawable(derefString(it.WhyItMatters)),
			Kind:     it.Kind,
			Tickers:  tickers,
			// The same host the legacy stories show.
			SourceHost: sourceHost(it.SourceURL),
		})
	}
	return out
}

// zoneNames replace a zone abbreviation that would mislead: China's "CST"
// is also US Central's.
var zoneNames = map[string][2]string{"Asia/Shanghai": {"Beijing", "Pequim"}}

// docCatalysts formats the edition's catalysts for the report. A timed
// release shows its own zone's clock and abbreviation ("14:15 CET"), or the
// city for a zone in zoneNames ("09:30 Beijing"); an earnings row shows its
// session, and any other untimed release says so. Each row carries its
// short date.
func docCatalysts(cs []EditionCatalyst, lang string) []export.DocCatalyst {
	var out []export.DocCatalyst
	for _, c := range cs {
		row := export.DocCatalyst{Title: drawable(catalystTitle(c.Key, c.Symbol, lang)), Date: shortDate(c.Date, lang)}
		switch {
		case c.Time != "":
			row.Time = c.Time
			if loc, err := time.LoadLocation(c.Timezone); err == nil {
				if when, err := time.ParseInLocation("2006-01-02 15:04", c.Date+" "+c.Time, loc); err == nil {
					row.Time = when.Format("15:04 MST")
					if names, ok := zoneNames[c.Timezone]; ok {
						city := names[0]
						if lang == LanguagePtPT {
							city = names[1]
						}
						row.Time = when.Format("15:04") + " " + city
					}
				}
			}
		case c.Session != "":
			row.Note = export.SessionNote(lang, c.Session)
		default:
			row.Note = export.SessionNote(lang, "untimed")
		}
		out = append(out, row)
	}
	return out
}

type docStrings struct {
	theOpen, theClose, rates, commodities, asia, intradayChart, quote string
	movers, moversNote                                                string
	currencies, volatility, crypto                                    string
	spread, bitcoinNote                                               string
	marketData, published, lisbon                                     string
	closed, shortened, closesAt                                       string // closesAt has a %s for the time
	holidayName                                                       bool   // closed lines name the holiday (English only)
	markets                                                           map[string]string
	names                                                             map[string]string

	// A card's ranges line and its session tag.
	day, week52, volume string
	tagClosed, tagShort string
	written             writtenStrings
}

// writtenStrings word how an edition was written (docWritten). Each has a
// %s for the model or the class, or a %d for the count; a count of one
// takes the singular.
type writtenStrings struct {
	writtenBy           string // model, then the whole edition's seconds
	searches, search    string
	dropped, droppedOne string
	earlier             string // model, class label
	backupModel         string
	classes             map[string]string
	otherClass          string
}

var writtenEN = writtenStrings{
	writtenBy: "Written by %s · generated in %d s",
	searches:  "%d web searches", search: "%d web search",
	dropped: "%d sentences removed by the number check", droppedOne: "%d sentence removed by the number check",
	earlier:     "Earlier attempt %s: %s",
	backupModel: "backup model",
	classes: map[string]string{
		"429_rate_limited":     "rate limited",
		"provider_unavailable": "provider unavailable",
		"timeout":              "timed out",
		"200_no_usable_output": "unusable reply",
		"unparseable_draft":    "unusable reply",
		"too_few_items":        "unusable reply",
	},
	otherClass: "error",
}

var writtenPT = writtenStrings{
	writtenBy: "Escrito por %s · gerado em %d s",
	searches:  "%d pesquisas na web", search: "%d pesquisa na web",
	dropped: "%d frases removidas pela verificação de números", droppedOne: "%d frase removida pela verificação de números",
	earlier:     "Tentativa anterior %s: %s",
	backupModel: "modelo de reserva",
	classes: map[string]string{
		"429_rate_limited":     "limite de pedidos",
		"provider_unavailable": "fornecedor indisponível",
		"timeout":              "tempo esgotado",
		"200_no_usable_output": "resposta inutilizável",
		"unparseable_draft":    "resposta inutilizável",
		"too_few_items":        "resposta inutilizável",
	},
	otherClass: "erro",
}

var docMarketsEN = map[string]string{
	"nyse": "US stocks", "sifma": "US bonds", "xetra": "Xetra",
	"euronext_paris": "Euronext Paris", "jpx": "Tokyo", "hkex": "Hong Kong",
}

var docMarketsPT = map[string]string{
	"nyse": "Ações dos EUA", "sifma": "Obrigações dos EUA", "xetra": "Xetra",
	"euronext_paris": "Euronext Paris", "jpx": "Tóquio", "hkex": "Hong Kong",
}

var docNamesEN = map[string]string{
	"^GDAXI":    "DAX",
	"^FCHI":     "CAC 40",
	"^STOXX50E": "Euro Stoxx 50",
	"NQ=F":      "Nasdaq 100 futures",
	"ES=F":      "S&P 500 futures",
	"^NDX":      "Nasdaq 100",
	"^GSPC":     "S&P 500",
	"^DJI":      "Dow Jones",
	"^N225":     "Nikkei 225",
	"^HSI":      "Hang Seng",
	"BZ=F":      "Brent crude",
	"^TNX":      "US 10-year Treasury yield",
}

var docNamesPT = func() map[string]string {
	m := map[string]string{}
	for k, v := range docNamesEN {
		m[k] = v
	}
	m["NQ=F"] = "Futuros do Nasdaq 100"
	m["ES=F"] = "Futuros do S&P 500"
	m["BZ=F"] = "Petróleo Brent"
	m["^TNX"] = "Yield do Tesouro dos EUA a 10 anos"
	m["^FVX"] = "Yield do Tesouro dos EUA a 5 anos"
	m["DX-Y.NYB"] = "Índice do dólar"
	m["CL=F"] = "Crude WTI"
	m["GC=F"] = "Ouro"
	m["HG=F"] = "Cobre"
	return m
}()

func docStringsFor(lang string) docStrings {
	if lang == LanguagePtPT {
		return docStrings{
			theOpen: "A Abertura", theClose: "O Fecho",
			rates: "Taxas de juro", commodities: "Matérias-primas", asia: "Ásia",
			currencies: "Câmbio", volatility: "Volatilidade", crypto: "Cripto",
			spread: "Spread 5s10s dos EUA", bitcoinNote: "A variação da Bitcoin é desde as 00:00 UTC.",
			intradayChart: "gráfico intradiário", quote: "cotação",
			movers:     "Maiores variações (grandes empresas)",
			moversNote: "Maiores variações: 150 maiores empresas dos EUA no S&P 500, preços Yahoo Finance.",
			marketData: "Dados de mercado", published: "Publicado", lisbon: "Lisboa",
			closed: "encerrado (feriado)", shortened: "sessão reduzida", closesAt: "fecha às %s",
			markets: docMarketsPT, names: docNamesPT,
			day: "Dia", week52: "52 sem.", volume: "Vol.",
			tagClosed: "Encerrado", tagShort: "Sessão reduzida",
			written: writtenPT,
		}
	}
	return docStrings{
		theOpen: "The Open", theClose: "The Close",
		rates: "Rates", commodities: "Commodities", asia: "Asia",
		currencies: "Currencies", volatility: "Volatility", crypto: "Crypto",
		spread: "US 5s10s spread", bitcoinNote: "Bitcoin's move is from 00:00 UTC.",
		intradayChart: "intraday chart", quote: "quote",
		movers:     "Large-cap movers",
		moversNote: "Large-cap movers: the 150 largest US companies in the S&P 500, Yahoo Finance prices.",
		marketData: "Market data", published: "Published", lisbon: "Lisbon",
		closed: "closed", holidayName: true, shortened: "shortened session", closesAt: "closes %s",
		markets: docMarketsEN, names: docNamesEN,
		day: "Day", week52: "52w", volume: "Vol",
		tagClosed: "Closed", tagShort: "Shortened session",
		written: writtenEN,
	}
}

func (s docStrings) name(symbol, fallback string) string {
	if n, ok := s.names[symbol]; ok {
		return n
	}
	return fallback
}

// drawable is s with only the runes every export face draws (see
// export.HasGlyph): anything above U+FFFF, such as emoji and flags, and
// anything Brygada or Geist lacks is dropped, and whitespace no face has
// becomes a space. Runs of spaces this leaves collapse to one, and the ends
// are trimmed.
func drawable(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false // a space is owed before the next drawn rune
	for _, r := range s {
		// Hyphen variants map to '-' first: dropping them can lose a minus sign.
		switch r {
		case '‐', '‑', '‒':
			r = '-'
		}
		switch {
		case r == ' ' || (unicode.IsSpace(r) && !export.HasGlyph(r)):
			space = true
		case export.HasGlyph(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	return b.String()
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// provenance is the one-line credit under every export.
func provenance(s docStrings, published, id string, revision int) string {
	parts := []string{s.marketData + ": Yahoo Finance"}
	if published != "" {
		parts = append(parts, s.published+" "+published+" "+s.lisbon)
	}
	ref := id
	if revision > 0 {
		ref += " r" + strconv.Itoa(revision)
	}
	return strings.Join(append(parts, ref), " · ")
}

func docURL(baseURL, date, slot, lang string) string {
	u := strings.TrimRight(baseURL, "/") + "/brief/" + date + "/" + slot
	if lang == LanguagePtPT {
		u += "?lang=pt-PT"
	}
	return u
}

// lisbonClock is "22:33" in Lisbon time, or "" for an unreadable timestamp.
func lisbonClock(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return ""
	}
	return t.In(lisbon).Format("15:04")
}

var monthsEN = [12]string{
	"January", "February", "March", "April", "May", "June",
	"July", "August", "September", "October", "November", "December",
}

var monthsPT = [12]string{
	"janeiro", "fevereiro", "março", "abril", "maio", "junho",
	"julho", "agosto", "setembro", "outubro", "novembro", "dezembro",
}

var (
	weekdaysEN    = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	weekdaysPT    = [7]string{"dom.", "seg.", "ter.", "qua.", "qui.", "sex.", "sáb."}
	shortMonthsPT = [12]string{"jan.", "fev.", "mar.", "abr.", "mai.", "jun.", "jul.", "ago.", "set.", "out.", "nov.", "dez."}
)

// shortDate is "Mon 23 Nov" / "seg., 23 nov.", from tables like
// formatLongDate; "" for an unreadable date.
func shortDate(iso, lang string) string {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return ""
	}
	day := strconv.Itoa(t.Day())
	if lang == LanguagePtPT {
		return weekdaysPT[t.Weekday()] + ", " + day + " " + shortMonthsPT[t.Month()-1]
	}
	return weekdaysEN[t.Weekday()] + " " + day + " " + monthsEN[t.Month()-1][:3]
}

// LongDate is formatLongDate for other features' images.
func LongDate(iso, lang string) string { return formatLongDate(iso, lang) }

// formatLongDate is "20 November 2026" / "20 de novembro de 2026", from
// tables: the exports must not depend on locale data. An unreadable date is
// returned as it came.
func formatLongDate(iso, lang string) string {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return iso
	}
	day, year := strconv.Itoa(t.Day()), strconv.Itoa(t.Year())
	if lang == LanguagePtPT {
		return day + " de " + monthsPT[t.Month()-1] + " de " + year
	}
	return day + " " + monthsEN[t.Month()-1] + " " + year
}

// dirOf is the direction of a value as shown at decimals: -0.001 at two
// decimals is flat.
func dirOf(v float64, decimals int) string {
	scale := math.Pow10(decimals)
	shown := math.Round(v*scale) / scale
	switch {
	case shown > 0:
		return DirectionUp
	case shown < 0:
		return DirectionDown
	}
	return DirectionFlat
}

// formatPrecise is a level at the instrument's precision (at most three
// decimals), with a true minus for a negative value.
func formatPrecise(v float64, precision int, lang string) string {
	decimals := min(precision, 3)
	s := formatNumber(math.Abs(v), decimals, lang)
	if dirOf(v, decimals) == DirectionDown {
		return minus + s
	}
	return s
}

// formatSigned is "+0.43" / "−1,490.32": a sign on every non-zero value.
func formatSigned(v float64, decimals int, lang string) string {
	body := formatNumber(math.Abs(v), decimals, lang)
	switch dirOf(v, decimals) {
	case DirectionUp:
		return "+" + body
	case DirectionDown:
		return minus + body
	}
	return body
}

// formatSignedPercent is "+0.48%" / "−5,62%".
func formatSignedPercent(v float64, lang string) string {
	return formatSigned(v, 2, lang) + "%"
}

// formatBps is a yield's move: "−13.9 bp" / "−13,9 p.b.".
func formatBps(v float64, lang string) string {
	return formatSigned(v, 1, lang) + bpsUnit(lang)
}

func bpsUnit(lang string) string {
	if lang == LanguagePtPT {
		return " p.b."
	}
	return " bp"
}

// shortSymbol is the ticker for the card meta line ("NDX").
func shortSymbol(symbol string) string {
	return strings.TrimSuffix(strings.TrimPrefix(symbol, "^"), "=F")
}

// docCards lists the lead group first, then the rest in stored order.
func docCards(r Response, e *Edition, lang string, str docStrings) []export.Card {
	groups := append([]QuoteGroup(nil), r.Groups...)
	order := []string{"us_close", "eu_close"}
	if r.Slot != nil && *r.Slot == SlotMorning {
		order = []string{"eu_open", "us_futures"}
	}
	rank := func(id string) int {
		for i, o := range order {
			if o == id {
				return i
			}
		}
		return len(order)
	}
	sort.SliceStable(groups, func(i, j int) bool { return rank(groups[i].ID) < rank(groups[j].ID) })

	instruments := map[string]EditionInstrument{}
	series := map[string]EditionSeries{}
	if e != nil {
		for i := range e.Instruments {
			instruments[e.Instruments[i].Symbol] = e.Instruments[i]
		}
		for _, s := range e.Series {
			series[s.Symbol] = s
		}
	}
	cards := []export.Card{}
	for _, g := range groups {
		for _, row := range g.Rows {
			in, ok := instruments[row.Symbol]
			if !ok {
				changePct := row.ChangePercent
				if pct, ok := legacyPct(row.ChangePercent, row.Direction); ok {
					changePct = formatSignedPercent(pct, lang)
				}
				cards = append(cards, export.Card{
					Name: drawable(row.Name), Meta: drawable(shortSymbol(row.Symbol)),
					Level: row.Level, ChangePct: changePct, Dir: row.Direction,
				})
				continue
			}
			card := export.Card{
				Name:      drawable(firstNonEmpty(row.Name, in.Name)),
				Meta:      drawable(strings.Join(nonEmpty(shortSymbol(in.Symbol), in.Region), " · ")),
				Level:     formatPrecise(in.Last, in.Precision, lang),
				Change:    formatSigned(in.Change, min(in.Precision, 2), lang),
				ChangePct: formatSignedPercent(in.ChangePct, lang),
				Dir:       dirOf(in.ChangePct, 2),
				PrevClose: in.PreviousClose,
				Ranges:    drawable(cardRanges(&in, lang, str)),
				Session:   drawable(cardSession(in.Session, str)),
			}
			if s, ok := series[in.Symbol]; ok && len(s.Points) >= 2 {
				for _, p := range s.Points {
					card.Spark = append(card.Spark, p[1])
				}
			}
			cards = append(cards, card)
		}
	}
	return cards
}

// cardRanges is "Day 8,093.24–8,144.54 · 52w 7,120.10–8,755.03 · Vol 8,281"
// at the instrument's precision, each part only when its numbers are there:
// "" when none is.
func cardRanges(in *EditionInstrument, lang string, str docStrings) string {
	var parts []string
	pair := func(label string, lo, hi *float64) {
		if lo != nil && hi != nil {
			parts = append(parts, label+" "+formatPrecise(*lo, in.Precision, lang)+"–"+formatPrecise(*hi, in.Precision, lang))
		}
	}
	pair(str.day, in.DayLow, in.DayHigh)
	pair(str.week52, in.YearLow, in.YearHigh)
	if in.Volume != nil {
		parts = append(parts, str.volume+" "+formatNumber(float64(*in.Volume), 0, lang))
	}
	return strings.Join(parts, " · ")
}

// cardSession tags a row whose own market is closed or shortened today.
func cardSession(session *string, str docStrings) string {
	switch derefString(session) {
	case SessionClosed:
		return str.tagClosed
	case SessionEarlyClose:
		return str.tagShort
	}
	return ""
}

// docWritten says how the narrative was written: the writer (the last
// attempt that succeeded) and, as a separate clause, the edition's whole
// generation time, never credited to the writer alone; then its web
// searches when the provider counted them, the sentences the number check
// removed from this language, then each attempt that failed before it. nil
// without a provenance or a writer.
func docWritten(p *EditionProvenance, lang string, str docStrings) []string {
	if p == nil {
		return nil
	}
	w := str.written
	writer := -1
	for i, a := range p.Attempts {
		if a.Outcome == AttemptOK {
			writer = i
		}
	}
	if writer < 0 {
		return nil
	}
	model := func(label string) string {
		if label == fallbackModelLabel {
			return w.backupModel
		}
		// The web-search switches are how the model was called, not its
		// name: Claude's "+web_search" and OpenRouter's ":online".
		return strings.TrimSuffix(strings.TrimSuffix(label, "+"+ai.WebSearchToolName), ":online")
	}
	count := func(n int, many, one string) string {
		if n == 1 {
			return fmt.Sprintf(one, n)
		}
		return fmt.Sprintf(many, n)
	}
	seconds := max((p.DurationMs+500)/1000, 1)
	out := []string{fmt.Sprintf(w.writtenBy, model(p.Attempts[writer].Model), seconds)}
	if p.WebSearches != nil {
		out = append(out, count(*p.WebSearches, w.searches, w.search))
	}
	if n := p.DroppedItems[lang]; n > 0 {
		out = append(out, count(n, w.dropped, w.droppedOne))
	}
	for _, a := range p.Attempts[:writer] {
		if a.Outcome != AttemptFailed {
			continue
		}
		label, ok := w.classes[a.Error]
		if !ok {
			label = w.otherClass
		}
		out = append(out, fmt.Sprintf(w.earlier, model(a.Model), label))
	}
	for i := range out {
		out[i] = drawable(out[i])
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// docChart is every series as percent from the previous close. The Open
// charts only the futures: at 08:25 Lisbon Europe has traded for minutes, a
// sliver beside a night of futures.
func docChart(e *Edition, open bool, lang string, str docStrings) *export.ChartData {
	bySymbol := map[string]EditionInstrument{}
	for i := range e.Instruments {
		bySymbol[e.Instruments[i].Symbol] = e.Instruments[i]
	}
	var out []export.ChartSeries
	var t0, t1 int64
	seen := false
	for _, s := range e.Series {
		in, ok := bySymbol[s.Symbol]
		if !ok || !(in.PreviousClose > 0) || len(s.Points) < 2 {
			continue
		}
		if open && in.AssetClass != AssetFuture {
			continue
		}
		pts := make([][2]float64, len(s.Points))
		for i, p := range s.Points {
			pts[i] = [2]float64{p[0], (p[1]/in.PreviousClose - 1) * 100}
			ts := int64(p[0])
			if !seen || ts < t0 {
				t0 = ts
			}
			if !seen || ts > t1 {
				t1 = ts
			}
			seen = true
		}
		out = append(out, export.ChartSeries{
			Name:   drawable(str.name(s.Symbol, in.Name)),
			Points: pts,
			Last:   formatSignedPercent(pts[len(pts)-1][1], lang),
		})
	}
	if len(out) == 0 {
		return nil
	}
	tz := "America/New_York"
	if len(e.Series) > 0 && e.Series[0].Timezone != "" {
		tz = e.Series[0].Timezone
	}
	return &export.ChartData{Series: out, T0: t0, T1: t1, TZ: tz}
}

// docCrossAsset is rates (in basis points, never the relative change) and
// the 5s10s curve, currencies, commodities, volatility, crypto and Asia: the
// instruments that belong to no brief group. A section appears only when it
// has a row.
func docCrossAsset(e *Edition, lang string, str docStrings) []export.Row {
	sections := []struct {
		class, title string
		rows         []export.Row
	}{
		{AssetRate, str.rates, nil},
		{AssetFX, str.currencies, nil},
		{AssetCommodity, str.commodities, nil},
		{AssetVolatility, str.volatility, nil},
		{AssetCrypto, str.crypto, nil},
		{AssetIndex, str.asia, nil},
	}
	for k := range e.Instruments {
		in := &e.Instruments[k]
		if in.Group != nil {
			continue
		}
		for i := range sections {
			if sections[i].class != in.AssetClass {
				continue
			}
			row := export.Row{Section: sections[i].title, Name: drawable(str.name(in.Symbol, in.Name))}
			switch {
			case in.AssetClass == AssetRate && in.ChangeBps != nil:
				row.Level = formatPrecise(in.Last, in.Precision, lang) + "%"
				row.Change = formatBps(*in.ChangeBps, lang)
				row.Dir = dirOf(*in.ChangeBps, 1)
			case in.AssetClass == AssetRate:
				// A yield's ChangePct is relative and is never its move.
				row.Level = formatPrecise(in.Last, in.Precision, lang) + "%"
				row.Dir = DirectionFlat
			default:
				row.Level = crossLevel(in, lang)
				row.Change = formatSignedPercent(in.ChangePct, lang)
				row.Dir = dirOf(in.ChangePct, 2)
			}
			sections[i].rows = append(sections[i].rows, row)
		}
	}
	if c := e.Curve; c != nil {
		// The slope closes the rates section; its move is the 10-year's
		// change minus the 5-year's, already in basis points.
		sections[0].rows = append(sections[0].rows, export.Row{
			Section: str.rates, Name: drawable(str.spread),
			Level:  formatPrecise(c.Bps, 1, lang) + bpsUnit(lang),
			Change: formatBps(c.ChangeBps, lang), Dir: dirOf(c.ChangeBps, 1),
		})
	}
	rows := []export.Row{}
	for _, s := range sections {
		rows = append(rows, s.rows...)
	}
	return rows
}

// crossLevel is a non-rate row's level by unit: dollars for barrels, ounces,
// pounds and bitcoin, and the instrument's own precision for currencies. The
// "$" leads in both languages, as Brent's always has.
func crossLevel(in *EditionInstrument, lang string) string {
	switch in.Unit {
	case UnitUSDBbl:
		return "$" + formatNumber(in.Last, 2, lang)
	case UnitUSDOz, UnitUSDLb, UnitUSD:
		return "$" + formatNumber(in.Last, in.Precision, lang)
	case UnitFX:
		return formatNumber(in.Last, in.Precision, lang)
	}
	return formatPrecise(in.Last, in.Precision, lang)
}

// docMarketNotes are the lines the "Market data" block adds for what the
// edition holds: bitcoin trades round the clock, so its move is from 00:00
// UTC rather than from a session close.
func docMarketNotes(e *Edition, str docStrings) []string {
	for k := range e.Instruments {
		if e.Instruments[k].AssetClass == AssetCrypto {
			return []string{str.bitcoinNote}
		}
	}
	return nil
}

// docSessions gives each market closed or on a shortened session today one
// line of its own, in the edition's order. nil on a regular day.
func docSessions(e *Edition, str docStrings) []string {
	var out []string
	for _, s := range e.MarketSessions {
		out = append(out, drawable(sessionLine(s, str)))
	}
	return out
}

// docMissing names what did not arrive, instead of inventing it. The items
// missing because their market is closed are left out: that market's
// docSessions line already says why.
func docMissing(e *Edition, str docStrings) []string {
	var out []string
	for _, m := range e.Quality.Missing {
		if e.Quality.MissingReasons[m] == ReasonHoliday {
			continue
		}
		kind, symbol, found := strings.Cut(m, ":")
		if !found {
			// A bare key names a whole section, not a symbol.
			if m == MissingMovers {
				out = append(out, drawable(str.movers))
			} else {
				out = append(out, drawable(m))
			}
			continue
		}
		name := docMissingName(symbol, str)
		if kind == "series" {
			out = append(out, drawable(name+" — "+str.intradayChart))
		} else {
			out = append(out, drawable(name+" — "+str.quote))
		}
	}
	return out
}

// docMissingName is a missing symbol's display name: the doc name maps, then
// the catalog's own name, and the raw symbol only for one neither knows.
func docMissingName(symbol string, str docStrings) string {
	if n, ok := str.names[symbol]; ok {
		return n
	}
	if in, ok := catalogInstrument(symbol); ok {
		return in.Name
	}
	return symbol
}

// sessionLine words one market session. The holiday's English name is
// printed only in English, after a colon ("US stocks — closed: Thanksgiving
// Day"), since a name may carry its own parentheses: no translated name
// exists to print.
func sessionLine(s MarketSession, str docStrings) string {
	label, ok := str.markets[s.Market]
	if !ok {
		label = s.Market
	}
	if s.Status == SessionEarlyClose {
		line := label + " — " + str.shortened
		if t := sessionCloseClock(s); t != "" {
			line += " (" + fmt.Sprintf(str.closesAt, t) + ")"
		}
		return line
	}
	if str.holidayName && s.Name != "" {
		return label + " — " + str.closed + ": " + s.Name
	}
	return label + " — " + str.closed
}

// sessionCloseClock is the verified close as "15:04 ET" in the market's own
// zone ("" when there is none). New York is written ET, whatever the season;
// any other zone keeps its own abbreviation.
func sessionCloseClock(s MarketSession) string {
	if s.CloseAt == nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339, *s.CloseAt)
	if err != nil {
		return ""
	}
	cal, ok := sessionCalendars[s.Market]
	if !ok {
		return ""
	}
	loc, err := time.LoadLocation(cal.zone)
	if err != nil {
		return ""
	}
	if cal.zone == "America/New_York" {
		return at.In(loc).Format("15:04") + " ET"
	}
	return at.In(loc).Format("15:04 MST")
}

// rankedItems are the items of one kind, ranked from 1: the evening's
// stories or the morning's highlights for the narrative, and the morning's
// earnings for their own section, never among the highlights.
func rankedItems(items []Item, want string) []export.Story {
	var out []export.Story
	for _, it := range items {
		if it.Kind != want {
			continue
		}
		// A ticker with nothing drawable left is dropped, not shown blank.
		tickers := []string{}
		for _, tk := range it.Tickers {
			if tk = drawable(tk); tk != "" {
				tickers = append(tickers, tk)
			}
		}
		out = append(out, export.Story{
			Rank: len(out) + 1, Text: drawable(it.Text), Tickers: tickers,
			SourceHost: sourceHost(it.SourceURL),
		})
	}
	return out
}

var wwwPrefix = regexp.MustCompile(`^(?i)www\.`)

// sourceHost is a cited URL's host without "www.", or "" when there is none.
// A host with a rune the exports cannot draw is "" too: cut down, it would
// name a different site.
func sourceHost(raw *string) string {
	if raw == nil || *raw == "" {
		return ""
	}
	u, err := url.Parse(*raw)
	if err != nil {
		return ""
	}
	host := wwwPrefix.ReplaceAllString(u.Hostname(), "")
	if drawable(host) != host {
		return ""
	}
	return host
}

// docSources are the cited hosts, de-duplicated, in item order.
func docSources(items []Item) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, it := range items {
		if h := sourceHost(it.SourceURL); h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// docMovers maps the edition's movers. A mover's catalyst is the headline of
// the narrative item it indexes (the same index in every language), and its
// SourceNo that item's source's position in the doc's own SourceList; an
// index out of range, or an item with no headline, leaves it unconfirmed.
// Nil when there are no rows.
func docMovers(e *Edition, n *Narrative, items []Item, lang string) *export.DocMovers {
	if e.Movers == nil || len(e.Movers.Gainers)+len(e.Movers.Losers) == 0 {
		return nil
	}
	pos := map[string]int{}
	for i, s := range citedSources(e, items) {
		if key, ok := canonicalSourceURL(s.URL); ok {
			if _, dup := pos[key]; !dup {
				pos[key] = i + 1
			}
		}
	}
	row := func(m EditionMover) export.DocMover {
		out := export.DocMover{
			Symbol: drawable(m.Symbol), Name: drawable(m.Name),
			Price:  formatNumber(m.Price, 2, lang),
			Change: formatSignedPercent(m.ChangePct, lang),
		}
		if m.CatalystItem != nil && n != nil && *m.CatalystItem >= 0 && *m.CatalystItem < len(n.Items) {
			it := n.Items[*m.CatalystItem]
			out.Catalyst = drawable(it.Headline)
			if out.Catalyst != "" && it.SourceURL != nil {
				if key, ok := canonicalSourceURL(*it.SourceURL); ok {
					out.SourceNo = pos[key]
				}
			}
		}
		return out
	}
	out := &export.DocMovers{}
	for _, m := range e.Movers.Gainers {
		out.Gainers = append(out.Gainers, row(m))
	}
	for _, m := range e.Movers.Losers {
		out.Losers = append(out.Losers, row(m))
	}
	return out
}

const sourceTitleRunes = 140

// docSourceList is the edition's sources this language's items cite, in
// edition order, drawable and capped; nil when there are none, so the host
// line stays as it was.
func docSourceList(e *Edition, items []Item, lang string) []export.DocSource {
	mine := citedSources(e, items)
	if len(mine) == 0 {
		return nil
	}
	loc := lisbon
	if l, err := time.LoadLocation(e.Timezone); err == nil && e.Timezone != "" {
		loc = l
	}
	out := make([]export.DocSource, 0, len(mine))
	for _, s := range mine {
		title := drawable(s.Title)
		if r := []rune(title); len(r) > sourceTitleRunes {
			title = strings.TrimSpace(string(r[:sourceTitleRunes-1])) + "\u2026"
		}
		d := export.DocSource{Title: title, Publisher: drawable(s.Publisher), Model: s.Via == SourceViaModel}
		switch s.Via {
		case SourceViaHeadline:
			d.Date = sourceDate(s.PublishedAt, false, loc, lang)
		case SourceViaWebSearch:
			d.Date = sourceDate(s.PageAge, true, loc, lang)
		}
		out = append(out, d)
	}
	return out
}

// citedSources are the edition's sources the items cite, in edition order.
func citedSources(e *Edition, items []Item) []EditionSource {
	cited := map[string]bool{}
	for _, it := range items {
		if it.SourceURL == nil {
			continue
		}
		if key, ok := canonicalSourceURL(*it.SourceURL); ok {
			cited[key] = true
		}
	}
	var mine []EditionSource
	for _, s := range e.Sources {
		if key, ok := canonicalSourceURL(s.URL); ok && cited[key] {
			mine = append(mine, s)
		}
	}
	return mine
}

// sourceDate is the long date of a timestamp in the edition timezone, or ""
// when it is unreadable. A page age is opaque ("3 days ago"): only one that
// starts with yyyy-mm-dd counts.
func sourceDate(raw string, opaque bool, loc *time.Location, lang string) string {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return formatLongDate(t.In(loc).Format("2006-01-02"), lang)
	}
	if opaque && len(raw) >= 10 {
		if _, err := time.Parse("2006-01-02", raw[:10]); err == nil {
			return formatLongDate(raw[:10], lang)
		}
	}
	return ""
}
