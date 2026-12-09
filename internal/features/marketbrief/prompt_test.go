package marketbrief

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func enFacts() Facts {
	return Facts{Quotes: []FactQuote{{Symbol: "^GSPC", Name: "S&P 500", Price: 6800.12, PreviousClose: 6828.8, ChangePercent: -0.42}}}
}

// draftJSON builds a three-item morning reply with the given analysis fields.
func enDraftJSON(regime, read, watch, why string) string {
	item := func(extra string) string {
		return `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."` + extra + `}`
	}
	return `{"greeting":"Good morning,","regime":` + regime + `,"read":` + read + `,"watch":` + watch +
		`,"items":[` + item(`,"whyItMatters":`+why) + `,` + item("") + `,` + item("") + `]}`
}

func validated(t *testing.T, raw string) validatedDraft {
	t.Helper()
	d, err := parseEnDraft(raw)
	if err != nil {
		t.Fatal(err)
	}
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseEnDraft(t *testing.T) {
	for _, want := range []string{`"Good morning,"`, "introducing the recap"} {
		if !strings.Contains(writePrompt, want) {
			t.Errorf("writePrompt lacks %q", want)
		}
	}
	d, err := parseEnDraft("Here you go:\n```json\n" + `{"greeting":"Hi","regime":"Calm","read":"A read.","watch":["If X, Y."],"items":[{"kind":"highlight","category":"equities","headline":"H","summary":"S","whyItMatters":"W","tickers":["NVDA"],"sourceUrl":"https://example.com/a"}]}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	it := d.Items[0]
	if *d.Greeting != "Hi" || *d.Regime != "Calm" || *d.Read != "A read." || len(d.Watch) != 1 ||
		it.Kind != "highlight" || it.Category != "equities" || it.Headline != "H" || it.Summary != "S" ||
		*it.WhyItMatters != "W" || it.Tickers[0] != "NVDA" || *it.SourceURL != "https://example.com/a" {
		t.Fatalf("decoded %+v", d)
	}
	for name, raw := range map[string]string{
		"missing items":         `{"regime":"x"}`,
		"item without headline": `{"items":[{"kind":"highlight","summary":"S"}]}`,
		"not json":              `no object`,
	} {
		if _, err := parseEnDraft(raw); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestValidateDraftKeepsGroundedAnalysis(t *testing.T) {
	v := validated(t, enDraftJSON(`"Risk appetite faded as the index sat near 6,950."`, `"The S&P 500 slipped −0.42% as buyers paused."`, `[]`, `null`))
	if v.Narrative.Read == nil || !strings.Contains(*v.Narrative.Read, "−0.42%") {
		t.Fatalf("read dropped: %+v", v.Narrative)
	}
	if v.Narrative.Regime != nil || v.OmittedAnalysis != 1 {
		t.Fatalf("regime %v omitted %d", v.Narrative.Regime, v.OmittedAnalysis)
	}
}

func TestValidateDraftWhyUsesOwnItem(t *testing.T) {
	build := func(why string) validatedDraft {
		item := `{"kind":"highlight","headline":"Deal","summary":"A buyer agreed a $4.2B takeover.","whyItMatters":` + why + `,"sourceUrl":"https://example.com/deal"}`
		plain := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
		return validated(t, `{"items":[`+item+`,`+plain+`,`+plain+`]}`)
	}
	kept := build(`"A $4.2B deal resets sector valuations for $NVDA holders."`)
	if kept.Narrative.Items[0].WhyItMatters == nil || kept.OmittedAnalysis != 0 {
		t.Fatalf("own figure and a ticker should be kept: %+v", kept.Narrative.Items[0])
	}
	dropped := build(`"A $9B deal resets sector valuations."`)
	if dropped.Narrative.Items[0].WhyItMatters != nil || dropped.OmittedAnalysis != 1 {
		t.Fatalf("foreign figure should be omitted: %+v", dropped.Narrative.Items[0])
	}
}

func TestValidateDraftReadRejectsTicker(t *testing.T) {
	v := validated(t, enDraftJSON(`"Calm."`, `"Chip names such as $NVDA led the tape."`, `["If $AAPL falls, the index may follow."]`, `null`))
	if v.Narrative.Read != nil || len(v.Narrative.Watch) != 0 || v.OmittedAnalysis != 2 {
		t.Fatalf("%+v omitted %d", v.Narrative, v.OmittedAnalysis)
	}
	if v.Narrative.Regime == nil {
		t.Fatal("regime should stay")
	}
}

func TestValidateDraftWatchLimits(t *testing.T) {
	w := `["If a.","If b.","If c.","If d."]`
	v := validated(t, enDraftJSON(`"Calm."`, `"Read."`, w, `null`))
	if len(v.Narrative.Watch) != 3 {
		t.Fatalf("watch %v", v.Narrative.Watch)
	}
}

func TestValidateDraftLegacyText(t *testing.T) {
	d, _ := parseEnDraft(`{"items":[
		{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."},
		{"kind":"highlight","headline":"Is the dip over?","summary":"The S&P 500 fell 0.42%."},
		{"kind":"highlight","headline":"Calm tape.","summary":"The S&P 500 fell 0.42%."}]}`)
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Stocks slip. The S&P 500 fell 0.42%.", "Is the dip over? The S&P 500 fell 0.42%.", "Calm tape. The S&P 500 fell 0.42%."}
	for i, w := range want {
		if v.Items[i].Text != w {
			t.Errorf("text %d: %q, want %q", i, v.Items[i].Text, w)
		}
	}
	if len(v.Items) != len(v.Narrative.Items) {
		t.Fatal("legacy and narrative items differ in length")
	}
}

func TestValidateDraftUnknownCategory(t *testing.T) {
	item := func(cat string) string {
		return `{"kind":"highlight","category":"` + cat + `","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
	}
	d, _ := parseEnDraft(`{"items":[` + item("crypto") + `,` + item("rates_macro") + `,` + item("equities") + `]}`)
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{v.Narrative.Items[0].Category, v.Narrative.Items[1].Category, v.Narrative.Items[2].Category}
	if got[0] != "" || got[1] != "rates_macro" || got[2] != "equities" {
		t.Fatalf("categories %v", got)
	}
}

func TestValidateDraftDropsBadItems(t *testing.T) {
	good := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
	d, _ := parseEnDraft(`{"items":[` + good + `,` + good + `,` + good + `,
		{"kind":"story","headline":"Wrong kind","summary":"The S&P 500 fell 0.42%."},
		{"kind":"highlight","headline":"` + strings.Repeat("h", 91) + `","summary":"The S&P 500 fell 0.42%."},
		{"kind":"highlight","headline":"Invented","summary":"The index fell 9.9%."}]}`)
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 3 || v.Dropped != 3 || v.Ungrounded != 1 {
		t.Fatalf("kept %d dropped %d ungrounded %d", len(v.Items), v.Dropped, v.Ungrounded)
	}
}

func TestValidateDraftTooFewItems(t *testing.T) {
	d, _ := parseEnDraft(`{"items":[{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}]}`)
	_, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	var tooFew *tooFewItemsError
	if !errors.As(err, &tooFew) || tooFew.Kept != 1 {
		t.Fatalf("err %v", err)
	}
}

func TestValidateDraftEveningLimits(t *testing.T) {
	story := func(summary string) string {
		return `{"kind":"story","headline":"Stocks slip","summary":"` + summary + `"}`
	}
	long := "The S&P 500 fell 0.42%. " + strings.Repeat("x", 600) // over the morning 300, within 800
	d, _ := parseEnDraft(`{"items":[` + story(long) + `,` + story(long) + `,` + story(long) + `,{"kind":"highlight","headline":"Wrong","summary":"The S&P 500 fell 0.42%."}]}`)
	v, err := validateDraft(d, SlotEvening, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 3 || v.Dropped != 1 {
		t.Fatalf("kept %d dropped %d", len(v.Items), v.Dropped)
	}
}

func TestValidateDraftSourceRule(t *testing.T) {
	idx := newSourceIndex(nil, []FactHeadline{{Title: "H", URL: ptr("https://feeds.example/h1")}})
	// The figure is not in FACTS: only a listed source lets the item stand.
	item := func(url string) string {
		return `{"kind":"highlight","headline":"Deal","summary":"A buyer agreed a $4.2B takeover.","sourceUrl":"` + url + `"}`
	}
	plain := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
	d, _ := parseEnDraft(`{"items":[` + item("https://feeds.example/h1") + `,` + item("https://elsewhere.example/x") + `,` + plain + `,` + plain + `,` + plain + `]}`)
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 4 || v.Unlisted != 1 || v.Ungrounded != 1 || v.Narrative.Items[0].SourceURL == nil {
		t.Fatalf("kept %d unlisted %d ungrounded %d", len(v.Items), v.Unlisted, v.Ungrounded)
	}
}

// Analysis fields are one paragraph: internal newlines and runs of
// whitespace collapse to single spaces before the checks.
func TestValidateDraftAnalysisIsOneParagraph(t *testing.T) {
	v := validated(t, enDraftJSON(`"Calm\n tape."`, `"Stocks slipped.\n\nYields rose."`, `["If the  index\r\nslides, calm ends."]`, `"It\n\nmatters."`))
	if v.Narrative.Read == nil || *v.Narrative.Read != "Stocks slipped. Yields rose." {
		t.Fatalf("read %q", derefString(v.Narrative.Read))
	}
	if *v.Narrative.Regime != "Calm tape." || v.Narrative.Watch[0] != "If the index slides, calm ends." ||
		*v.Narrative.Items[0].WhyItMatters != "It matters." {
		t.Fatalf("narrative %+v why %q", v.Narrative, derefString(v.Narrative.Items[0].WhyItMatters))
	}
}

// regime, read and watch never name a company reporting today or one an item
// is about: the symbol, as a whole word, case-sensitive, from two letters,
// outside the macro acronyms. whyItMatters may.
func TestValidateDraftRejectsSingleCompanyAnalysis(t *testing.T) {
	item := func(tickers, why string) string {
		return `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%.","tickers":` + tickers + `,"whyItMatters":` + why + `}`
	}
	build := func(regime, read string, watch []string, earnings []string) validatedDraft {
		t.Helper()
		w, _ := json.Marshal(watch)
		raw := `{"regime":` + jsonString(regime) + `,"read":` + jsonString(read) + `,"watch":` + string(w) + `,"items":[` +
			item(`["AAPL","A"]`, `"AAPL leads the index."`) + `,` + item(`[]`, `null`) + `,` + item(`[]`, `null`) + `]}`
		d, err := parseEnDraft(raw)
		if err != nil {
			t.Fatal(err)
		}
		v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), enFacts().GroundedNumbers(), nil, earnings)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	earnings := []string{"NVDA", "CPI", "ALL", "F", "BRK.B"}
	v := build("Calm before NVDA reports.", "AAPL weighed on the tape.",
		[]string{"If NVDA misses tonight, the Nasdaq could slide.", "If CPI surprises, yields could jump.", "If BRK.B slips, financials follow."}, earnings)
	if v.Narrative.Regime != nil || v.Narrative.Read != nil || v.OmittedAnalysis != 4 {
		t.Fatalf("narrative %+v omitted %d", v.Narrative, v.OmittedAnalysis)
	}
	if !slices.Equal(v.Narrative.Watch, []string{"If CPI surprises, yields could jump."}) {
		t.Fatalf("watch %v", v.Narrative.Watch)
	}
	if v.Narrative.Items[0].WhyItMatters == nil {
		t.Fatal("whyItMatters may name its own ticker")
	}
	// Lower case, a one-letter symbol, a symbol inside a longer word and the
	// same text without earnings all pass.
	v = build("A calm tape for all sectors.", "NVDAX and F-series data were quiet; the US dollar firmed.", []string{"If the FOMC surprises, the USD moves."}, earnings)
	if v.Narrative.Regime == nil || v.Narrative.Read == nil || len(v.Narrative.Watch) != 1 || v.OmittedAnalysis != 0 {
		t.Fatalf("narrative %+v omitted %d", v.Narrative, v.OmittedAnalysis)
	}
	v = build("Calm.", "Read.", []string{"If NVDA misses tonight, the Nasdaq could slide."}, nil)
	if len(v.Narrative.Watch) != 1 {
		t.Fatalf("without earnings NVDA is no symbol: %+v", v.Narrative)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// The regime and watch lines keep to markets as a whole; read already does.
func TestWritePromptNoSingleCompanyRegimeOrWatch(t *testing.T) {
	const rule = "never about a single company; indices, rates, currencies, commodities or scheduled releases only"
	for _, field := range []string{`- "regime":`, `- "watch":`} {
		_, rest, ok := strings.Cut(writePrompt, field)
		line, _, _ := strings.Cut(rest, "\n")
		if !ok || !strings.Contains(line, rule) {
			t.Errorf("%s line lacks the single-company rule: %q", field, line)
		}
	}
	if !strings.Contains(writePrompt, "Never a scenario for a single company") {
		t.Error("read lost its single-company rule")
	}
}

// The draft is read leniently: an unknown top-level key is ignored, and an
// analysis field of the wrong JSON type is omitted and counted while the
// rest of the draft stands.
func TestParseEnDraftLenient(t *testing.T) {
	item := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
	objWhy := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%.","whyItMatters":{"text":"It matters.","basis":"x"}}`
	goodWhy := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%.","whyItMatters":"It matters."}`
	d, err := parseEnDraft(`{"greeting":"Hi","regime":"Calm.","read":"A read.","watch":["If X, Y."],"catalysts":[{"key":"cpi"}],"scenario":"x","items":[` + item + `,` + item + `,` + item + `]}`)
	if err != nil {
		t.Fatalf("extra keys: %v", err)
	}
	if !slices.Equal(d.Ignored, []string{"catalysts", "scenario"}) || *d.Regime != "Calm." {
		t.Fatalf("draft %+v", d)
	}

	v := validated(t, `{"regime":"Calm.","read":"A read.","watch":"If the index slides, calm ends.","items":[`+item+`,`+item+`,`+item+`]}`)
	if len(v.Narrative.Watch) != 0 || v.Narrative.Read == nil || v.OmittedAnalysis != 1 {
		t.Fatalf("string watch: narrative %+v omitted %d", v.Narrative, v.OmittedAnalysis)
	}
	v = validated(t, `{"regime":7,"read":["A read."],"watch":["If X.",3],"items":[`+objWhy+`,`+goodWhy+`,`+item+`]}`)
	if v.Narrative.Regime != nil || v.Narrative.Read != nil || len(v.Narrative.Watch) != 0 || v.OmittedAnalysis != 4 {
		t.Fatalf("wrong types: narrative %+v omitted %d", v.Narrative, v.OmittedAnalysis)
	}
	if v.Narrative.Items[0].WhyItMatters != nil || v.Narrative.Items[1].WhyItMatters == nil || *v.Narrative.Items[1].WhyItMatters != "It matters." {
		t.Fatalf("whys %+v", v.Narrative.Items)
	}
	// An item dropped for another reason does not count its why.
	bad := `{"kind":"story","headline":"Wrong kind","summary":"S","whyItMatters":{"text":"x"}}`
	v = validated(t, `{"items":[`+bad+`,`+item+`,`+item+`,`+item+`]}`)
	if v.OmittedAnalysis != 0 || v.Dropped != 1 {
		t.Fatalf("dropped item's why counted: omitted %d dropped %d", v.OmittedAnalysis, v.Dropped)
	}
}

// Market instruments are never company symbols: an index-level watch stands
// even when an item is tagged with the index, by name or by catalog symbol,
// while a company is still caught.
func TestValidateDraftIndexSymbolsAreNotCompanies(t *testing.T) {
	grounded := append(enFacts().GroundedNumbers(), 23000)
	build := func(tickers string, earnings []string, watch string) validatedDraft {
		t.Helper()
		item := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%.","tickers":` + tickers + `}`
		plain := `{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}`
		d, err := parseEnDraft(`{"regime":"Calm; the VIX and DXY are quiet.","read":"A read.","watch":[` + jsonString(watch) + `],"items":[` + item + `,` + plain + `,` + plain + `]}`)
		if err != nil {
			t.Fatal(err)
		}
		v, err := validateDraft(d, SlotMorning, grounded, grounded, nil, earnings)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	const dax = "If the DAX holds 23,000, risk appetite may return."
	for _, tickers := range []string{`["DAX"]`, `["^GDAXI"]`, `["GDAXI"]`, `["VIX","DXY"]`} {
		v := build(tickers, []string{"^GDAXI", "^VIX", "DX-Y.NYB"}, dax)
		if len(v.Narrative.Watch) != 1 || v.Narrative.Regime == nil || v.OmittedAnalysis != 0 {
			t.Errorf("tickers %s: narrative %+v omitted %d", tickers, v.Narrative, v.OmittedAnalysis)
		}
	}
	const nvda = "If NVDA misses tonight, the Nasdaq could slide."
	if v := build(`["DAX"]`, []string{"NVDA"}, nvda); len(v.Narrative.Watch) != 0 || v.OmittedAnalysis != 1 {
		t.Errorf("earnings NVDA: watch %v", v.Narrative.Watch)
	}
	if v := build(`["NVDA","DAX"]`, nil, nvda); len(v.Narrative.Watch) != 0 || v.OmittedAnalysis != 1 {
		t.Errorf("item NVDA: watch %v", v.Narrative.Watch)
	}
	syms := companySymbols([]string{"^GDAXI", "EURUSD=X", "BTC-USD", "CL=F", "NQ=F", "KOSPI", "FTSE", "SPX", "AAPL"}, nil)
	if len(syms) != 1 || !syms["AAPL"] {
		t.Errorf("companySymbols %v, want only AAPL", syms)
	}
}

// Mover figures ground an item's headline and summary, never the read.
func TestValidateMoverNumberGroundsItem(t *testing.T) {
	grounded := enFacts().GroundedNumbers()
	itemGrounded := append(slices.Clone(grounded), 13.65)
	out, err := validateDraft(enWith(hl("NVDA fell 13.65%.")), SlotMorning, grounded, itemGrounded, nil, nil)
	if err != nil || out.Dropped != 0 || len(out.Items) != 4 {
		t.Fatalf("mover story: %+v %v", out, err)
	}
}

func moverReadDraft(t *testing.T, grounded, itemGrounded []float64, earnings []string, read string) validatedDraft {
	t.Helper()
	d := enWith()
	d.Read = &read
	v, err := validateDraft(d, SlotMorning, grounded, itemGrounded, nil, earnings)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestValidateMoverNumberNotInRead(t *testing.T) {
	grounded := enFacts().GroundedNumbers()
	itemGrounded := append(slices.Clone(grounded), 13.65)
	v := moverReadDraft(t, grounded, itemGrounded, nil, "Chips slid as one name fell 13.65%.")
	if v.Narrative.Read != nil || v.OmittedAnalysis != 1 {
		t.Fatalf("read %v omitted %d", v.Narrative.Read, v.OmittedAnalysis)
	}
}

func TestValidateMoverTickerNotInRead(t *testing.T) {
	grounded := enFacts().GroundedNumbers()
	v := moverReadDraft(t, grounded, grounded, []string{"NVDA"}, "Chips slid as NVDA weighed on the tape.")
	if v.Narrative.Read != nil || v.OmittedAnalysis != 1 {
		t.Fatalf("read %v omitted %d", v.Narrative.Read, v.OmittedAnalysis)
	}
}

func TestWritePromptMentionsMovers(t *testing.T) {
	for _, want := range []string{"FACTS.movers", "never in regime, read or watch"} {
		if !strings.Contains(writePrompt, want) {
			t.Errorf("writePrompt lacks %q", want)
		}
	}
}
