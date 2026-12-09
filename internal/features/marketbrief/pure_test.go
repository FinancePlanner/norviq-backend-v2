package marketbrief

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/earnings"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/newsprovider"
	"norviq-api/internal/platform/yahoochart"
)

var testNow = time.Unix(1_791_500_000, 0).UTC()

func ptr[T any](v T) *T { return &v }

func quote(symbol string, price, previous float64) yahoochart.Quote {
	return yahoochart.Quote{Symbol: symbol, Price: price, PreviousClose: previous, MarketTime: testNow}
}

// MARK: - MarketBriefFormatterTests

func TestLevels(t *testing.T) {
	cases := []struct {
		v    float64
		lang string
		want string
	}{
		{25032.36, LanguagePtPT, "25.032"},
		{25032.36, LanguageEn, "25,032"},
		{1_234_567, LanguageEn, "1,234,567"},
		{7698.4, LanguagePtPT, "7.698"},
		{104.1, LanguagePtPT, "104,10"},
		{104.1, LanguageEn, "104.10"},
		{5.231, LanguageEn, "5.23"},
	}
	for _, c := range cases {
		if got := formatLevel(c.v, c.lang); got != c.want {
			t.Errorf("%v %s: %s, want %s", c.v, c.lang, got, c.want)
		}
	}
}

func TestPercentsAndDirection(t *testing.T) {
	if formatPercent(-0.774, LanguagePtPT) != "0,77%" || formatPercent(-0.774, LanguageEn) != "0.77%" || formatPercent(1.156, LanguagePtPT) != "1,16%" {
		t.Fatal("percent")
	}
	if direction(-0.774) != DirectionDown || direction(0.006) != DirectionUp || direction(-0.004) != DirectionFlat {
		t.Fatal("direction")
	}
	if formatNumber(-0.001, 2, LanguageEn) != "0.00" || formatNumber(-1.5, 2, LanguageEn) != "-1.50" {
		t.Fatal("sign")
	}
}

func TestTone(t *testing.T) {
	if tone([]float64{-0.77, -0.94, -1.15}) != DirectionDown || tone([]float64{0.4, 0.2}) != DirectionUp ||
		tone([]float64{0.1, -0.1}) != DirectionFlat || tone(nil) != DirectionFlat {
		t.Fatal("tone")
	}
}

func TestMorningGroups(t *testing.T) {
	groups := formatGroups(SlotMorning, []yahoochart.Quote{quote("NQ=F", 31243, 31403), quote("^GDAXI", 25032, 25226)}, LanguagePtPT)
	if len(groups) != 2 || groups[0].ID != "eu_open" || groups[1].ID != "us_futures" {
		t.Fatalf("%+v", groups)
	}
	row := groups[0].Rows[0]
	if len(groups[0].Rows) != 1 || row.Name != "DAX" || row.Level != "25.032" || row.ChangePercent != "0,77%" || row.Direction != DirectionDown {
		t.Fatalf("%+v", row)
	}
	if groups[0].Title != "Abertura europeia negativa" || groups[1].Title != "Futuros americanos negativos" {
		t.Fatalf("%+v", groups)
	}
	usOnly := formatGroups(SlotMorning, []yahoochart.Quote{quote("ES=F", 7830, 7877)}, LanguageEn)
	if len(usOnly) != 1 || usOnly[0].ID != "us_futures" || usOnly[0].Title != "US futures lower" {
		t.Fatalf("%+v", usOnly)
	}
}

func TestContextNeverRows(t *testing.T) {
	if g := formatGroups(SlotMorning, []yahoochart.Quote{quote("BZ=F", 104, 100)}, LanguageEn); len(g) != 0 {
		t.Fatalf("%+v", g)
	}
}

func TestLanguageResolution(t *testing.T) {
	for raw, want := range map[string]string{"pt-PT": LanguagePtPT, "pt": LanguagePtPT, "PT-pt": LanguagePtPT, "pt-BR": LanguagePtPT, "de": LanguageEn, "": LanguageEn} {
		if got := ResolveLanguage(&raw); got != want {
			t.Errorf("%q: %s", raw, got)
		}
	}
	if padded := " pt\n"; ResolveLanguage(&padded) != LanguagePtPT {
		t.Fatal("padded")
	}
	if ResolveLanguage(nil) != LanguageEn {
		t.Fatal("nil")
	}
}

// MARK: - MarketBriefScheduleTests

func at(t *testing.T, iso string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func checkDue(t *testing.T, iso string, want *Due) {
	t.Helper()
	got, ok := DueSlot(at(t, iso))
	if want == nil {
		if ok {
			t.Errorf("%s: %+v, want none", iso, got)
		}
		return
	}
	if !ok || got != *want {
		t.Errorf("%s: %+v %v, want %+v", iso, got, ok, *want)
	}
}

func TestSchedule(t *testing.T) {
	// Winter (WET): morning opens at 08:25 UTC.
	checkDue(t, "2026-03-27T08:15:00Z", nil)
	checkDue(t, "2026-03-27T08:25:00Z", &Due{"2026-03-27", SlotMorning})
	// Summer (WEST): morning opens at 07:25 UTC.
	checkDue(t, "2026-07-01T07:15:00Z", nil)
	checkDue(t, "2026-07-01T07:25:00Z", &Due{"2026-07-01", SlotMorning})
	// Either side of the October change.
	checkDue(t, "2026-10-23T21:29:00Z", nil)
	checkDue(t, "2026-10-23T21:30:00Z", &Due{"2026-10-23", SlotEvening})
	checkDue(t, "2026-10-26T08:15:00Z", nil)
	checkDue(t, "2026-10-26T08:25:00Z", &Due{"2026-10-26", SlotMorning})
	// A late boot still catches the morning; noon closes it.
	checkDue(t, "2026-10-07T10:59:00Z", &Due{"2026-10-07", SlotMorning})
	checkDue(t, "2026-10-07T11:00:00Z", nil)
	// Evening runs to local midnight and belongs to that Lisbon date.
	checkDue(t, "2026-10-08T22:59:00Z", &Due{"2026-10-08", SlotEvening})
	checkDue(t, "2026-10-08T23:00:00Z", nil)
	// Weekends never run.
	checkDue(t, "2026-10-10T09:00:00Z", nil)
	checkDue(t, "2026-10-11T21:45:00Z", nil)
	if d := LocalDate(at(t, "2026-10-08T23:30:00Z")); d != "2026-10-09" {
		t.Fatal(d)
	}
}

// MARK: - MarketBriefValidatorTests

// hl is a morning highlight under a number-free headline.
func hl(summary string) enDraftItem {
	return enDraftItem{Kind: KindHighlight, Headline: "Note", Summary: summary}
}

var enFiller = []enDraftItem{hl("Europe opens cautious."), hl("Investors watch the Fed."), hl("Oil in focus.")}

// enWith is a draft of the given items, then the filler.
func enWith(items ...enDraftItem) enDraft {
	return enDraft{Greeting: ptr("Good morning,"), Items: append(items, enFiller...)}
}

func TestValidateDraftGrounding(t *testing.T) {
	grounded := []float64{25032.36, 0.77}
	out, err := validateDraft(enWith(hl("The DAX falls 0.77% to 25,032 points.")), SlotMorning, grounded, grounded, nil, nil)
	if err != nil || len(out.Items) != 4 || out.Dropped != 0 {
		t.Fatalf("grounded: %+v %v", out, err)
	}
	out, err = validateDraft(enWith(hl("Brent trades near $104.50.")), SlotMorning, grounded, grounded, nil, nil)
	if err != nil || len(out.Items) != 3 || out.Dropped != 1 || out.Ungrounded != 1 {
		t.Fatalf("invented: %+v %v", out, err)
	}
	sourced := hl("Brent near $104.50.")
	sourced.SourceURL = ptr("https://www.reuters.com/markets/oil")
	out, err = validateDraft(enWith(sourced), SlotMorning, nil, nil, nil, nil)
	if err != nil || out.Dropped != 0 || out.Items[0].SourceURL == nil || *out.Items[0].SourceURL != "https://www.reuters.com/markets/oil" ||
		*out.Narrative.Items[0].SourceURL != "https://www.reuters.com/markets/oil" {
		t.Fatalf("sourced: %+v %v", out, err)
	}
	httpSource := hl("Brent near $104.50.")
	httpSource.SourceURL = ptr("http://example.com/x")
	if out, _ := validateDraft(enWith(httpSource), SlotMorning, nil, nil, nil, nil); out.Dropped != 1 {
		t.Fatalf("http source: %+v", out)
	}
}

func TestValidateDraftTickersCapsGreeting(t *testing.T) {
	tick := hl("$NVDA and $BRK.B lead.")
	tick.Tickers = []string{"$nvda", "NVDA", "BRK.B", "TOOLONGX", "1AB"}
	out, err := validateDraft(enWith(tick), SlotMorning, nil, nil, nil, nil)
	if err != nil || !reflect.DeepEqual(out.Items[0].Tickers, []string{"NVDA", "BRK.B"}) || !reflect.DeepEqual(out.Narrative.Items[0].Tickers, []string{"NVDA", "BRK.B"}) {
		t.Fatalf("%+v %v", out, err)
	}
	if !reflect.DeepEqual(out.Items[1].Tickers, []string{}) || !reflect.DeepEqual(out.Narrative.Items[1].Tickers, []string{}) {
		t.Fatal("absent tickers must be []")
	}
	many := make([]enDraftItem, 12)
	for i := range many {
		many[i] = hl("Line.")
	}
	if out, _ := validateDraft(enDraft{Items: many}, SlotMorning, nil, nil, nil, nil); len(out.Items) != 10 {
		t.Fatal(len(out.Items))
	}
	for i := range many {
		many[i] = enDraftItem{Kind: KindStory, Headline: "Story", Summary: "Story."}
	}
	if out, _ := validateDraft(enDraft{Items: many}, SlotEvening, nil, nil, nil, nil); len(out.Items) != 8 {
		t.Fatal(len(out.Items))
	}
	if out, _ := validateDraft(enDraft{Greeting: ptr("  "), Items: enFiller}, SlotMorning, nil, nil, nil, nil); out.Greeting != nil {
		t.Fatal("blank greeting")
	}
}

func TestValidateDraftWholeNumbers(t *testing.T) {
	out, err := validateDraft(enWith(hl("DAX at 24150."), hl("DAX near 25032."), hl("Europe fell 2%."), hl("Europe fell 1%.")),
		SlotMorning, []float64{25032.36, 0.77}, []float64{25032.36, 0.77}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, it := range out.Narrative.Items {
		kept[it.Summary] = true
	}
	if !kept["DAX near 25032."] || !kept["Europe fell 1%."] || kept["DAX at 24150."] || kept["Europe fell 2%."] {
		t.Fatalf("%v", kept)
	}
}

func TestValidateDraftOfflineSources(t *testing.T) {
	evil, listed := hl("Brent near $104.50."), hl("Exports fell 0.8%.")
	evil.SourceURL, listed.SourceURL = ptr("https://evil.example/x"), ptr("https://example.com/34")
	out, err := validateDraft(enWith(evil, listed), SlotMorning, nil, nil, newSourceIndex(nil, []FactHeadline{{URL: ptr("https://example.com/34")}}), nil)
	if err != nil || out.Dropped != 1 || out.Unlisted != 1 || out.Items[0].SourceURL == nil || *out.Items[0].SourceURL != "https://example.com/34" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestHTTPSURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		" https://example.com/a ": true, "https://example.com": true, "HTTPS://example.com": false,
		"http://example.com": false, "https://": false, "https:///path": false, "not a url": false,
	} {
		if got := httpsURL(&raw) != nil; got != ok {
			t.Errorf("%q: %v", raw, got)
		}
	}
}

// MARK: - MarketBriefPromptTests

func testFacts() Facts {
	news := func(headline string, hoursAgo float64) newsprovider.Item {
		return newsprovider.Item{
			Headline: headline, Source: ptr("Reuters"), URL: ptr(fmt.Sprintf("https://example.com/%d", len(headline))),
			PublishedAt: testNow.Add(-time.Duration(hoursAgo * float64(time.Hour))),
		}
	}
	return buildFacts(SlotMorning, "2026-10-08",
		[]yahoochart.Quote{{Symbol: "^GDAXI", Price: 25032.36, PreviousClose: 25226.6, MarketTime: testNow}},
		[]newsprovider.Item{news("German exports fell 0.8% in August", 2), news("Old story", 30)},
		[]earnings.ItemResponse{{Date: ptr("2026-10-08"), EpsEstimate: ptr(2.26), Hour: ptr("bmo"), Symbol: ptr("PEP")}},
		nil, testNow)
}

func TestBuildsFacts(t *testing.T) {
	f := testFacts()
	want := []FactQuote{{Symbol: "^GDAXI", Name: "DAX", Price: 25032.36, PreviousClose: 25226.6, ChangePercent: -0.77}}
	if !reflect.DeepEqual(f.Quotes, want) {
		t.Fatalf("%+v", f.Quotes)
	}
	if len(f.Headlines) != 1 || f.Headlines[0].Title != "German exports fell 0.8% in August" || len(f.Earnings) != 1 || f.Earnings[0].Symbol != "PEP" {
		t.Fatalf("%+v", f)
	}
}

func TestGroundedNumbers(t *testing.T) {
	grounded := testFacts().GroundedNumbers()
	for _, want := range []float64{25032.36, 0.77, 2.26, 0.8, 25226.6} {
		found := false
		for _, g := range grounded {
			found = found || g == want
		}
		if !found {
			t.Errorf("missing %v in %v", want, grounded)
		}
	}
	rev := buildFacts(SlotMorning, "2026-10-08", nil, nil, []earnings.ItemResponse{{RevenueEstimate: ptr(40_500_000_000.0), Symbol: ptr("PEP")}}, nil, testNow).GroundedNumbers()
	if !reflect.DeepEqual(rev, []float64{40_500_000_000, 40.5, 40500}) {
		t.Fatal(rev)
	}
}

func readings(text string) [][]float64 {
	out := [][]float64{}
	for _, tok := range numberTokens(text) {
		out = append(out, tok.readings)
	}
	return out
}

func TestNumberTokens(t *testing.T) {
	tokens := numberTokens("DAX 25.032, caiu 0,77% em 2027 com 6 clientes") //nolint:misspell // Portuguese, from the Swift test
	if len(tokens) != 2 || !reflect.DeepEqual(tokens[0].readings, []float64{25.032, 25032}) || !reflect.DeepEqual(tokens[1].readings, []float64{77, 0.77}) {
		t.Fatalf("%+v", tokens)
	}
	cases := map[string][][]float64{
		"DAX at 24150":                           {{24150}},
		"fell 2% today":                          {{2}},
		"a $40B deal":                            {{40}},
		"DAX a 24 150 pontos":                    {{24150}},
		"em 2027 com 6 clientes e 36 fábricas":   {}, //nolint:misspell // Portuguese, from the Swift test
		"1 234 5678":                             {{1234}, {5678}},
		"24 1500 points":                         {{1500}},
		"up 3 % and €5 and $ 7":                  {{3}, {5}},
		"S&P 500 and CAC 40 rose":                {},
		"index 1.234.567,89":                     {{1234567.89}},
		"years 1900 and 2100, levels 1899, 2101": {{1899}, {2101}},
	}
	for text, want := range cases {
		if got := readings(text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestPromptMessages(t *testing.T) {
	web, err := promptMessages(testFacts(), true)
	if err != nil {
		t.Fatal(err)
	}
	offline, _ := promptMessages(testFacts(), false)
	if len(web) != 2 || web[0].Role != "system" || web[1].Role != "user" || web[0].ContentString() != writePrompt || offline[0].ContentString() != writePrompt {
		t.Fatalf("%+v", web)
	}
	user := web[1].ContentString()
	if !strings.Contains(user, `"tradingDate":"2026-10-08"`) || !strings.HasPrefix(user, "Use web search for today's market news. Set sourceUrl to the exact URL of a search result you used, or a headline url from FACTS; never write any other URL.") {
		t.Fatal(user)
	}
	off := offline[1].ContentString()
	if !strings.Contains(off, "Web search is unavailable") || !strings.Contains(off, "at most 5 items") || !strings.Contains(off, "under 300 characters") ||
		strings.Contains(off, "per language") {
		t.Fatal(off)
	}
	// JSONEncoder(.sortedKeys): keys sorted, slashes escaped.
	if !strings.Contains(user, `SERVER-SELECTED FACTS:`+"\n"+`{"catalysts":[{"date":"2026-10-08","timezone":"America\/New_York","title":"PEP earnings"}],"earnings":[{"epsEstimate":2.26,"hour":"bmo","symbol":"PEP"}],"headlines":[{"publishedAt":"2026-10-08T20:53:20Z","source":"Reuters","title":"German exports fell 0.8% in August","url":"https:\/\/example.com\/34"}],"quotes":[{"changePercent":-0.77,"name":"DAX","previousClose":25226.6,"price":25032.36,"symbol":"^GDAXI"}],"slot":"morning","tradingDate":"2026-10-08"}`) {
		t.Fatal(user)
	}
	for _, m := range append(web, offline...) {
		if m.Role == "assistant" {
			t.Fatal("no assistant prefill")
		}
	}
}

// MARK: - MarketBriefGeneratorTests

type stubQuotes []yahoochart.Quote

func (s stubQuotes) Quotes(_ context.Context, symbols []string, _ time.Time) []yahoochart.Quote {
	out := []yahoochart.Quote{}
	for _, q := range s {
		for _, sym := range symbols {
			if q.Symbol == sym {
				out = append(out, q)
			}
		}
	}
	return out
}

type stubCalendar struct{ items []earnings.ItemResponse }

func (s stubCalendar) Fetch(context.Context, earnings.Query) ([]earnings.ItemResponse, error) {
	return s.items, nil
}

// fakeClock is a clock that moves only when told to.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// scriptedClient replies in order and records every message list. With a
// clock, each call moves it on by took.
type scriptedClient struct {
	mu      sync.Mutex
	replies []any // string content, a whole ai.Message, or error
	calls   [][]ai.Message
	formats []string
	clock   *fakeClock
	took    time.Duration
}

func (s *scriptedClient) Chat(_ context.Context, messages []ai.Message, _ []ai.Tool, responseFormat string) (ai.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, messages)
	s.formats = append(s.formats, responseFormat)
	if s.clock != nil {
		s.clock.advance(s.took)
	}
	if len(s.replies) == 0 {
		return ai.Message{}, errors.New("bad gateway")
	}
	r := s.replies[0]
	s.replies = s.replies[1:]
	if err, ok := r.(error); ok {
		return ai.Message{}, err
	}
	if m, ok := r.(ai.Message); ok {
		return m, nil
	}
	return ai.Text("assistant", r.(string)), nil
}

// enItemJSON is one structured English item; an empty url is null.
func enItemJSON(headline, summary, url string) string {
	source := "null"
	if url != "" {
		source = fmt.Sprintf("%q", url)
	}
	return fmt.Sprintf(`{"kind":"highlight","category":"equities","headline":%q,"summary":%q,"whyItMatters":null,"tickers":[],"sourceUrl":%s}`, headline, summary, source)
}

// lineItems is n plain items, "Line 1" to "Line n".
func lineItems(n int) []string {
	items := make([]string, n)
	for i := range items {
		items[i] = enItemJSON(fmt.Sprintf("Line %d", i+1), fmt.Sprintf("Line %d of the brief.", i+1), "")
	}
	return items
}

// enDraftOf is a structured English draft with every analysis field.
func enDraftOf(items ...string) string {
	return `{"greeting":"Good morning,","regime":"Calm tape.","read":"A quiet session.","watch":["If the DAX holds, calm persists."],"items":[` +
		strings.Join(items, ",") + `]}`
}

func draftJSON(count int) string { return enDraftOf(lineItems(max(count, 1))...) }

var testDue = Due{TradingDate: "2026-10-08", Slot: SlotMorning}

func newGenerator(quotes []yahoochart.Quote, web *scriptedClient, fallback *scriptedClient) *LLMGenerator {
	g := &LLMGenerator{
		Quotes: stubQuotes(quotes), Earnings: stubCalendar{}, WebModel: DefaultModel,
		Fallback: func() ai.ChatClient { return fallback }, Now: func() time.Time { return testNow },
		Logger:           slog.New(slog.DiscardHandler),
		TranslateClients: []TranslateRung{{Client: &echoTranslator{}, Model: "test-translate"}},
	}
	if web != nil {
		g.WebClient = web
	}
	return g
}

var daxQuote = yahoochart.Quote{Symbol: "^GDAXI", Price: 25032.36, PreviousClose: 25226.6, MarketTime: testNow}

func TestGeneratorWebSuccess(t *testing.T) {
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	fallback := &scriptedClient{}
	brief, err := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback).Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	if brief.Model != DefaultModel || len(brief.Responses) != 2 || brief.Responses[0].Language != "en" || brief.Responses[1].Language != "pt-PT" {
		t.Fatalf("%+v", brief)
	}
	for _, r := range brief.Responses {
		if r.Degraded || len(r.Items) != 5 || *r.GeneratedAt != "2026-10-08T22:53:20Z" || !r.Enabled {
			t.Fatalf("%+v", r)
		}
	}
	pt := brief.Responses[1]
	if pt.Groups[0].Rows[0].Level != "25.032" || *pt.Greeting != "Good morning," || *pt.TradingDate != "2026-10-08" || *pt.Slot != SlotMorning {
		t.Fatalf("%+v", pt)
	}
	if len(fallback.calls) != 0 || !strings.Contains(web.calls[0][1].ContentString(), "Use web search") || web.formats[0] != "json_object" {
		t.Fatal("web call")
	}
}

func TestGeneratorFallbacks(t *testing.T) {
	// Web failure falls back without web search, degraded.
	web := &scriptedClient{replies: []any{errors.New("payment required")}}
	fallback := &scriptedClient{replies: []any{draftJSON(5)}}
	brief, err := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback).Generate(context.Background(), testDue)
	if err != nil || brief.Model != "fallback-chain" || !brief.Responses[0].Degraded || !brief.Responses[1].Degraded {
		t.Fatalf("%+v %v", brief, err)
	}
	if !strings.Contains(fallback.calls[0][1].ContentString(), "Web search is unavailable") {
		t.Fatal("fallback prompt")
	}
	// A web draft that fails validation also falls back.
	web = &scriptedClient{replies: []any{draftJSON(2)}}
	fallback = &scriptedClient{replies: []any{draftJSON(5)}}
	if brief, err := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback).Generate(context.Background(), testDue); err != nil || !brief.Responses[0].Degraded {
		t.Fatalf("%+v %v", brief, err)
	}
	// No web client goes straight to the fallback.
	fallback = &scriptedClient{replies: []any{draftJSON(5)}}
	if brief, err := newGenerator([]yahoochart.Quote{daxQuote}, nil, fallback).Generate(context.Background(), testDue); err != nil || !brief.Responses[0].Degraded || len(fallback.calls) != 1 {
		t.Fatalf("%+v %v", brief, err)
	}
	// Both failing throws.
	web = &scriptedClient{replies: []any{"no json here"}}
	fallback = &scriptedClient{replies: []any{errors.New("bad gateway")}}
	if _, err := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback).Generate(context.Background(), testDue); err == nil {
		t.Fatal("want error")
	}
	// No fresh quotes still produces a text-only brief.
	web = &scriptedClient{replies: []any{draftJSON(5)}}
	brief, err = newGenerator(nil, web, &scriptedClient{}).Generate(context.Background(), testDue)
	if err != nil || len(brief.Responses[0].Groups) != 0 || brief.Responses[0].Groups == nil || len(brief.Responses[0].Items) != 5 {
		t.Fatalf("%+v %v", brief, err)
	}
}

func TestCurrentQuotesOnly(t *testing.T) {
	// Good Friday 2026-04-03 (WEST): European markets shut, CME open.
	goodFriday := Due{TradingDate: "2026-04-03", Slot: SlotMorning}
	quotes := []yahoochart.Quote{
		{Symbol: "^GDAXI", Price: 1, PreviousClose: 1, MarketTime: at(t, "2026-04-02T15:30:00Z")},
		{Symbol: "^FCHI", Price: 1, PreviousClose: 1, MarketTime: at(t, "2026-04-03T06:55:00Z")},
		{Symbol: "^STOXX50E", Price: 1, PreviousClose: 1, MarketTime: at(t, "2026-04-03T07:05:00Z")},
		{Symbol: "NQ=F", Price: 1, PreviousClose: 1, MarketTime: at(t, "2026-04-03T07:00:00Z")},
		{Symbol: "^N225", Price: 1, PreviousClose: 1, MarketTime: at(t, "2026-04-02T06:30:00Z")},
	}
	var kept []string
	keptQuotes, _ := currentQuotes(quotes, goodFriday)
	for _, q := range keptQuotes {
		kept = append(kept, q.Symbol)
	}
	if !reflect.DeepEqual(kept, []string{"^STOXX50E", "NQ=F", "^N225"}) {
		t.Fatal(kept)
	}
}

// MARK: - push message (MarketBriefNotificationsTests.message)

func fixture(slot, language string) Response {
	date := "2026-10-08"
	greeting := "Good morning,"
	if language != "en" {
		greeting = "Bom dia,"
	}
	kind := KindHighlight
	if slot == SlotEvening {
		kind = KindStory
	}
	return Response{
		Enabled: true, TradingDate: &date, Slot: &slot, Language: language, Greeting: &greeting,
		Groups: []QuoteGroup{}, Items: []Item{{Kind: kind, Text: "Line for " + language + ".", Tickers: []string{}}},
		GeneratedAt: ptr("2026-10-08T07:15:00Z"),
	}
}

func TestPushMessage(t *testing.T) {
	m, ok := pushMessage(fixture(SlotMorning, "pt-PT"))
	if !ok || m.Title != "Briefing da manhã" || m.Body != "Line for pt-PT." || m.Payload["deepLink"] != "financeplan://market/brief?slot=morning&date=2026-10-08" {
		t.Fatalf("%+v", m)
	}
	long := fixture(SlotEvening, "en")
	long.Items[0].Text = strings.Repeat("a", 400)
	m, ok = pushMessage(long)
	if !ok || m.Title != "Market close recap" || len([]rune(m.Body)) != pushMaxBodyLength || !strings.HasSuffix(m.Body, "…") {
		t.Fatalf("%+v", m)
	}
	if _, ok := pushMessage(emptyResponse("en", true)); ok {
		t.Fatal("empty brief has no push")
	}
	pt := fixture(SlotEvening, "pt")
	if m, _ := pushMessage(pt); m.Title != "Resumo do fecho" {
		t.Fatal(m.Title)
	}
	if m, _ := pushMessage(fixture(SlotMorning, "en")); m.Title != "Morning market brief" || m.Category != "MARKET_BRIEF" || m.ThreadID != "market-brief" {
		t.Fatalf("%+v", m)
	}
}

// MARK: - payload

func TestPayloadRoundTrip(t *testing.T) {
	r := fixture(SlotMorning, "en")
	r.Items = append(r.Items, Item{Kind: KindHighlight, Text: "x/y", Tickers: []string{"A"}, SourceURL: ptr("https://e.com/a")})
	r.Groups = []QuoteGroup{{ID: "eu_open", Title: "T", Tone: DirectionDown, Rows: []QuoteRow{{Symbol: "^GDAXI", Flag: "🇩🇪", Name: "DAX", Level: "1", ChangePercent: "0.10%", Direction: DirectionDown}}}}
	payload, err := encodePayload(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"degraded":false,"enabled":true,"generatedAt":"2026-10-08T07:15:00Z","greeting":"Good morning,",` +
		`"groups":[{"id":"eu_open","rows":[{"changePercent":"0.10%","direction":"down","flag":"🇩🇪","level":"1","name":"DAX","symbol":"^GDAXI"}],"title":"T","tone":"down"}],` +
		`"items":[{"kind":"highlight","text":"Line for en.","tickers":[]},{"kind":"highlight","sourceUrl":"https:\/\/e.com\/a","text":"x\/y","tickers":["A"]}],` +
		`"language":"en","slot":"morning","tradingDate":"2026-10-08"}`
	if payload != want {
		t.Fatalf("payload\n%s\nwant\n%s", payload, want)
	}
	back, err := decodePayload(payload)
	if err != nil || !reflect.DeepEqual(back, r) {
		t.Fatalf("%+v %v", back, err)
	}
}

func TestPayloadRoundTripsNarrative(t *testing.T) {
	r := fixture(SlotMorning, "en")
	r.Narrative = &Narrative{
		Regime: ptr("Calm tape."), Read: ptr("A quiet session."), Watch: []string{"If X, Y."},
		Items: []NarrativeItem{{Kind: KindHighlight, Category: "equities", Headline: "H", Summary: "S", WhyItMatters: ptr("W"), Tickers: []string{"NVDA"}, SourceURL: ptr("https://e.com/a")}},
	}
	payload, err := encodePayload(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := decodePayload(payload)
	if err != nil || !reflect.DeepEqual(back, r) {
		t.Fatalf("%+v %v", back.Narrative, err)
	}
	// A narrative the decoder cannot read is dropped, never fatal.
	bad := `{"enabled":true,"language":"en","degraded":false,"groups":[],"items":[],"narrative":{"items":7}}`
	if got, err := decodePayload(bad); err != nil || got.Narrative != nil {
		t.Fatalf("%+v %v", got.Narrative, err)
	}
}

func TestPayloadDecodeIsLossy(t *testing.T) {
	raw := `{"enabled":true,"language":"en","degraded":false,"groups":[{"id":"g","title":"t","tone":"sideways","rows":[]}],` +
		`"items":[{"kind":"poem","text":"x","tickers":[]},{"kind":"story","text":"kept","tickers":[]},{"kind":"story","text":"no tickers"}],` +
		`"previous":{"slot":"noon","tradingDate":"x"}}`
	r, err := decodePayload(raw)
	if err != nil || len(r.Items) != 1 || r.Items[0].Text != "kept" || r.Groups[0].Tone != DirectionFlat || r.Previous != nil {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{`{}`, `{"enabled":true,"language":"en","degraded":false,"groups":[],"items":[],"slot":"noon"}`, `[]`} {
		if _, err := decodePayload(bad); err == nil {
			t.Errorf("%s: want error", bad)
		}
	}
}

func TestGeneratorClaudeWebFirstThenOnline(t *testing.T) {
	// A Claude draft that fails validation still gets the :online attempt,
	// labeled with the model that wrote it.
	claude := &scriptedClient{replies: []any{draftJSON(2)}}
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	fallback := &scriptedClient{}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, "claude-haiku-5-5+web_search"
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil || brief.Model != DefaultModel || brief.Responses[0].Degraded || len(claude.calls) != 1 || len(fallback.calls) != 0 {
		t.Fatalf("%+v %v", brief, err)
	}
	// Claude succeeding is used directly.
	claude = &scriptedClient{replies: []any{draftJSON(5)}}
	web = &scriptedClient{}
	g = newGenerator([]yahoochart.Quote{daxQuote}, web, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, "claude-haiku-5-5+web_search"
	if brief, err := g.Generate(context.Background(), testDue); err != nil || brief.Model != "claude-haiku-5-5+web_search" || len(web.calls) != 0 {
		t.Fatalf("%+v %v", brief, err)
	}
}

func TestSystemPromptSessionsRule(t *testing.T) {
	for _, want := range []string{
		"8. FACTS.sessions lists markets that are closed or on a shortened session today:",
		"NQ=F and ES=F are futures",
		"Never state trading hours",
		"today's closed or shortened markets (sessions)",
		"25 minutes after the European open",
		"changePercent in FACTS is measured from 00:00 UTC, so never call it a 24-hour or daily move",
	} {
		if !strings.Contains(writePrompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(writePrompt, "15 minutes after the European open") {
		t.Error("stale slot wording")
	}
}

const claudeWebLabel = "claude-haiku-5-5+web_search"

// draftDroppingOneEnglishItem is a valid draft that also carries one item
// with a number no fact grounds.
func draftDroppingOneEnglishItem() string {
	return draftWithEnglishExtras(enItemJSON("Oil", "Brent trades near $104.50.", ""))
}

// provenanceOf fails the test unless the brief has an edition with
// provenance.
func provenanceOf(t *testing.T, brief GeneratedBrief) *EditionProvenance {
	t.Helper()
	if brief.Edition == nil {
		t.Fatal("no edition")
	}
	if brief.Edition.Provenance == nil {
		t.Fatal("edition has no provenance")
	}
	return brief.Edition.Provenance
}

func TestProvenanceRecordsFallback(t *testing.T) {
	clock := &fakeClock{now: testNow}
	// The provider's text rides along on the error; it must never be stored.
	rateLimited := fmt.Errorf("upstream said sk-ant-secret quota detail: %w", &ai.UpstreamError{Status: 429})
	claude := &scriptedClient{replies: []any{rateLimited}, clock: clock, took: 1200 * time.Millisecond}
	fallback := &scriptedClient{replies: []any{draftDroppingOneEnglishItem()}, clock: clock, took: 800 * time.Millisecond}
	g := newGenerator([]yahoochart.Quote{daxQuote}, nil, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	g.Now = clock.Now
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	prov := provenanceOf(t, brief)
	want := []ProvenanceAttempt{
		{Model: claudeWebLabel, Outcome: AttemptFailed, Error: "429_rate_limited", DurationMs: 1200},
		{Model: fallbackModelLabel, Outcome: AttemptOK, DurationMs: 800},
		{Stage: StageTranslate, Model: "test-translate", Outcome: AttemptOK},
	}
	if !reflect.DeepEqual(prov.Attempts, want) {
		t.Fatalf("attempts %+v", prov.Attempts)
	}
	if prov.WebSearches != nil {
		t.Fatalf("web searches %d", *prov.WebSearches)
	}
	if !reflect.DeepEqual(prov.DroppedItems, map[string]int{"en": 1}) {
		t.Fatalf("dropped %v", prov.DroppedItems)
	}
	if prov.DurationMs != 2000 {
		t.Fatalf("duration %d", prov.DurationMs)
	}
	raw, err := json.Marshal(brief.Edition)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "upstream said") {
		t.Fatalf("raw error text stored: %s", raw)
	}
	if !strings.Contains(string(raw), `"provenance":{"attempts":[{"model":"`+claudeWebLabel+`","outcome":"failed","error":"429_rate_limited","durationMs":1200}`) {
		t.Fatalf("wire shape: %s", raw)
	}
}

func TestProvenanceWebSearchCount(t *testing.T) {
	reply := ai.Text("assistant", draftJSON(5))
	reply.Usage = &ai.Usage{InputTokens: 9000, OutputTokens: 700, WebSearches: ptr(4)}
	claude := &scriptedClient{replies: []any{reply}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, &scriptedClient{}, &scriptedClient{})
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	prov := provenanceOf(t, brief)
	if prov.WebSearches == nil || *prov.WebSearches != 4 {
		t.Fatalf("web searches %v", prov.WebSearches)
	}
	if !reflect.DeepEqual(prov.Attempts, []ProvenanceAttempt{{Model: claudeWebLabel, Outcome: AttemptOK}, {Stage: StageTranslate, Model: "test-translate", Outcome: AttemptOK}}) {
		t.Fatalf("attempts %+v", prov.Attempts)
	}
	if prov.DroppedItems != nil {
		t.Fatalf("dropped %v", prov.DroppedItems)
	}
}

// draftWithEnglishExtras is a valid five-item draft that also carries the
// given extra items, first.
func draftWithEnglishExtras(extras ...string) string {
	return enDraftOf(append(extras, lineItems(5)...)...)
}

// DroppedItems counts only the items removed for a figure the model was
// not given; an over-long item is rejected too, but not counted there.
func TestProvenanceCountsOnlyUngroundedItems(t *testing.T) {
	overLong := enItemJSON("Long", strings.Repeat("a", 301), "")
	ungrounded := enItemJSON("Oil", "Brent trades near $104.50.", "")
	for name, tc := range map[string]struct {
		draft string
		want  map[string]int
	}{
		"over-long and ungrounded": {draftWithEnglishExtras(overLong, ungrounded), map[string]int{"en": 1}},
		"over-long only":           {draftWithEnglishExtras(overLong), nil},
	} {
		t.Run(name, func(t *testing.T) {
			claude := &scriptedClient{replies: []any{tc.draft}}
			g := newGenerator([]yahoochart.Quote{daxQuote}, &scriptedClient{}, &scriptedClient{})
			g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
			brief, err := g.Generate(context.Background(), testDue)
			if err != nil {
				t.Fatal(err)
			}
			if got := provenanceOf(t, brief).DroppedItems; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("dropped %v, want %v", got, tc.want)
			}
		})
	}
}

// A draft the generator rejects is classed by why, in marketbrief's own
// terms; anything unrecognized is plain "error".
func TestProvenanceClassifiesDraftFailures(t *testing.T) {
	claude := &scriptedClient{replies: []any{"no json here"}}
	web := &scriptedClient{replies: []any{draftJSON(2)}}
	fallback := &scriptedClient{replies: []any{draftJSON(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	want := []ProvenanceAttempt{
		{Model: claudeWebLabel, Outcome: AttemptFailed, Error: "unparseable_draft"},
		{Model: DefaultModel, Outcome: AttemptFailed, Error: "too_few_items"},
		{Model: fallbackModelLabel, Outcome: AttemptOK},
		{Stage: StageTranslate, Model: "test-translate", Outcome: AttemptOK},
	}
	if prov := provenanceOf(t, brief); !reflect.DeepEqual(prov.Attempts, want) {
		t.Fatalf("attempts %+v", prov.Attempts)
	}
	for err, want := range map[error]string{
		errUnparseableDraft:                      "unparseable_draft",
		&tooFewItemsError{Language: "en"}:        "too_few_items",
		fmt.Errorf("x: %w", &tooFewItemsError{}): "too_few_items",
		errors.New("payment required"):           "error",
		&ai.UpstreamError{Status: 402}:           "provider_unavailable",
	} {
		if got := attemptErrorClass(err); got != want {
			t.Errorf("attemptErrorClass(%v) = %q, want %q", err, got, want)
		}
	}
}
