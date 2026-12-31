package marketshare

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/features/marketmood"
	"norviq-api/internal/platform/marketdata"
)

const (
	// minRows is how many large caps a session needs to stand for the 150. A
	// busy ex-dividend day leaves out six or so (marketdata.LargeCapSession).
	minRows = 135
	// moversPerSide is how many rises, and how many falls, are listed.
	moversPerSide = 5
	// settleTime is how late Yahoo's prices may run: read sooner after the
	// close than this, they are not called closing prices.
	settleTime = 20 * time.Minute

	siteURL = "https://norviq.org"
)

// newYork is the exchange's zone; NYSEClose carries it.
func newYork() *time.Location { return marketbrief.NYSEClose("2026-01-02").Location() }

// session is the large caps priced on one trading day.
type session struct {
	day     string // yyyy-MM-dd, New York
	fetched time.Time
	rows    []marketdata.LargeCapMover
	over    bool // the day has ended, though fetched is earlier
}

// newestSession keeps the rows of the newest trading day in snap: a name
// whose last bar is older would otherwise show an old move under a new date.
// ok is false when too few are left, or when Yahoo left out a whole group of
// names: the first holds the largest companies, and an image without them
// would still say it shows the 150 largest.
func newestSession(snap marketdata.LargeCapSnapshot) (s session, ok bool) {
	ny := newYork()
	dayOf := func(ts int64) string { return time.Unix(ts, 0).In(ny).Format(time.DateOnly) }
	for i := range snap.Rows {
		s.day = max(s.day, dayOf(snap.Rows[i].Timestamp))
	}
	for i := range snap.Rows {
		if dayOf(snap.Rows[i].Timestamp) == s.day {
			s.rows = append(s.rows, snap.Rows[i])
		}
	}
	s.fetched = time.Unix(snap.FetchedAt, 0).In(ny)
	return s, snap.FailedChunks == 0 && len(s.rows) >= minRows
}

// closed reports that these are the day's closing prices.
func (s session) closed() bool {
	return !s.fetched.Before(marketbrief.NYSEClose(s.day).Add(settleTime))
}

// dateLine says which prices these are: a finished session's close, or a time
// during the session.
func (s session) dateLine(w words) string {
	end := marketbrief.NYSEClose(s.day)
	if s.closed() {
		return w.closeOf(s.day)
	}
	line := marketbrief.LongDate(s.day, w.lang) + ", " + s.fetched.Format("15:04") + " " + w.newYork
	if s.fetched.Before(end) && !s.over {
		line += ", " + w.marketOpen
	}
	return line
}

func buildMood(r marketmood.Reading, past []marketmood.Comparison, lang string) export.MarketImage {
	w := wordsFor(lang)
	body := &export.MoodBody{Score: r.Score, Band: w.bands[r.Band], Edges: []int{0, 25, 45, 55, 75, 100}}
	for _, p := range past {
		body.Past = append(body.Past, export.MoodPoint{Label: w.periods[p.Period], Score: p.Score, Band: w.bands[p.Band]})
	}
	return export.MarketImage{
		Edition: w.edition, Date: w.closeOf(r.Date), Title: w.moodTitle, Note: w.moodNote, URL: siteURL, Mood: body,
	}
}

func buildHeatmap(s session, lang string) export.MarketImage {
	w := wordsFor(lang)
	rows := slices.Clone(s.rows)
	slices.SortStableFunc(rows, func(a, b marketdata.LargeCapMover) int { return cmp.Compare(b.MarketCap, a.MarketCap) })
	body := &export.HeatmapBody{Low: w.percent(-3, 0), High: w.percent(3, 0)}
	for i := range rows {
		body.Tiles = append(body.Tiles, export.HeatTile{
			Symbol: rows[i].Symbol, Change: w.percent(rows[i].ChangePct, 1), Weight: rows[i].MarketCap, Pct: rows[i].ChangePct,
		})
	}
	return export.MarketImage{
		Edition: w.edition, Date: s.dateLine(w), Title: w.heatmapTitle, Note: w.heatmapNote, URL: siteURL, Heatmap: body,
	}
}

func buildMovers(s session, lang string) export.MarketImage {
	w := wordsFor(lang)
	rows := slices.Clone(s.rows)
	slices.SortStableFunc(rows, func(a, b marketdata.LargeCapMover) int {
		return cmp.Or(cmp.Compare(b.ChangePct, a.ChangePct), cmp.Compare(b.MarketCap, a.MarketCap))
	})
	body := &export.MoversBody{
		Up:   export.MoverList{Title: w.gainers, Empty: w.noGainers},
		Down: export.MoverList{Title: w.losers, Empty: w.noLosers},
	}
	row := func(m marketdata.LargeCapMover) export.MoverRow {
		return export.MoverRow{Symbol: m.Symbol, Name: m.Name, Change: w.percent(m.ChangePct, 2)}
	}
	// A move that prints as zero is on neither side.
	const least = 0.005
	for _, m := range rows[:min(len(rows), moversPerSide)] {
		if m.ChangePct >= least {
			body.Up.Rows = append(body.Up.Rows, row(m))
		}
	}
	// Sorted again rather than read backwards: of two equal moves the larger
	// company comes first on this side too.
	slices.SortStableFunc(rows, func(a, b marketdata.LargeCapMover) int {
		return cmp.Or(cmp.Compare(a.ChangePct, b.ChangePct), cmp.Compare(b.MarketCap, a.MarketCap))
	})
	for _, m := range rows[:min(len(rows), moversPerSide)] {
		if m.ChangePct <= -least {
			body.Down.Rows = append(body.Down.Rows, row(m))
		}
	}
	return export.MarketImage{
		Edition: w.edition, Date: s.dateLine(w), Title: w.moversTitle, Note: w.moversNote, URL: siteURL, Movers: body,
	}
}

// words are the images' fixed texts in one language.
type words struct {
	lang, edition                     string
	moodTitle, heatmapTitle           string
	moversTitle                       string
	moodNote, heatmapNote, moversNote string
	gainers, losers                   string
	noGainers, noLosers               string
	closePrefix, newYork, marketOpen  string
	bands                             map[marketmood.Band]string
	periods                           map[string]string
	comparison                        comparisonWords
}

func (w words) closeOf(day string) string {
	return w.closePrefix + " " + marketbrief.LongDate(day, w.lang)
}

// percent is a signed percentage with a true minus. Zero has no sign.
func (w words) percent(v float64, decimals int) string {
	num := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	sign := ""
	if strings.Trim(num, "0.") != "" {
		sign = "+"
		if v < 0 {
			sign = "−"
		}
	}
	if w.lang == marketbrief.LanguagePtPT {
		num = strings.Replace(num, ".", ",", 1)
	}
	return sign + num + "%"
}

func wordsFor(lang string) words {
	if lang == marketbrief.LanguagePtPT {
		return wordsPT
	}
	return wordsEN
}

var wordsEN = words{
	comparison: comparisonEN,
	lang:       marketbrief.LanguageEn, edition: "US stocks",
	moodTitle: "Market mood", heatmapTitle: "Heat map", moversTitle: "Top movers",
	moodNote:    "Describes the market at this close. It does not predict it. Not financial advice.",
	heatmapNote: "Among the 150 largest US companies. Size is market value, color is the day’s change. Not financial advice.",
	moversNote:  "Among the 150 largest US companies, by the day’s change. Not financial advice.",
	gainers:     "Gainers", losers: "Losers", noGainers: "None rose", noLosers: "None fell",
	closePrefix: "Close of", newYork: "New York", marketOpen: "market open",
	bands: map[marketmood.Band]string{
		marketmood.BandExtremeFear: "Extreme fear", marketmood.BandFear: "Fear", marketmood.BandNeutral: "Neutral",
		marketmood.BandGreed: "Greed", marketmood.BandExtremeGreed: "Extreme greed",
	},
	periods: map[string]string{
		marketmood.PeriodPreviousClose: "Previous close", marketmood.PeriodWeek: "1 week ago",
		marketmood.PeriodMonth: "1 month ago", marketmood.PeriodYear: "1 year ago",
	},
}

var wordsPT = words{
	comparison: comparisonPT,
	lang:       marketbrief.LanguagePtPT, edition: "Ações dos EUA",
	moodTitle: "Sentimento do mercado", heatmapTitle: "Mapa de calor", moversTitle: "Maiores variações",
	moodNote:    "Descreve o mercado neste fecho. Não o prevê. Não é aconselhamento financeiro.",
	heatmapNote: "Entre as 150 maiores empresas dos EUA. O tamanho é o valor de mercado, a cor é a variação do dia. Não é aconselhamento financeiro.",
	moversNote:  "Entre as 150 maiores empresas dos EUA, pela variação do dia. Não é aconselhamento financeiro.",
	gainers:     "Maiores subidas", losers: "Maiores descidas", noGainers: "Nenhuma subiu", noLosers: "Nenhuma desceu",
	closePrefix: "Fecho de", newYork: "em Nova Iorque", marketOpen: "mercado aberto",
	bands: map[marketmood.Band]string{
		marketmood.BandExtremeFear: "Medo extremo", marketmood.BandFear: "Medo", marketmood.BandNeutral: "Neutro",
		marketmood.BandGreed: "Ganância", marketmood.BandExtremeGreed: "Ganância extrema",
	},
	periods: map[string]string{
		marketmood.PeriodPreviousClose: "Fecho anterior", marketmood.PeriodWeek: "Há 1 semana",
		marketmood.PeriodMonth: "Há 1 mês", marketmood.PeriodYear: "Há 1 ano",
	},
}
