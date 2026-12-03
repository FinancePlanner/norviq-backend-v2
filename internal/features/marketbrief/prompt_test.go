package marketbrief

import (
	"errors"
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
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), nil)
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
		"unknown top-level key": `{"items":[],"scenario":"x"}`,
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
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), nil)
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
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), nil)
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
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 3 || v.Dropped != 3 || v.Ungrounded != 1 {
		t.Fatalf("kept %d dropped %d ungrounded %d", len(v.Items), v.Dropped, v.Ungrounded)
	}
}

func TestValidateDraftTooFewItems(t *testing.T) {
	d, _ := parseEnDraft(`{"items":[{"kind":"highlight","headline":"Stocks slip","summary":"The S&P 500 fell 0.42%."}]}`)
	_, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), nil)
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
	v, err := validateDraft(d, SlotEvening, enFacts().GroundedNumbers(), nil)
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
	v, err := validateDraft(d, SlotMorning, enFacts().GroundedNumbers(), idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 4 || v.Unlisted != 1 || v.Ungrounded != 1 || v.Narrative.Items[0].SourceURL == nil {
		t.Fatalf("kept %d unlisted %d ungrounded %d", len(v.Items), v.Unlisted, v.Ungrounded)
	}
}
