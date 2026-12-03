package marketbrief

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/earnings"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/yahoochart"
)

// echoTranslator answers a translation request with the same strings, the
// English decimal and grouping marks swapped for pt-PT ones so number parity
// holds. rewrite, when set, edits each string after the swap.
type echoTranslator struct {
	mu      sync.Mutex
	calls   [][]ai.Message
	rewrite func(id, text string) string
}

func (e *echoTranslator) Chat(_ context.Context, messages []ai.Message, _ []ai.Tool, _ string) (ai.Message, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, messages)
	_, body, ok := strings.Cut(messages[len(messages)-1].ContentString(), "STRINGS:")
	if !ok {
		return ai.Message{}, errors.New("echoTranslator: no STRINGS")
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return ai.Message{}, err
	}
	for id, text := range m {
		text = ptMarks(text)
		if e.rewrite != nil {
			text = e.rewrite(id, text)
		}
		m[id] = text
	}
	out, err := json.Marshal(m)
	if err != nil {
		return ai.Message{}, err
	}
	return ai.Text("assistant", string(out)), nil
}

// ptMarks swaps "." and "," between two digits: 25,032.36 becomes 25.032,36.
func ptMarks(s string) string {
	rs := []rune(s)
	digit := func(r rune) bool { return r >= '0' && r <= '9' }
	for i := 1; i+1 < len(rs); i++ {
		if !digit(rs[i-1]) || !digit(rs[i+1]) {
			continue
		}
		switch rs[i] {
		case '.':
			rs[i] = ','
		case ',':
			rs[i] = '.'
		}
	}
	return string(rs)
}

func TestGenerateWritesNarrativeBothLanguages(t *testing.T) {
	pt := strings.NewReplacer("Good morning,", "Bom dia,", "Calm tape.", "Mercado calmo.", "A quiet session.", "Uma sessão calma.",
		"If the DAX holds, calm persists.", "Se o DAX aguentar, a calma persiste.", " of the brief.", " do resumo.", "Line", "Linha")
	translator := &echoTranslator{rewrite: func(_, text string) string { return pt.Replace(text) }}
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{})
	g.TranslateClients = []TranslateRung{{Client: translator, Model: "test-translate"}}
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	en, ptR := brief.Responses[0], brief.Responses[1]
	if en.Narrative == nil || ptR.Narrative == nil {
		t.Fatalf("narrative missing: en %v pt %v", en.Narrative, ptR.Narrative)
	}
	if len(en.Narrative.Items) != 5 || len(ptR.Narrative.Items) != 5 || len(en.Items) != 5 || len(ptR.Items) != 5 {
		t.Fatalf("items en %d/%d pt %d/%d", len(en.Narrative.Items), len(en.Items), len(ptR.Narrative.Items), len(ptR.Items))
	}
	if got := ptR.Items[0].Text; got != "Linha 1. Linha 1 do resumo." {
		t.Fatalf("pt item %q", got)
	}
	if got := en.Items[0].Text; got != "Line 1. Line 1 of the brief." {
		t.Fatalf("en item %q", got)
	}
	if *ptR.Greeting != "Bom dia," || *ptR.Narrative.Regime != "Mercado calmo." || *ptR.Narrative.Read != "Uma sessão calma." ||
		!reflect.DeepEqual(ptR.Narrative.Watch, []string{"Se o DAX aguentar, a calma persiste."}) {
		t.Fatalf("pt narrative %+v greeting %q", ptR.Narrative, *ptR.Greeting)
	}
	if *en.Narrative.Regime != "Calm tape." || en.Narrative == ptR.Narrative {
		t.Fatalf("en narrative %+v", en.Narrative)
	}
	if len(web.calls) != 1 || web.calls[0][0].ContentString() != writePrompt {
		t.Fatal("write call")
	}
	if len(translator.calls) != 1 || translator.calls[0][0].ContentString() != translatePrompt {
		t.Fatal("translate call")
	}
}

func TestGenerateTranslationExhaustedDoesNotRewrite(t *testing.T) {
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	fallback := &scriptedClient{replies: []any{errors.New("bad gateway")}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback)
	failing := &scriptedClient{replies: []any{errors.New("down")}}
	g.TranslateClients = []TranslateRung{{Client: failing, Model: "test-translate"}}
	_, err := g.Generate(context.Background(), testDue)
	if !errors.Is(err, errTranslationExhausted) {
		t.Fatalf("err %v", err)
	}
	if len(web.calls) != 1 {
		t.Fatalf("web calls %d", len(web.calls))
	}
	if len(failing.calls) != 1 || len(fallback.calls) != 1 {
		t.Fatalf("translate calls %d, fallback calls %d", len(failing.calls), len(fallback.calls))
	}
	for _, call := range fallback.calls {
		if call[0].ContentString() != translatePrompt {
			t.Fatalf("fallback got a non-translate call: %q", call[0].ContentString()[:60])
		}
	}
}

func TestGenerateProvenanceRecordsTranslate(t *testing.T) {
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	brief, err := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{}).Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	want := []ProvenanceAttempt{
		{Model: DefaultModel, Outcome: AttemptOK},
		{Stage: StageTranslate, Model: "test-translate", Outcome: AttemptOK},
	}
	prov := provenanceOf(t, brief)
	if !reflect.DeepEqual(prov.Attempts, want) {
		t.Fatalf("attempts %+v", prov.Attempts)
	}
	if prov.UntranslatedItems != 0 || prov.OmittedAnalysis != 0 {
		t.Fatalf("counters %+v", prov)
	}
}

func TestGenerateProvenanceCountsTranslationLosses(t *testing.T) {
	// The write pass omits one analysis field (an ungrounded regime); the
	// translator breaks one item's numbers and the read's.
	draft := strings.Replace(draftJSON(5), `"regime":"Calm tape."`, `"regime":"Stocks fell 9.9%."`, 1)
	draft = strings.Replace(draft, `"read":"A quiet session."`, `"read":"A quiet session, the DAX at 25,032."`, 1)
	web := &scriptedClient{replies: []any{draft}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{})
	g.TranslateClients = []TranslateRung{{Client: &echoTranslator{rewrite: func(id, text string) string {
		if id == "item.0.summary" || id == "read" {
			return text + " 7"
		}
		return text
	}}, Model: "test-translate"}}
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	prov := provenanceOf(t, brief)
	if prov.UntranslatedItems != 1 || prov.OmittedAnalysis != 2 {
		t.Fatalf("untranslated %d omitted %d", prov.UntranslatedItems, prov.OmittedAnalysis)
	}
	for _, r := range brief.Responses {
		if len(r.Items) != 4 || r.Narrative.Read != nil || r.Narrative.Regime != nil {
			t.Fatalf("%s: items %d narrative %+v", r.Language, len(r.Items), r.Narrative)
		}
	}
	raw, err := json.Marshal(prov)
	if err != nil || !strings.Contains(string(raw), `"omittedAnalysis":2`) || !strings.Contains(string(raw), `"untranslatedItems":1`) {
		t.Fatalf("%s %v", raw, err)
	}
}

// The edition's earnings catalysts are the companies the kept earnings
// items name, in the order first named, never the calendar's own order;
// macro catalysts are unaffected.
func TestGenerateEditionCatalysts(t *testing.T) {
	earningsItem := func(symbol string) string {
		return `{"kind":"earnings","headline":"` + symbol + ` reports","summary":"` + symbol + ` reports today.","tickers":["` + symbol + `"]}`
	}
	cal := stubCalendar{}
	for _, s := range []string{"AAA", "BBB", "CCC"} {
		cal.items = append(cal.items, earnings.ItemResponse{Symbol: ptr(s), Hour: ptr("amc")})
	}
	earningsOf := func(e *Edition) []string {
		var out []string
		for _, c := range e.Catalysts {
			if c.Source == catalystSourceEarnings {
				out = append(out, c.Symbol)
			}
		}
		return out
	}
	generate := func(draft string) *Edition {
		t.Helper()
		g := newGenerator(nil, &scriptedClient{replies: []any{draft}}, &scriptedClient{})
		g.Earnings = cal
		g.Now = func() time.Time { return time.Date(2026, 12, 17, 8, 25, 0, 0, lisbon) }
		brief, err := g.Generate(context.Background(), Due{TradingDate: "2026-12-17", Slot: SlotMorning})
		if err != nil {
			t.Fatal(err)
		}
		if brief.Edition == nil || !slices.ContainsFunc(brief.Edition.Catalysts, func(c EditionCatalyst) bool { return c.Key == "ecb" }) {
			t.Fatalf("catalysts %+v", brief.Edition)
		}
		return brief.Edition
	}
	e := generate(enDraftOf(append(lineItems(3), earningsItem("CCC"), earningsItem("AAA"), earningsItem("AAA"))...))
	if got := earningsOf(e); !slices.Equal(got, []string{"CCC", "AAA"}) {
		t.Fatalf("earnings catalysts %v, want [CCC AAA]", got)
	}
	if e := generate(draftJSON(5)); len(earningsOf(e)) != 0 {
		t.Fatalf("no earnings items, earnings catalysts %v", earningsOf(e))
	}
}

// With both web rungs configured, a Claude draft whose translation is
// exhausted ends the run: the OpenRouter web rung is never called and the
// fallback is only asked to translate, never to write.
func TestGenerateTranslationExhaustedSkipsSecondWebRung(t *testing.T) {
	claude := &scriptedClient{replies: []any{draftJSON(5)}}
	web := &scriptedClient{replies: []any{draftJSON(5)}}
	fallback := &scriptedClient{replies: []any{errors.New("bad gateway"), draftJSON(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, "claude-haiku-5-5+web_search"
	g.TranslateClients = []TranslateRung{{Client: &scriptedClient{replies: []any{errors.New("down")}}, Model: "test-translate"}}
	_, err := g.Generate(context.Background(), testDue)
	if !errors.Is(err, errTranslationExhausted) {
		t.Fatalf("err %v", err)
	}
	if len(claude.calls) != 1 || len(web.calls) != 0 {
		t.Fatalf("claude calls %d, OpenRouter web calls %d", len(claude.calls), len(web.calls))
	}
	for _, call := range fallback.calls {
		if call[0].ContentString() != translatePrompt {
			t.Fatalf("fallback was asked to write: %q", call[0].ContentString()[:60])
		}
	}
	if len(fallback.calls) != 1 {
		t.Fatalf("fallback calls %d", len(fallback.calls))
	}
}
