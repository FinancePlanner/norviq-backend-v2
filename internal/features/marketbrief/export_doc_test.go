package marketbrief

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"norviq-api/internal/features/marketbrief/export"
)

func strPtr(s string) *string   { return &s }
func f64Ptr(f float64) *float64 { return &f }
func docBrief(lang string) Response {
	return Response{
		Enabled:     true,
		TradingDate: strPtr("2026-11-20"),
		Slot:        strPtr(SlotEvening),
		Language:    lang,
		Greeting:    strPtr("Here is how markets closed today."),
		GeneratedAt: strPtr("2026-11-20T22:33:52Z"),
		Groups: []QuoteGroup{
			{ID: "eu_close", Title: "Europe closed lower", Tone: "down", Rows: []QuoteRow{
				{Symbol: "^GDAXI", Name: "DAX", Level: "24,803", ChangePercent: "2.60%", Direction: "down"},
			}},
			{ID: "us_close", Title: "Wall Street closed lower", Tone: "down", Rows: []QuoteRow{
				{Symbol: "^NDX", Name: "Nasdaq 100", Level: "25,029", ChangePercent: "5.61%", Direction: "down"},
				{Symbol: "^GSPC", Name: "S&P 500", Level: "6,910", ChangePercent: "3.70%", Direction: "down"},
			}},
		},
		Items: []Item{
			{Kind: KindStory, Text: "Nvidia led the selloff.", Tickers: []string{"NVDA"}, SourceURL: strPtr("https://www.cnbc.com/a")},
			{Kind: KindStory, Text: "Yields eased.", Tickers: []string{}},
			{Kind: KindStory, Text: "Oil rose.", Tickers: []string{}, SourceURL: strPtr("https://www.cnbc.com/b")},
		},
	}
}

func docEdition() *Edition {
	t0 := float64(1795185000) // 2026-11-20T14:30:00Z
	grp := func(s string) *string { return &s }
	return &Edition{
		SchemaVersion:  2,
		ID:             "MI-2026-11-20-C",
		Kind:           "close",
		Revision:       1,
		Status:         "published",
		PublishedAt:    "2026-11-20T22:33:52Z",
		MarketDataAsOf: strPtr("2026-11-20T21:10:00Z"),
		Timezone:       "Europe/Lisbon",
		Instruments: []EditionInstrument{
			{Symbol: "^GDAXI", Name: "DAX", AssetClass: "index", Region: "DE", Group: grp("eu_close"), Unit: "points", Precision: 2, Last: 24803.2, PreviousClose: 25464.47, Change: -661.27, ChangePct: -2.6},
			{Symbol: "^NDX", Name: "Nasdaq 100", AssetClass: "index", Region: "US", Group: grp("us_close"), Unit: "points", Precision: 2, Last: 25029.33, PreviousClose: 26519.65, Change: -1490.32, ChangePct: -5.62},
			{Symbol: "^GSPC", Name: "S&P 500", AssetClass: "index", Region: "US", Group: grp("us_close"), Unit: "points", Precision: 2, Last: 6910.12, PreviousClose: 7175.51, Change: -265.39, ChangePct: -3.7},
			{Symbol: "BZ=F", Name: "Brent crude", AssetClass: "commodity", Unit: "usd_bbl", Precision: 2, Last: 89.87, PreviousClose: 89.44, Change: 0.43, ChangePct: 0.48},
			{Symbol: "^TNX", Name: "US 10-year Treasury yield", AssetClass: "rate", Region: "US", Unit: "percent", Precision: 3, Last: 4.91, PreviousClose: 5.049, Change: -0.139, ChangePct: -2.75, ChangeBps: f64Ptr(-13.9)},
		},
		Series: []EditionSeries{
			{Symbol: "^NDX", Interval: "5m", Timezone: "America/New_York", Points: [][2]float64{{t0, 26500}, {t0 + 3*3600, 25800}, {t0 + 6.5*3600, 25029.33}}},
			{Symbol: "^GSPC", Interval: "5m", Timezone: "America/New_York", Points: [][2]float64{{t0, 7170}, {t0 + 6.5*3600, 6910.12}}},
		},
		Quality: EditionQuality{Missing: []string{"series:^DJI", "quote:^HSI"}},
	}
}

func TestDocFromEdition(t *testing.T) {
	d := BuildDoc(docBrief("en"), docEdition(), "https://www.norviq.org")
	ndx := d.Cards[0]
	if ndx.Level != "25,029.33" || ndx.Change != "−1,490.32" || ndx.ChangePct != "−5.62%" || ndx.Meta != "NDX · US" || ndx.Dir != "down" {
		t.Fatalf("ndx card: %+v", ndx)
	}
	if ndx.PrevClose != 26519.65 || len(ndx.Spark) != 3 {
		t.Fatalf("spark/prev: %+v", ndx)
	}
	if d.Cards[2].Name != "DAX" || d.Cards[2].Spark != nil {
		t.Fatalf("dax card: %+v", d.Cards[2])
	}
	if r := d.CrossAsset[0]; r.Section != "Rates" || r.Level != "4.910%" || r.Change != "−13.9 bp" || r.Dir != "down" {
		t.Fatalf("rates: %+v", r)
	}
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "2.75") {
		t.Fatalf("relative yield change leaked: %s", b)
	}
	brent := d.CrossAsset[1]
	if brent.Name != "Brent crude" || brent.Level != "$89.87" || brent.Change != "+0.48%" || brent.Section != "Commodities" {
		t.Fatalf("brent: %+v", brent)
	}
	if d.Chart == nil || len(d.Chart.Series) != 2 || d.Chart.Series[0].Name != "Nasdaq 100" || d.Chart.Series[1].Name != "S&P 500" {
		t.Fatalf("chart: %+v", d.Chart)
	}
	if d.Chart.Series[0].Last != "−5.62%" || d.Chart.TZ != "America/New_York" || d.Chart.T1-d.Chart.T0 != 6.5*3600 {
		t.Fatalf("chart: %+v", d.Chart)
	}
	if d.EditionID != "MI-2026-11-20-C" || d.Revision != 1 || d.EditionName != "The Close" {
		t.Fatalf("id: %+v", d)
	}
	if d.URL != "https://www.norviq.org/brief/2026-11-20/evening" {
		t.Fatalf("url %q", d.URL)
	}
	if d.DateLong != "20 November 2026" || d.Published != "22:33" || d.DataAsOf != "21:10" {
		t.Fatalf("times: %+v", d)
	}
	if d.Headline != "Wall Street closes lower as the Nasdaq 100 falls 5.62%" {
		t.Fatalf("headline %q", d.Headline)
	}
	if d.Dek != "" {
		t.Fatalf("dek %q is under 40 chars", d.Dek)
	}
	if want := "Market data: Yahoo Finance · Published 22:33 Lisbon · MI-2026-11-20-C r1"; d.Provenance != want {
		t.Fatalf("provenance %q", d.Provenance)
	}
	if d.Lead == nil || d.Lead.Text != "Nvidia led the selloff." || d.Lead.SourceHost != "cnbc.com" || d.Lead.Rank != 1 {
		t.Fatalf("lead: %+v", d.Lead)
	}
	if len(d.Stories) != 2 || d.Stories[0].Rank != 2 || d.Stories[1].Rank != 3 {
		t.Fatalf("stories: %+v", d.Stories)
	}
	if !reflect.DeepEqual(d.Sources, []string{"cnbc.com"}) {
		t.Fatalf("sources: %v", d.Sources)
	}
	if want := []string{"Dow Jones — intraday chart", "Hang Seng — quote"}; !reflect.DeepEqual(d.Missing, want) {
		t.Fatalf("missing: %v", d.Missing)
	}
}

func TestDocPortuguese(t *testing.T) {
	d := BuildDoc(docBrief("pt-PT"), docEdition(), "https://www.norviq.org")
	if c := d.Cards[0]; c.Level != "25.029,33" || c.ChangePct != "−5,62%" || c.Change != "−1.490,32" {
		t.Fatalf("card: %+v", c)
	}
	if r := d.CrossAsset[0]; r.Section != "Taxas de juro" || r.Change != "−13,9 p.b." || r.Level != "4,910%" {
		t.Fatalf("rates: %+v", r)
	}
	if d.CrossAsset[1].Section != "Matérias-primas" || d.CrossAsset[1].Name != "Petróleo Brent" {
		t.Fatalf("brent: %+v", d.CrossAsset[1])
	}
	if d.EditionName != "O Fecho" || !strings.HasSuffix(d.URL, "/evening?lang=pt-PT") {
		t.Fatalf("name/url: %q %q", d.EditionName, d.URL)
	}
	if d.DateLong != "20 de novembro de 2026" {
		t.Fatalf("date %q", d.DateLong)
	}
	if want := "Dados de mercado: Yahoo Finance · Publicado 22:33 Lisboa · MI-2026-11-20-C r1"; d.Provenance != want {
		t.Fatalf("provenance %q", d.Provenance)
	}
	if want := []string{"Dow Jones — gráfico intradiário", "Hang Seng — cotação"}; !reflect.DeepEqual(d.Missing, want) {
		t.Fatalf("missing: %v", d.Missing)
	}
}

func TestDocLegacyHasNoNumbersItDoesNotHave(t *testing.T) {
	d := BuildDoc(docBrief("en"), nil, "https://www.norviq.org")
	for _, c := range d.Cards {
		if c.Change != "" || c.Spark != nil {
			t.Fatalf("legacy card: %+v", c)
		}
	}
	if d.Cards[0].Level != "25,029" || d.Cards[0].ChangePct != "−5.61%" || d.Cards[0].Meta != "NDX" {
		t.Fatalf("card: %+v", d.Cards[0])
	}
	if d.Chart != nil || d.DataAsOf != "" || len(d.CrossAsset) != 0 || d.Revision != 0 || len(d.Missing) != 0 {
		t.Fatalf("doc: %+v", d)
	}
	if d.EditionID != "MI-2026-11-20-C" {
		t.Fatalf("id %q", d.EditionID)
	}
	if want := "Market data: Yahoo Finance · Published 22:33 Lisbon · MI-2026-11-20-C"; d.Provenance != want {
		t.Fatalf("provenance %q", d.Provenance)
	}
	if want := "Wall Street closes lower as the Nasdaq 100 falls 5.61%"; d.Headline != want {
		t.Fatalf("headline %q", d.Headline)
	}
}

func TestDocDekOnlyWhenASentence(t *testing.T) {
	r := docBrief("en")
	r.Greeting = strPtr("Good morning,")
	if d := BuildDoc(r, nil, ""); d.Dek != "" {
		t.Fatalf("dek %q", d.Dek)
	}
	r.Greeting = strPtr("Markets slid as technology stocks led a broad selloff today.")
	if d := BuildDoc(r, nil, ""); d.Dek != *r.Greeting {
		t.Fatalf("dek %q", d.Dek)
	}
	r.Greeting = strPtr("Short sentence.")
	if d := BuildDoc(r, nil, ""); d.Dek != "" {
		t.Fatalf("dek %q", d.Dek)
	}
}

func TestDocHeadlineFallsBackToEditionName(t *testing.T) {
	r := docBrief("pt-PT")
	r.Groups = nil
	if d := BuildDoc(r, nil, ""); d.Headline != "O Fecho" {
		t.Fatalf("headline %q", d.Headline)
	}
}

func TestDocOpenChartsOnlyFuturesAndKeepsEarningsOut(t *testing.T) {
	r := docBrief("en")
	r.Slot = strPtr(SlotMorning)
	r.GeneratedAt = nil
	r.Items = []Item{
		{Kind: KindHighlight, Text: "Asia rose.", Tickers: []string{}},
		{Kind: KindEarnings, Text: "PEP reports.", Tickers: []string{"PEP"}},
		{Kind: KindHighlight, Text: "Oil steady.", Tickers: []string{}},
	}
	e := docEdition()
	e.ID = "MI-2026-11-20-O"
	e.Instruments[1].AssetClass = "future"
	d := BuildDoc(r, e, "https://x")
	if d.EditionName != "The Open" || d.Lead == nil || d.Lead.Text != "Asia rose." || len(d.Stories) != 1 || d.Stories[0].Text != "Oil steady." {
		t.Fatalf("stories: %+v %+v", d.Lead, d.Stories)
	}
	if d.Chart == nil || len(d.Chart.Series) != 1 || d.Chart.Series[0].Name != "Nasdaq 100" {
		t.Fatalf("chart: %+v", d.Chart)
	}
	if want := "Market data: Yahoo Finance · MI-2026-11-20-O r1"; d.Provenance != want || d.Published != "" {
		t.Fatalf("provenance %q", d.Provenance)
	}
	if d.URL != "https://x/brief/2026-11-20/morning" {
		t.Fatalf("url %q", d.URL)
	}
}

func TestFormatHelpers(t *testing.T) {
	cases := []struct{ got, want string }{
		{formatSignedPercent(0.48, "en"), "+0.48%"},
		{formatSignedPercent(-0.001, "en"), "0.00%"},
		{formatSignedPercent(-5.62, "pt-PT"), "−5,62%"},
		{formatBps(-13.9, "en"), "−13.9 bp"},
		{formatBps(2, "pt-PT"), "+2,0 p.b."},
		{formatPrecise(25029.331, 2, "en"), "25,029.33"},
		{formatPrecise(4.91, 5, "pt-PT"), "4,910"},
		{formatPrecise(-1.5, 2, "en"), "−1.50"},
		{formatSigned(-1490.32, 2, "en"), "−1,490.32"},
		{formatSigned(0.43, 2, "pt-PT"), "+0,43"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestDocYieldWithoutBpsShowsLevelOnly(t *testing.T) {
	for _, tc := range []struct{ lang, level, leak string }{
		{"en", "4.910%", "2.75"},
		{"pt-PT", "4,910%", "2,75"},
	} {
		e := docEdition()
		for i := range e.Instruments {
			if e.Instruments[i].Symbol == "^TNX" {
				e.Instruments[i].ChangeBps = nil
			}
		}
		d := BuildDoc(docBrief(tc.lang), e, "https://www.norviq.org")
		r := d.CrossAsset[0]
		if r.Level != tc.level || r.Change != "" || r.Dir != "flat" {
			t.Fatalf("%s rates row: %+v", tc.lang, r)
		}
		b, _ := json.Marshal(d)
		if strings.Contains(string(b), "2.75") || strings.Contains(string(b), "2,75") {
			t.Fatalf("%s: relative yield change leaked: %s", tc.lang, b)
		}
	}
}

// LLM text can carry emoji. Nothing above U+FFFF, and nothing a face lacks,
// reaches a renderer: those runes are dropped, the spaces they leave are
// collapsed, and a ticker or source left empty is dropped with them.
func TestBuildDocStripsNonBMP(t *testing.T) {
	const chart, us, smile = "\U0001F4C8", "\U0001F1FA\U0001F1F8", "\U0001F600"
	r := docBrief("en")
	r.Greeting = strPtr("Markets " + us + " sold off hard today, led by technology​ stocks.")
	r.Items[0].Text = chart + " Bitcoin jumped " + chart + " on the day. " + us
	r.Items[0].Tickers = []string{"NVDA" + smile, smile}
	r.Items[1].Text = "Yields eased further."
	r.Items[1].SourceURL = strPtr("https://" + smile + ".example/x")
	r.Groups[0].Rows[0].Name = "DAX " + chart
	e := docEdition()
	e.Instruments[3].Name = "Brent " + chart + " crude"
	e.Instruments[3].Symbol = "BZ" + smile
	e.Quality.Missing = []string{"quote:X" + smile}
	d := BuildDoc(r, e, "https://www.norviq.org")

	if d.Dek != "Markets sold off hard today, led by technology stocks." {
		t.Errorf("dek %q", d.Dek)
	}
	if d.Lead.Text != "Bitcoin jumped on the day." || !reflect.DeepEqual(d.Lead.Tickers, []string{"NVDA"}) {
		t.Errorf("lead %+v", *d.Lead)
	}
	if d.Stories[0].Text != "Yields eased further." || d.Stories[0].SourceHost != "" {
		t.Errorf("story %+v", d.Stories[0])
	}
	if !reflect.DeepEqual(d.Sources, []string{"cnbc.com"}) {
		t.Errorf("sources %q", d.Sources)
	}
	if d.Cards[2].Name != "DAX" {
		t.Errorf("card %q", d.Cards[2].Name)
	}
	if len(d.Missing) != 1 || d.Missing[0] != "X — quote" {
		t.Errorf("missing %q", d.Missing)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var s string
	for _, r := range string(b) {
		if r > 0xFFFF || r == '​' || r == ' ' || r == ' ' {
			s += string(r)
		}
	}
	if s != "" {
		t.Errorf("undrawable runes reached the Doc: %q in %s", s, b)
	}
	if strings.Contains(string(b), "  ") {
		t.Errorf("double space left in %s", b)
	}
}

func TestDrawableMapsHyphenVariants(t *testing.T) {
	cases := []struct{ in, want string }{
		{"‐1.2%", "-1.2%"},                   // U+2010 HYPHEN
		{"year‑over‑year", "year-over-year"}, // U+2011 NON-BREAKING HYPHEN
		{"S&P‑500", "S&P-500"},
		{"re‐rated", "re-rated"},
		{"a‒b", "a-b"}, // U+2012 FIGURE DASH
	}
	for _, c := range cases {
		if got := drawable(c.in); got != c.want {
			t.Errorf("drawable(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// docLines is BuildDoc's session and missing lines for e.
func docLines(e *Edition, lang string) (sessions, missing []string) {
	e.ID = "MI-2026-11-26-C"
	d := BuildDoc(docBrief(lang), e, "https://www.norviq.org")
	return d.Sessions, d.Missing
}

func sameLines(got, want []string) bool {
	return (len(got) == 0 && len(want) == 0) || reflect.DeepEqual(got, want)
}

func TestDocSessionsAndMissing(t *testing.T) {
	mixed := func() *Edition {
		return &Edition{
			Quality: EditionQuality{
				Missing: []string{"quote:^NDX", "series:^NDX", "quote:^FCHI"},
				MissingReasons: map[string]string{
					"quote:^NDX": ReasonHoliday, "series:^NDX": ReasonHoliday,
					"quote:^FCHI": ReasonUnavailable,
				},
			},
			MarketSessions: []MarketSession{{Market: "nyse", Status: SessionClosed, Name: "Thanksgiving Day"}},
		}
	}
	cases := []struct {
		name          string
		e             *Edition
		lang          string
		sessions, mis []string
	}{
		{"en folded", mixed(), LanguageEn, []string{"US stocks — closed: Thanksgiving Day"}, []string{"CAC 40 — quote"}},
		{"pt folded", mixed(), LanguagePtPT, []string{"Ações dos EUA — encerrado (feriado)"}, []string{"CAC 40 — cotação"}},
		{"morning, nothing missing", &Edition{MarketSessions: []MarketSession{
			{Market: "nyse", Status: SessionClosed, Name: "Thanksgiving Day"},
			{Market: "sifma", Status: SessionClosed, Name: "Thanksgiving Day"},
		}}, LanguageEn, []string{"US stocks — closed: Thanksgiving Day", "US bonds — closed: Thanksgiving Day"}, nil},
		{"name with parentheses", &Edition{MarketSessions: []MarketSession{
			{Market: "xetra", Status: SessionClosed, Name: "Christmas Eve (settlement day)"},
		}}, LanguageEn, []string{"Xetra — closed: Christmas Eve (settlement day)"}, nil},
		{"name with parentheses pt", &Edition{MarketSessions: []MarketSession{
			{Market: "xetra", Status: SessionClosed, Name: "Christmas Eve (settlement day)"},
		}}, LanguagePtPT, []string{"Xetra — encerrado (feriado)"}, nil},
		{"early close with time", &Edition{MarketSessions: []MarketSession{
			{Market: "nyse", Status: SessionEarlyClose, Name: "Day after Thanksgiving", CloseAt: strPtr("2026-11-27T18:00:00Z")},
		}}, LanguageEn, []string{"US stocks — shortened session (closes 13:00 ET)"}, nil},
		{"early close pt with time", &Edition{MarketSessions: []MarketSession{
			{Market: "nyse", Status: SessionEarlyClose, Name: "x", CloseAt: strPtr("2026-11-27T18:00:00Z")},
		}}, LanguagePtPT, []string{"Ações dos EUA — sessão reduzida (fecha às 13:00 ET)"}, nil},
		{"early close without time", &Edition{MarketSessions: []MarketSession{
			{Market: "hkex", Status: SessionEarlyClose, Name: "Lunar New Year's Eve"},
		}}, LanguagePtPT, []string{"Hong Kong — sessão reduzida"}, nil},
		{"regular day", &Edition{Quality: EditionQuality{Missing: []string{"quote:^HSI"}}}, LanguageEn, nil, []string{"Hang Seng — quote"}},
	}
	for _, c := range cases {
		sessions, missing := docLines(c.e, c.lang)
		if !sameLines(sessions, c.sessions) {
			t.Errorf("%s: sessions %q, want %q", c.name, sessions, c.sessions)
		}
		if !sameLines(missing, c.mis) {
			t.Errorf("%s: missing %q, want %q", c.name, missing, c.mis)
		}
		if c.lang == LanguagePtPT {
			for _, g := range append(sessions, missing...) {
				if strings.Contains(g, "Thanksgiving") || strings.Contains(g, "Christmas") {
					t.Errorf("%s: English holiday name leaked: %q", c.name, g)
				}
			}
		}
	}
}

// On the 11-27 Close every US row and the chart are there: the half day is
// a market session, not something missing from the edition.
func TestDocHalfDayCloseSessionsAreNotMissing(t *testing.T) {
	for lang, want := range map[string]struct{ sessions, missing []string }{
		LanguageEn: {
			[]string{"US stocks — shortened session (closes 13:00 ET)", "US bonds — shortened session (closes 14:00 ET)"},
			[]string{"Dow Jones — intraday chart", "Hang Seng — quote"},
		},
		LanguagePtPT: {
			[]string{"Ações dos EUA — sessão reduzida (fecha às 13:00 ET)", "Obrigações dos EUA — sessão reduzida (fecha às 14:00 ET)"},
			[]string{"Dow Jones — gráfico intradiário", "Hang Seng — cotação"},
		},
	} {
		e := docEdition()
		e.MarketSessions = sessionsFor(SlotEvening, "2026-11-27")
		d := BuildDoc(docBrief(lang), e, "https://www.norviq.org")
		if !reflect.DeepEqual(d.Sessions, want.sessions) {
			t.Errorf("%s: sessions %q, want %q", lang, d.Sessions, want.sessions)
		}
		if !reflect.DeepEqual(d.Missing, want.missing) {
			t.Errorf("%s: missing %q, want %q", lang, d.Missing, want.missing)
		}
	}
}

func i64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int     { return &v }

// docCard is the card named name, failing the test when there is none.
func docCard(t *testing.T, d export.Doc, name string) export.Card {
	t.Helper()
	for i := range d.Cards {
		if d.Cards[i].Name == name {
			return d.Cards[i]
		}
	}
	t.Fatalf("no %q card in %+v", name, d.Cards)
	return export.Card{}
}

func TestDocCardRanges(t *testing.T) {
	ranged := func(volume *int64) *Edition {
		e := docEdition()
		dax := &e.Instruments[0]
		dax.DayLow, dax.DayHigh = f64Ptr(8093.24), f64Ptr(8144.54)
		dax.YearLow, dax.YearHigh = f64Ptr(7120.1), f64Ptr(8755.03)
		dax.Volume = volume
		return e
	}
	for _, tc := range []struct {
		name, lang string
		e          *Edition
		want       string
	}{
		{"en", LanguageEn, ranged(i64Ptr(8281)), "Day 8,093.24–8,144.54 · 52w 7,120.10–8,755.03 · Vol 8,281"},
		{"pt-PT", LanguagePtPT, ranged(i64Ptr(8281)), "Dia 8.093,24–8.144,54 · 52 sem. 7.120,10–8.755,03 · Vol. 8.281"},
		{"en large volume", LanguageEn, ranged(i64Ptr(1234567)), "Day 8,093.24–8,144.54 · 52w 7,120.10–8,755.03 · Vol 1,234,567"},
		{"pt-PT large volume", LanguagePtPT, ranged(i64Ptr(1234567)), "Dia 8.093,24–8.144,54 · 52 sem. 7.120,10–8.755,03 · Vol. 1.234.567"},
		{"no volume", LanguageEn, ranged(nil), "Day 8,093.24–8,144.54 · 52w 7,120.10–8,755.03"},
		{"year only", LanguageEn, func() *Edition {
			e := ranged(nil)
			e.Instruments[0].DayLow, e.Instruments[0].DayHigh = nil, nil
			return e
		}(), "52w 7,120.10–8,755.03"},
		{"volume only", LanguagePtPT, func() *Edition {
			e := docEdition()
			e.Instruments[0].Volume = i64Ptr(8281)
			return e
		}(), "Vol. 8.281"},
		{"nothing", LanguageEn, docEdition(), ""},
		{"legacy", LanguageEn, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BuildDoc(docBrief(tc.lang), tc.e, "https://www.norviq.org")
			if got := docCard(t, d, "DAX").Ranges; got != tc.want {
				t.Errorf("DAX ranges %q, want %q", got, tc.want)
			}
			for _, c := range d.Cards {
				if c.Name != "DAX" && c.Ranges != "" {
					t.Errorf("%s has ranges %q it was never given", c.Name, c.Ranges)
				}
			}
		})
	}
}

func TestDocCardSession(t *testing.T) {
	for _, tc := range []struct {
		lang, session, want string
	}{
		{LanguageEn, SessionClosed, "Closed"},
		{LanguageEn, SessionEarlyClose, "Shortened session"},
		{LanguagePtPT, SessionClosed, "Encerrado"},
		{LanguagePtPT, SessionEarlyClose, "Sessão reduzida"},
	} {
		e := docEdition()
		e.Instruments[1].Session = strPtr(tc.session) // ^NDX
		d := BuildDoc(docBrief(tc.lang), e, "https://www.norviq.org")
		if got := docCard(t, d, "Nasdaq 100").Session; got != tc.want {
			t.Errorf("%s %s: session %q, want %q", tc.lang, tc.session, got, tc.want)
		}
		if got := docCard(t, d, "S&P 500").Session; got != "" {
			t.Errorf("%s: a regular row is tagged %q", tc.lang, got)
		}
	}
}

func TestDocEarnings(t *testing.T) {
	items := []Item{
		{Kind: KindHighlight, Text: "Asia rose.", Tickers: []string{}},
		{Kind: KindEarnings, Text: "Walmart reports before the bell.", Tickers: []string{"WMT"}, SourceURL: strPtr("https://www.reuters.com/e")},
		{Kind: KindHighlight, Text: "Oil steady.", Tickers: []string{}},
		{Kind: KindEarnings, Text: "Deere reports later.", Tickers: []string{"DE"}},
	}
	r := docBrief("en")
	r.Slot = strPtr(SlotMorning)
	r.Items = items
	e := docEdition()
	e.ID = "MI-2026-11-20-O"
	d := BuildDoc(r, e, "https://x")
	want := []export.Story{
		{Rank: 1, Text: "Walmart reports before the bell.", Tickers: []string{"WMT"}, SourceHost: "reuters.com"},
		{Rank: 2, Text: "Deere reports later.", Tickers: []string{"DE"}},
	}
	if !reflect.DeepEqual(d.Earnings, want) {
		t.Fatalf("earnings %+v, want %+v", d.Earnings, want)
	}
	if d.Lead == nil || d.Lead.Text != "Asia rose." || len(d.Stories) != 1 || d.Stories[0].Text != "Oil steady." || d.Stories[0].Rank != 2 {
		t.Fatalf("highlights changed: %+v %+v", d.Lead, d.Stories)
	}

	evening := docBrief("en")
	evening.Items = append(evening.Items, Item{Kind: KindEarnings, Text: "Stray.", Tickers: []string{"X"}})
	if d := BuildDoc(evening, docEdition(), "https://x"); len(d.Earnings) != 0 {
		t.Fatalf("evening earnings %+v", d.Earnings)
	}
}

// fallbackProvenance is Task 2's fallback edition: both web attempts
// failed before the chain wrote the brief.
func fallbackProvenance() *EditionProvenance {
	return &EditionProvenance{
		Attempts: []ProvenanceAttempt{
			{Model: "claude-haiku-5-5+web_search", Outcome: AttemptFailed, Error: "200_no_usable_output", DurationMs: 30120},
			{Model: DefaultModel, Outcome: AttemptFailed, Error: "provider_unavailable", DurationMs: 1210},
			{Model: "fallback-chain", Outcome: AttemptOK, DurationMs: 9050},
		},
		DroppedItems: map[string]int{LanguageEn: 1, LanguagePtPT: 2},
		DurationMs:   41400,
	}
}

func TestDocWrittenLines(t *testing.T) {
	claude := &EditionProvenance{
		Attempts:    []ProvenanceAttempt{{Model: "claude-haiku-5-5+web_search", Outcome: AttemptOK, DurationMs: 12100}},
		WebSearches: intPtr(3),
		DurationMs:  12600,
	}
	one := &EditionProvenance{
		Attempts:     []ProvenanceAttempt{{Model: "claude-haiku-5-5+web_search", Outcome: AttemptOK}},
		WebSearches:  intPtr(1),
		DroppedItems: map[string]int{LanguageEn: 1, LanguagePtPT: 1},
		DurationMs:   900,
	}
	classes := &EditionProvenance{
		Attempts: []ProvenanceAttempt{
			{Model: "m1", Outcome: AttemptFailed, Error: "429_rate_limited"},
			{Model: "m2", Outcome: AttemptFailed, Error: "timeout"},
			{Model: "m3", Outcome: AttemptFailed, Error: "unparseable_draft"},
			{Model: "m4", Outcome: AttemptFailed, Error: "too_few_items"},
			{Model: "m5", Outcome: AttemptFailed, Error: "cancelled"}, //nolint:misspell // ai.ErrorClass's label
			{Model: "m6", Outcome: AttemptFailed, Error: "error"},
			{Model: "m7", Outcome: AttemptFailed, Error: "500_server"},
			{Model: "fallback-chain", Outcome: AttemptOK},
		},
		DurationMs: 61499,
	}
	for _, tc := range []struct {
		name, lang string
		p          *EditionProvenance
		want       []string
	}{
		{"fallback en", LanguageEn, fallbackProvenance(), []string{
			"Written by backup model · generated in 41 s",
			"1 sentence removed by the number check",
			"Earlier attempt claude-haiku-5-5: unusable reply",
			"Earlier attempt anthropic/claude-haiku-4.5: provider unavailable",
		}},
		{"fallback pt-PT", LanguagePtPT, fallbackProvenance(), []string{
			"Escrito por modelo de reserva · gerado em 41 s",
			"2 frases removidas pela verificação de números",
			"Tentativa anterior claude-haiku-5-5: resposta inutilizável",
			"Tentativa anterior anthropic/claude-haiku-4.5: fornecedor indisponível",
		}},
		{"claude en", LanguageEn, claude, []string{"Written by claude-haiku-5-5 · generated in 13 s", "3 web searches"}},
		{"claude pt-PT", LanguagePtPT, claude, []string{"Escrito por claude-haiku-5-5 · gerado em 13 s", "3 pesquisas na web"}},
		{"singular en", LanguageEn, one, []string{"Written by claude-haiku-5-5 · generated in 1 s", "1 web search", "1 sentence removed by the number check"}},
		{"singular pt-PT", LanguagePtPT, one, []string{"Escrito por claude-haiku-5-5 · gerado em 1 s", "1 pesquisa na web", "1 frase removida pela verificação de números"}},
		{"classes en", LanguageEn, classes, []string{
			"Written by backup model · generated in 61 s",
			"Earlier attempt m1: rate limited",
			"Earlier attempt m2: timed out",
			"Earlier attempt m3: unusable reply",
			"Earlier attempt m4: unusable reply",
			"Earlier attempt m5: error",
			"Earlier attempt m6: error",
			"Earlier attempt m7: error",
		}},
		{"classes pt-PT", LanguagePtPT, classes, []string{
			"Escrito por modelo de reserva · gerado em 61 s",
			"Tentativa anterior m1: limite de pedidos",
			"Tentativa anterior m2: tempo esgotado",
			"Tentativa anterior m3: resposta inutilizável",
			"Tentativa anterior m4: resposta inutilizável",
			"Tentativa anterior m5: erro",
			"Tentativa anterior m6: erro",
			"Tentativa anterior m7: erro",
		}},
		{"none", LanguageEn, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := docEdition()
			e.Provenance = tc.p
			d := BuildDoc(docBrief(tc.lang), e, "https://www.norviq.org")
			if !reflect.DeepEqual(d.Written, tc.want) {
				t.Fatalf("written %q, want %q", d.Written, tc.want)
			}
			for _, l := range d.Written {
				if strings.Contains(l, "+web_search") || strings.Contains(l, "fallback-chain") {
					t.Errorf("raw model label in %q", l)
				}
			}
		})
	}
	if d := BuildDoc(docBrief(LanguageEn), nil, "https://x"); d.Written != nil {
		t.Fatalf("legacy written %q", d.Written)
	}
}

// snapshotMorning is The Open on the day after Thanksgiving, with every S3
// field it can carry: ranges and volume, the US half-day sessions, two
// earnings items and Task 2's fallback provenance. No row is tagged: a
// row's tag follows its own market, and futures and the DAX trade a full
// day.
func snapshotMorning(lang string) (Response, *Edition) {
	grp := func(s string) *string { return &s }
	r := Response{
		Enabled:     true,
		TradingDate: strPtr("2026-11-27"),
		Slot:        strPtr(SlotMorning),
		Language:    lang,
		Greeting:    strPtr("Good morning. US futures are steady ahead of a shortened session."),
		GeneratedAt: strPtr("2026-11-27T08:15:00Z"),
		Groups: []QuoteGroup{
			{ID: "us_futures", Rows: []QuoteRow{
				{Symbol: "NQ=F", Name: "Nasdaq 100", Level: "25,180", ChangePercent: "0.60%", Direction: "up"},
				{Symbol: "ES=F", Name: "S&P 500", Level: "6,942", ChangePercent: "0.40%", Direction: "up"},
			}},
			{ID: "eu_open", Rows: []QuoteRow{
				{Symbol: "^GDAXI", Name: "DAX", Level: "24,655", ChangePercent: "0.60%", Direction: "down"},
			}},
		},
		Items: []Item{
			{Kind: KindHighlight, Text: "US futures are steady before a half-day session that closes at 13:00 New York time.", Tickers: []string{}, SourceURL: strPtr("https://www.reuters.com/a")},
			{Kind: KindHighlight, Text: "European shares open lower, with the DAX down 0.60%.", Tickers: []string{}},
			{Kind: KindEarnings, Text: "Walmart reports before the bell, with holiday guidance in focus.", Tickers: []string{"WMT"}, SourceURL: strPtr("https://www.cnbc.com/e")},
			{Kind: KindHighlight, Text: "Oil holds near $89 a barrel.", Tickers: []string{}},
			{Kind: KindEarnings, Text: "Deere reports later in the morning.", Tickers: []string{"DE"}},
		},
	}
	if lang == LanguagePtPT {
		r.Greeting = strPtr("Bom dia. Os futuros dos EUA estão estáveis antes de uma sessão reduzida.")
		r.Items[0].Text = "Os futuros dos EUA estão estáveis antes de uma sessão reduzida que fecha às 13:00 de Nova Iorque."
		r.Items[1].Text = "As ações europeias abrem em queda, com o DAX a recuar 0,60%."
		r.Items[2].Text = "A Walmart apresenta resultados antes da abertura, com as previsões para as festas em foco."
		r.Items[3].Text = "O petróleo mantém-se perto dos 89 dólares por barril."
		r.Items[4].Text = "A Deere apresenta resultados mais tarde, durante a manhã."
	}
	t0 := float64(1796252400) // 2026-11-26 23:00 UTC
	pts := func(prev, end float64) [][2]float64 {
		out := make([][2]float64, 30)
		for i := range out {
			f := float64(i) / 29
			out[i] = [2]float64{t0 + f*9*3600, prev + (end-prev)*f}
		}
		return out
	}
	e := &Edition{
		SchemaVersion: 2, ID: "MI-2026-11-27-O", Kind: "open", Revision: 1, Status: "published",
		PublishedAt: "2026-11-27T08:15:00Z", MarketDataAsOf: strPtr("2026-11-27T08:10:00Z"), Timezone: "Europe/Lisbon",
		Instruments: []EditionInstrument{
			{
				Symbol: "NQ=F", Name: "Nasdaq 100 futures", AssetClass: AssetFuture, Region: "US", Group: grp("us_futures"), Unit: "points", Precision: 2,
				Last: 25180.5, PreviousClose: 25030.25, Change: 150.25, ChangePct: 0.6,
				DayLow: f64Ptr(24950.1), DayHigh: f64Ptr(25210), YearLow: f64Ptr(19100.25), YearHigh: f64Ptr(26800.75), Volume: i64Ptr(412345),
			},
			{
				Symbol: "ES=F", Name: "S&P 500 futures", AssetClass: AssetFuture, Region: "US", Group: grp("us_futures"), Unit: "points", Precision: 2,
				Last: 6941.75, PreviousClose: 6914.25, Change: 27.5, ChangePct: 0.4,
				DayLow: f64Ptr(6890), DayHigh: f64Ptr(6950.2), YearLow: f64Ptr(5600.1), YearHigh: f64Ptr(7210), Volume: i64Ptr(1283004),
			},
			{
				Symbol: "^GDAXI", Name: "DAX", AssetClass: "index", Region: "DE", Group: grp("eu_open"), Unit: "points", Precision: 2,
				Last: 24655.3, PreviousClose: 24803.2, Change: -147.9, ChangePct: -0.6,
				DayLow: f64Ptr(24610.4), DayHigh: f64Ptr(24790), YearLow: f64Ptr(18820.6), YearHigh: f64Ptr(25507.79),
			},
			{Symbol: "BZ=F", Name: "Brent crude", AssetClass: "commodity", Unit: "usd_bbl", Precision: 2, Last: 89.12, PreviousClose: 89.44, Change: -0.32, ChangePct: -0.36},
		},
		Series: []EditionSeries{
			{Symbol: "NQ=F", Interval: "5m", Timezone: "America/New_York", Points: pts(25030.25, 25180.5)},
			{Symbol: "ES=F", Interval: "5m", Timezone: "America/New_York", Points: pts(6914.25, 6941.75)},
		},
		MarketSessions: sessionsFor(SlotMorning, "2026-11-27"),
		Provenance:     fallbackProvenance(),
	}
	return r, e
}

// The S3 fields reach the PDF through BuildDoc, and the image formats draw
// exactly what they drew without them. MARKET_BRIEF_EXPORT_OUT=<dir> writes
// the renders for a look.
func TestExportSnapshotMetadataRenders(t *testing.T) {
	out := os.Getenv("MARKET_BRIEF_EXPORT_OUT")
	for _, lang := range []string{LanguageEn, LanguagePtPT} {
		t.Run(lang, func(t *testing.T) {
			r, e := snapshotMorning(lang)
			d := BuildDoc(r, e, "https://www.norviq.org")
			if len(d.Earnings) != 2 || len(d.Written) != 4 || len(d.Sessions) == 0 {
				t.Fatalf("premise: earnings %d, written %q, sessions %q", len(d.Earnings), d.Written, d.Sessions)
			}
			ranged, tagged := 0, 0
			for _, c := range d.Cards {
				if c.Ranges != "" {
					ranged++
				}
				if c.Session != "" {
					tagged++
				}
			}
			if ranged != 3 || tagged != 0 {
				t.Fatalf("premise: %d ranged and %d tagged cards in %+v", ranged, tagged, d.Cards)
			}
			bare := d
			bare.Earnings, bare.Written = nil, nil
			bare.Cards = append([]export.Card(nil), d.Cards...)
			for i := range bare.Cards {
				bare.Cards[i].Ranges, bare.Cards[i].Session = "", ""
			}
			for _, f := range []export.Format{export.FormatPDF, export.FormatOG, export.FormatSocial, export.FormatStory} {
				b, _, err := export.Render(f, d)
				if err != nil {
					t.Fatal(err)
				}
				again, _, err := export.Render(f, d)
				if err != nil || !bytes.Equal(b, again) {
					t.Errorf("%s: two renders differ (err %v)", f, err)
				}
				plain, _, err := export.Render(f, bare)
				if err != nil {
					t.Fatal(err)
				}
				if same := bytes.Equal(b, plain); same == (f == export.FormatPDF) {
					t.Errorf("%s: renders the S3 fields the same as without them: %v", f, same)
				}
				if out == "" {
					continue
				}
				if err := os.MkdirAll(out, 0o750); err != nil {
					t.Fatal(err)
				}
				name := "snapshot-open-" + string(f) + "-" + lang + ".png"
				if f == export.FormatPDF {
					name = "snapshot-open-report-" + lang + ".pdf"
				}
				if err := os.WriteFile(filepath.Join(out, name), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// crossAssetEdition is docEdition with one instrument per cross-asset class
// and the 5s10s curve, as a full Close stores them.
func crossAssetEdition() *Edition {
	e := docEdition()
	row := func(sym, name, class, unit string, prec int, last, chg float64) EditionInstrument {
		return EditionInstrument{Symbol: sym, Name: name, AssetClass: class, Unit: unit, Precision: prec, Last: last, PreviousClose: last, ChangePct: chg}
	}
	e.Instruments = append(e.Instruments,
		EditionInstrument{Symbol: "^FVX", Name: "US 5-year Treasury yield", AssetClass: AssetRate, Region: "US", Unit: UnitPercent, Precision: 3, Last: 4.722, PreviousClose: 4.8, Change: -0.078, ChangePct: -1.6, ChangeBps: f64Ptr(-7.8)},
		row("DX-Y.NYB", "US dollar index", AssetFX, UnitPoints, 2, 99.41, 0.25),
		row("EURUSD=X", "EUR/USD", AssetFX, UnitFX, 4, 1.0975, -0.31),
		row("USDJPY=X", "USD/JPY", AssetFX, UnitFX, 3, 159.259, 0.44),
		row("CL=F", "WTI crude", AssetCommodity, UnitUSDBbl, 2, 84.1, -0.6),
		row("GC=F", "Gold", AssetCommodity, UnitUSDOz, 2, 3593.4, 1.2),
		row("HG=F", "Copper", AssetCommodity, UnitUSDLb, 4, 5.4335, 0.9),
		row("^VIX", "VIX", AssetVolatility, UnitPoints, 2, 21.37, 6.5),
		row("BTC-USD", "Bitcoin", AssetCrypto, UnitUSD, 0, 60657, -2.1),
		row("^N225", "Nikkei 225", AssetIndex, UnitPoints, 2, 48625.88, -2.4),
		row("^HSI", "Hang Seng", AssetIndex, UnitPoints, 2, 25835.57, -1.38),
		row("^KS11", "KOSPI", AssetIndex, UnitPoints, 2, 2711.5, 0.5),
		row("000300.SS", "CSI 300", AssetIndex, UnitPoints, 2, 3601.25, -0.2),
		row("^TWII", "Taiwan Weighted", AssetIndex, UnitPoints, 2, 22100.4, 0.1),
	)
	e.Curve = &EditionCurve{Name: "5s10s", Bps: 18.8, ChangeBps: -6.1, AsOf: "2026-11-20T21:00:00Z"}
	return e
}

func TestDocCrossAssetSections(t *testing.T) {
	type want struct{ section, name, level, change string }
	cases := map[string][]want{
		LanguageEn: {
			{"Rates", "US 10-year Treasury yield", "4.910%", "−13.9 bp"},
			{"Rates", "US 5-year Treasury yield", "4.722%", "−7.8 bp"},
			{"Rates", "US 5s10s spread", "18.8 bp", "−6.1 bp"},
			{"Currencies", "US dollar index", "99.41", "+0.25%"},
			{"Currencies", "EUR/USD", "1.0975", "−0.31%"},
			{"Currencies", "USD/JPY", "159.259", "+0.44%"},
			{"Commodities", "Brent crude", "$89.87", "+0.48%"},
			{"Commodities", "WTI crude", "$84.10", "−0.60%"},
			{"Commodities", "Gold", "$3,593.40", "+1.20%"},
			{"Commodities", "Copper", "$5.4335", "+0.90%"},
			{"Volatility", "VIX", "21.37", "+6.50%"},
			{"Crypto", "Bitcoin", "$60,657", "−2.10%"},
			{"Asia", "Nikkei 225", "48,625.88", "−2.40%"},
			{"Asia", "Hang Seng", "25,835.57", "−1.38%"},
			{"Asia", "KOSPI", "2,711.50", "+0.50%"},
			{"Asia", "CSI 300", "3,601.25", "−0.20%"},
			{"Asia", "Taiwan Weighted", "22,100.40", "+0.10%"},
		},
		LanguagePtPT: {
			{"Taxas de juro", "Yield do Tesouro dos EUA a 10 anos", "4,910%", "−13,9 p.b."},
			{"Taxas de juro", "Yield do Tesouro dos EUA a 5 anos", "4,722%", "−7,8 p.b."},
			{"Taxas de juro", "Spread 5s10s dos EUA", "18,8 p.b.", "−6,1 p.b."},
			{"Câmbio", "Índice do dólar", "99,41", "+0,25%"},
			{"Câmbio", "EUR/USD", "1,0975", "−0,31%"},
			{"Câmbio", "USD/JPY", "159,259", "+0,44%"},
			{"Matérias-primas", "Petróleo Brent", "$89,87", "+0,48%"},
			{"Matérias-primas", "Crude WTI", "$84,10", "−0,60%"},
			{"Matérias-primas", "Ouro", "$3.593,40", "+1,20%"},
			{"Matérias-primas", "Cobre", "$5,4335", "+0,90%"},
			{"Volatilidade", "VIX", "21,37", "+6,50%"},
			{"Cripto", "Bitcoin", "$60.657", "−2,10%"},
			{"Ásia", "Nikkei 225", "48.625,88", "−2,40%"},
			{"Ásia", "Hang Seng", "25.835,57", "−1,38%"},
			{"Ásia", "KOSPI", "2.711,50", "+0,50%"},
			{"Ásia", "CSI 300", "3.601,25", "−0,20%"},
			{"Ásia", "Taiwan Weighted", "22.100,40", "+0,10%"},
		},
	}
	for lang, rows := range cases {
		t.Run(lang, func(t *testing.T) {
			d := BuildDoc(docBrief(lang), crossAssetEdition(), "https://www.norviq.org")
			if len(d.CrossAsset) != len(rows) {
				t.Fatalf("%d rows, want %d: %+v", len(d.CrossAsset), len(rows), d.CrossAsset)
			}
			for i, w := range rows {
				got := d.CrossAsset[i]
				if got.Section != w.section || got.Name != w.name || got.Level != w.level || got.Change != w.change {
					t.Errorf("row %d = %+v, want %+v", i, got, w)
				}
			}
			if dir := d.CrossAsset[2].Dir; dir != DirectionDown {
				t.Errorf("curve direction %q, want down", dir)
			}
		})
	}

	// An edition with none of the new rows draws what it drew before.
	old := BuildDoc(docBrief(LanguageEn), docEdition(), "https://www.norviq.org")
	if want := []export.Row{
		{Section: "Rates", Name: "US 10-year Treasury yield", Level: "4.910%", Change: "−13.9 bp", Dir: DirectionDown},
		{Section: "Commodities", Name: "Brent crude", Level: "$89.87", Change: "+0.48%", Dir: DirectionUp},
	}; !reflect.DeepEqual(old.CrossAsset, want) {
		t.Errorf("old edition rows: %+v", old.CrossAsset)
	}
	// No curve, no spread row.
	e := crossAssetEdition()
	e.Curve = nil
	if d := BuildDoc(docBrief(LanguageEn), e, ""); len(d.CrossAsset) != 16 || d.CrossAsset[2].Section != "Currencies" {
		t.Errorf("without a curve: %+v", d.CrossAsset)
	}
}

func TestDocBitcoinNote(t *testing.T) {
	notes := map[string]string{
		LanguageEn:   "Bitcoin's move is from 00:00 UTC.",
		LanguagePtPT: "A variação da Bitcoin é desde as 00:00 UTC.",
	}
	for lang, note := range notes {
		d := BuildDoc(docBrief(lang), crossAssetEdition(), "")
		if !reflect.DeepEqual(d.MarketNotes, []string{note}) {
			t.Errorf("%s notes = %q, want %q", lang, d.MarketNotes, note)
		}
		if d := BuildDoc(docBrief(lang), docEdition(), ""); len(d.MarketNotes) != 0 {
			t.Errorf("%s: a brief with no crypto row has notes %q", lang, d.MarketNotes)
		}
	}
}

// A full Close and a full Open, with every cross-asset row, render the same
// twice and carry the six sections. MARKET_BRIEF_EXPORT_OUT=<dir> writes the
// PDFs for a look.
func TestExportFullCrossAssetRenders(t *testing.T) {
	out := os.Getenv("MARKET_BRIEF_EXPORT_OUT")
	for _, lang := range []string{LanguageEn, LanguagePtPT} {
		closeDoc := BuildDoc(docBrief(lang), crossAssetEdition(), "https://www.norviq.org")
		r, e := snapshotMorning(lang)
		for _, in := range crossAssetEdition().Instruments {
			if in.Group == nil && in.Symbol != "^TNX" && in.Symbol != "BZ=F" {
				e.Instruments = append(e.Instruments, in)
			}
		}
		e.Curve = crossAssetEdition().Curve
		openDoc := BuildDoc(r, e, "https://www.norviq.org")
		for name, d := range map[string]export.Doc{"close": closeDoc, "open": openDoc} {
			t.Run(name+"-"+lang, func(t *testing.T) {
				sections := map[string]bool{}
				for _, row := range d.CrossAsset {
					sections[row.Section] = true
				}
				if len(sections) != 6 {
					t.Fatalf("%d sections in %+v", len(sections), d.CrossAsset)
				}
				b, _, err := export.Render(export.FormatPDF, d)
				if err != nil {
					t.Fatal(err)
				}
				if again, _, err := export.Render(export.FormatPDF, d); err != nil || !bytes.Equal(b, again) {
					t.Errorf("two renders differ (err %v)", err)
				}
				if out == "" {
					return
				}
				if err := os.MkdirAll(out, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(out, "s4-"+name+"-report-"+lang+".pdf"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A missing context symbol is named, never printed as its raw ticker.
func TestDocMissingNamesEveryCatalogSymbol(t *testing.T) {
	e := &Edition{Quality: EditionQuality{Missing: []string{
		"quote:^FVX", "quote:EURUSD=X", "quote:000300.SS", "quote:BTC-USD", "quote:DX-Y.NYB", "series:^VIX",
	}}}
	want := map[string][]string{
		LanguageEn: {
			"US 5-year Treasury yield — quote", "EUR/USD — quote", "CSI 300 — quote", "Bitcoin — quote",
			"US dollar index — quote", "VIX — intraday chart",
		},
		LanguagePtPT: {
			"Yield do Tesouro dos EUA a 5 anos — cotação", "EUR/USD — cotação", "CSI 300 — cotação", "Bitcoin — cotação",
			"Índice do dólar — cotação", "VIX — gráfico intradiário",
		},
	}
	for lang, lines := range want {
		_, missing := docLines(e, lang)
		if !sameLines(missing, lines) {
			t.Errorf("%s: missing %q, want %q", lang, missing, lines)
		}
	}
	for _, in := range catalogInstruments(SlotEvening) {
		if docMissingName(in.Symbol, docStringsFor(LanguageEn)) == in.Symbol {
			t.Errorf("%s has no name", in.Symbol)
		}
	}
}

func sourceEdition() *Edition {
	e := docEdition()
	e.Sources = []EditionSource{
		{URL: "https://reuters.com/a", Title: "Stocks rally", Publisher: "reuters.com", PageAge: "2026-12-01T10:00:00Z", Via: SourceViaWebSearch},
		{URL: "https://ft.com/b", Title: "Oil slips", Publisher: "ft.com", PageAge: "3 days ago", Via: SourceViaWebSearch},
		{URL: "https://reuters.com/c", Title: "Fed minutes", Publisher: "Reuters", PublishedAt: "2026-12-02T07:10:00Z", Via: SourceViaHeadline},
		{URL: "https://example.com/d", Publisher: "example.com", Via: SourceViaModel},
	}
	return e
}

// The dates follow the export's own long-date formatter, in the edition
// timezone: "1 December 2026", not the brief's "1 Dec 2026".
func TestDocSourceList(t *testing.T) {
	want := map[string][]string{
		LanguageEn: {
			"1. Stocks rally \u2014 reuters.com \u00b7 1 December 2026",
			"2. Oil slips \u2014 ft.com",
			"3. Fed minutes \u2014 Reuters \u00b7 2 December 2026",
			"4. example.com (unverified)",
		},
		LanguagePtPT: {
			"1. Stocks rally \u2014 reuters.com \u00b7 1 de dezembro de 2026",
			"2. Oil slips \u2014 ft.com",
			"3. Fed minutes \u2014 Reuters \u00b7 2 de dezembro de 2026",
			"4. example.com (n\u00e3o verificada)",
		},
	}
	for lang, lines := range want {
		b := docBrief(lang)
		b.Items = []Item{
			{Kind: KindStory, Text: "a", SourceURL: strPtr("https://reuters.com/a")},
			{Kind: KindStory, Text: "b", SourceURL: strPtr("https://ft.com/b")},
			{Kind: KindStory, Text: "c", SourceURL: strPtr("https://reuters.com/c")},
			{Kind: KindStory, Text: "d", SourceURL: strPtr("https://example.com/d")},
		}
		d := BuildDoc(b, sourceEdition(), "")
		if len(d.SourceList) != 4 {
			t.Fatalf("%s: %d sources, want 4", lang, len(d.SourceList))
		}
		for i, s := range d.SourceList {
			if got := export.SourceLine(lang, i+1, s); got != lines[i] {
				t.Errorf("%s line %d = %q, want %q", lang, i+1, got, lines[i])
			}
		}
	}
	// An edition without sources is exactly what it was.
	plain := BuildDoc(docBrief("en"), docEdition(), "")
	if plain.SourceList != nil {
		t.Errorf("SourceList = %+v, want nil", plain.SourceList)
	}
	if !reflect.DeepEqual(plain.Sources, docSources(docBrief("en").Items)) {
		t.Errorf("Sources = %q", plain.Sources)
	}
}

// citingBrief is docBrief with one item per URL.
func citingBrief(lang string, urls ...string) Response {
	b := docBrief(lang)
	b.Items = nil
	for _, u := range urls {
		b.Items = append(b.Items, Item{Kind: KindStory, Text: "x", SourceURL: strPtr(u)})
	}
	return b
}

// Each language's PDF lists only what its own items cite.
func TestDocSourceListPerLanguage(t *testing.T) {
	en, pt := docBrief(LanguageEn), docBrief(LanguagePtPT)
	en.Items = []Item{{Kind: KindStory, Text: "x", SourceURL: strPtr("https://reuters.com/a")}}
	pt.Items = []Item{{Kind: KindStory, Text: "y", SourceURL: strPtr("https://ft.com/b")}}
	e := sourceEdition()
	if d := BuildDoc(en, e, ""); len(d.SourceList) != 1 || d.SourceList[0].Title != "Stocks rally" {
		t.Errorf("en: %+v", d.SourceList)
	}
	if d := BuildDoc(pt, e, ""); len(d.SourceList) != 1 || d.SourceList[0].Title != "Oil slips" {
		t.Errorf("pt: %+v", d.SourceList)
	}
}

func TestDocSourceListSanitizesTitles(t *testing.T) {
	title := "A\x00B\nC \U0001F600 " + strings.Repeat("word ", 150)
	e := docEdition()
	e.Sources = []EditionSource{{URL: "https://a.com/x", Title: title, Publisher: "a.com", Via: SourceViaWebSearch}}
	d := BuildDoc(citingBrief("en", "https://a.com/x"), e, "")
	if len(d.SourceList) != 1 {
		t.Fatalf("%d sources", len(d.SourceList))
	}
	got := d.SourceList[0].Title
	if n := utf8.RuneCountInString(got); n > 140 || !strings.HasSuffix(got, "\u2026") {
		t.Errorf("title has %d runes, ends %q", n, got[max(0, len(got)-6):])
	}
	if drawable(got) != got || strings.ContainsAny(got, "\x00\n\U0001F600") {
		t.Errorf("title %q has undrawable runes", got)
	}
}

// A full Close with cited sources renders the list, twice the same, and
// differently from the same edition without them. MARKET_BRIEF_EXPORT_OUT=<dir>
// writes the PDFs for a look.
func TestExportSourceListRenders(t *testing.T) {
	out := os.Getenv("MARKET_BRIEF_EXPORT_OUT")
	for _, lang := range []string{LanguageEn, LanguagePtPT} {
		t.Run(lang, func(t *testing.T) {
			e := crossAssetEdition()
			e.Sources = sourceEdition().Sources
			for i := 0; i < 8; i++ {
				e.Sources = append(e.Sources, EditionSource{
					URL: "https://example.org/p", Title: strings.Repeat("A long cited headline that wraps ", 3),
					Publisher: "example.org", PublishedAt: "2026-11-20T09:00:00Z", Via: SourceViaHeadline,
				})
			}
			d := BuildDoc(citingBrief(lang, "https://reuters.com/a", "https://ft.com/b", "https://reuters.com/c", "https://example.com/d", "https://example.org/p"), e, "https://www.norviq.org")
			b, _, err := export.Render(export.FormatPDF, d)
			if err != nil {
				t.Fatal(err)
			}
			if again, _, err := export.Render(export.FormatPDF, d); err != nil || !bytes.Equal(b, again) {
				t.Errorf("two renders differ (err %v)", err)
			}
			bare := BuildDoc(docBrief(lang), crossAssetEdition(), "https://www.norviq.org")
			if plain, _, err := export.Render(export.FormatPDF, bare); err != nil || bytes.Equal(b, plain) {
				t.Errorf("the list changes nothing (err %v)", err)
			}
			if out == "" {
				return
			}
			if err := os.MkdirAll(out, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, "s5-close-report-"+lang+".pdf"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func narrativeBrief(lang string) Response {
	r := docBrief(lang)
	why := "It weighs on the indices."
	if lang == LanguagePtPT {
		why = "Pesa nos índices."
	}
	r.Narrative = &Narrative{
		Regime: strPtr("Risk-off."),
		Read:   strPtr("The tech selloff dragged the indices."),
		Watch:  []string{"Yields above 5%."},
		Items: []NarrativeItem{
			{Kind: KindStory, Category: "rates_macro", Headline: "Yields eased", Summary: "The 10-year fell.", WhyItMatters: &why, Tickers: []string{"TNX"}, SourceURL: strPtr("https://www.reuters.com/markets/x")},
			{Kind: KindStory, Category: "bogus", Headline: "Oil rose", Summary: "Brent up.", Tickers: []string{}},
			{Kind: KindEarnings, Headline: "Walmart", Summary: "Reports early.", Tickers: []string{"WMT"}},
		},
	}
	return r
}

func TestDocNarrativeMapped(t *testing.T) {
	e := docEdition()
	e.Catalysts = []EditionCatalyst{
		{Key: "ecb", Date: "2026-12-10", Time: "14:15", Timezone: "Europe/Berlin", Source: catalystSourceCalendar},
		{Key: "earnings", Date: "2026-12-10", Timezone: "America/New_York", Symbol: "WMT", Session: SessionBeforeOpen, Source: catalystSourceEarnings},
		{Key: "boj", Date: "2026-12-10", Timezone: "Asia/Tokyo", Source: catalystSourceCalendar},
	}
	d := BuildDoc(narrativeBrief("en"), e, "https://x")
	want := &export.DocNarrative{
		Regime: "Risk-off.", Read: "The tech selloff dragged the indices.", Watch: []string{"Yields above 5%."},
		Items: []export.DocNarrativeItem{
			{Category: "Rates & macro", Headline: "Yields eased", Summary: "The 10-year fell.", Why: "It weighs on the indices.", Kind: KindStory, Tickers: []string{"TNX"}, SourceHost: "reuters.com"},
			{Headline: "Oil rose", Summary: "Brent up.", Kind: KindStory, Tickers: []string{}},
		},
	}
	if !reflect.DeepEqual(d.Narrative, want) {
		t.Fatalf("narrative %+v, want %+v", d.Narrative, want)
	}
	if d.Lead != nil || len(d.Stories) != 0 {
		t.Fatalf("a narrative brief still has a lead and stories: %+v %+v", d.Lead, d.Stories)
	}
	wantCat := []export.DocCatalyst{
		{Time: "14:15 CET", Title: "ECB rate decision", Date: "Thu 10 Dec"},
		{Title: "WMT earnings", Note: "Before the open", Date: "Thu 10 Dec"},
		{Title: "Bank of Japan rate decision", Note: "Time not fixed", Date: "Thu 10 Dec"},
	}
	if !reflect.DeepEqual(d.Catalysts, wantCat) {
		t.Fatalf("catalysts %+v, want %+v", d.Catalysts, wantCat)
	}

	pt := BuildDoc(narrativeBrief(LanguagePtPT), e, "https://x")
	if pt.Narrative.Items[0].Category != "Taxas e macro" || pt.Narrative.Items[0].Why != "Pesa nos índices." {
		t.Fatalf("pt-PT item %+v", pt.Narrative.Items[0])
	}
	if pt.Catalysts[0] != (export.DocCatalyst{Time: "14:15 CET", Title: "Decisão de taxas do BCE", Date: "qui., 10 dez."}) || pt.Catalysts[1].Note != "Antes da abertura" || pt.Catalysts[2].Note != "Hora por confirmar" {
		t.Fatalf("pt-PT catalysts %+v", pt.Catalysts)
	}
}

// The Close lists the next weekday's releases: its catalysts carry that
// date, localized, and China's release says Beijing, not the CST that reads
// as US Central.
func TestDocCatalystsCloseDateAndChinaZone(t *testing.T) {
	r := narrativeBrief(LanguageEn)
	next := nextWeekday(*r.TradingDate) // Friday 2026-11-20 -> Monday 2026-11-23
	e := docEdition()
	e.Catalysts = []EditionCatalyst{
		{Key: "china_cpi", Date: next, Time: "09:30", Timezone: "Asia/Shanghai", Source: catalystSourceCalendar},
		{Key: "ecb", Date: next, Time: "14:15", Timezone: "Europe/Berlin", Source: catalystSourceCalendar},
	}
	for lang, want := range map[string][]export.DocCatalyst{
		LanguageEn: {
			{Time: "09:30 Beijing", Title: "China CPI", Date: "Mon 23 Nov"},
			{Time: "14:15 CET", Title: "ECB rate decision", Date: "Mon 23 Nov"},
		},
		LanguagePtPT: {
			{Time: "09:30 Pequim", Title: "IPC da China", Date: "seg., 23 nov."},
			{Time: "14:15 CET", Title: "Decisão de taxas do BCE", Date: "seg., 23 nov."},
		},
	} {
		d := BuildDoc(narrativeBrief(lang), e, "https://x")
		if !reflect.DeepEqual(d.Catalysts, want) {
			t.Errorf("%s: catalysts %+v, want %+v", lang, d.Catalysts, want)
		}
	}
	for date, want := range map[string][2]string{
		"2026-11-22": {"Sun 22 Nov", "dom., 22 nov."}, "2026-05-02": {"Sat 2 May", "sáb., 2 mai."}, "bad": {"", ""},
	} {
		if en, pt := shortDate(date, LanguageEn), shortDate(date, LanguagePtPT); en != want[0] || pt != want[1] {
			t.Errorf("shortDate(%q) = %q, %q; want %q", date, en, pt, want)
		}
	}
}

func TestDocLegacyUnchanged(t *testing.T) {
	e := docEdition()
	e.Catalysts = []EditionCatalyst{{Key: "ecb", Date: "2026-12-10", Time: "14:15", Timezone: "Europe/Berlin"}}
	d := BuildDoc(docBrief("en"), e, "https://x")
	if d.Narrative != nil || len(d.Catalysts) != 0 {
		t.Fatalf("legacy brief got a narrative or catalysts: %+v %+v", d.Narrative, d.Catalysts)
	}
	if d.Lead == nil || d.Lead.Text != "Nvidia led the selloff." || len(d.Stories) != 2 {
		t.Fatalf("legacy lead and stories changed: %+v %+v", d.Lead, d.Stories)
	}
}

func TestDocMissingBareKey(t *testing.T) {
	e := docEdition()
	e.Quality.Missing = []string{MissingMovers, "quote:^HSI", "oddkey"}
	e.Quality.MissingReasons = map[string]string{MissingMovers: ReasonUnavailable}
	got := docMissing(e, docStringsFor(LanguageEn))
	if want := []string{"Large-cap movers", "Hang Seng — quote", "oddkey"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("en missing %q, want %q", got, want)
	}
	pt := docMissing(e, docStringsFor(LanguagePtPT))
	if len(pt) == 0 || pt[0] != "Maiores variações (grandes empresas)" {
		t.Fatalf("pt-PT missing %q", pt)
	}
}

func TestDocMoversFromEdition(t *testing.T) {
	mk := func(lang, headline, src string, items ...string) Response {
		r := citingBrief(lang, items...)
		r.Narrative = &Narrative{Items: []NarrativeItem{
			{Kind: KindStory, Headline: "unrelated", Summary: "x", Tickers: []string{}},
			{Kind: KindStory, Headline: headline, Summary: "x", Tickers: []string{}, SourceURL: strPtr(src)},
		}}
		return r
	}
	e := sourceEdition()
	e.Movers = &EditionMovers{
		Universe: "us_large_cap",
		Gainers:  []EditionMover{{Symbol: "NVDA", Name: "NVIDIA", Price: 182.4, ChangePct: 4.123, CatalystItem: intPtr(1)}, {Symbol: "AMD", Name: "AMD", Price: 99, ChangePct: 3}},
		Losers:   []EditionMover{{Symbol: "INTC", Name: "Intel", Price: 20.5, ChangePct: -6.2}},
	}
	en := BuildDoc(mk(LanguageEn, "Nvidia jumps", "https://ft.com/b", "https://ft.com/b"), e, "")
	want := &export.DocMovers{
		Gainers: []export.DocMover{
			{Symbol: "NVDA", Name: "NVIDIA", Price: "182.40", Change: "+4.12%", Catalyst: "Nvidia jumps", SourceNo: 1},
			{Symbol: "AMD", Name: "AMD", Price: "99.00", Change: "+3.00%"},
		},
		Losers: []export.DocMover{{Symbol: "INTC", Name: "Intel", Price: "20.50", Change: "−6.20%"}},
	}
	if !reflect.DeepEqual(en.Movers, want) {
		t.Fatalf("en movers %+v, want %+v", en.Movers, want)
	}
	// pt-PT: its own headline, and the position in its own (longer) list.
	pt := BuildDoc(mk(LanguagePtPT, "A Nvidia sobe", "https://reuters.com/c", "https://reuters.com/a", "https://reuters.com/c"), e, "")
	g := pt.Movers.Gainers[0]
	if g.Catalyst != "A Nvidia sobe" || g.SourceNo != 2 || g.Price != "182,40" || g.Change != "+4,12%" {
		t.Fatalf("pt-PT gainer %+v", g)
	}
	// Without movers, or with none listed, the doc has none.
	e.Movers = &EditionMovers{}
	if d := BuildDoc(docBrief(LanguageEn), e, ""); d.Movers != nil {
		t.Errorf("empty movers drew %+v", d.Movers)
	}
}

// Movers are FMP figures, the market data are Yahoo's: the PDF says so, and
// only when movers are drawn.
func TestDocMoversDataNote(t *testing.T) {
	notes := map[string]string{
		LanguageEn:   "Large-cap movers: the 150 largest US companies in the S&P 500, Yahoo Finance prices.",
		LanguagePtPT: "Maiores variações: 150 maiores empresas dos EUA no S&P 500, preços Yahoo Finance.",
	}
	for lang, note := range notes {
		mk := func(withMovers bool) *export.Doc {
			r := citingBrief(lang)
			r.Narrative = &Narrative{Items: []NarrativeItem{}}
			e := sourceEdition()
			if withMovers {
				e.Movers = &EditionMovers{Gainers: []EditionMover{{Symbol: "NVDA", Name: "NVIDIA", Price: 182.4, ChangePct: 4.1}}}
			}
			d := BuildDoc(r, e, "")
			return &d
		}
		if d := mk(true); !slices.Contains(d.MarketNotes, note) {
			t.Errorf("%s notes = %q, want %q", lang, d.MarketNotes, note)
		}
		if d := mk(false); slices.Contains(d.MarketNotes, note) {
			t.Errorf("%s: note without movers: %q", lang, d.MarketNotes)
		}
	}
}
