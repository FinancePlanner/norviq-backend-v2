package marketbrief

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/platform/ai"
)

func TestTranslationParity(t *testing.T) {
	for _, c := range []struct {
		name, en, pt string
		want         bool
	}{
		{"bps ok", "down 14 basis points", "desce 14 pontos base", true},
		{"bps swapped", "down 14 basis points", "desce 41 pontos base", false},
		{"decimal comma", "0.77%", "0,77%", true},
		{"decimal point kept in pt", "0.77%", "0.77%", false},
		{"grouped dot", "25,032.36", "25.032,36", true},
		{"grouped space", "25,032.36", "25 032,36", true},
		{"grouped nbsp", "25,032.36", "25\u00a0032,36", true},
		{"grouped nnbsp", "25,032.36", "25\u202f032,36", true},
		{"spelled number loses digits", "the 10-year", "a dez anos", false},
		{"quarter", "Q3", "T3", true},
		{"two numbers apart by a space", "10 20", "10 20", true},
		{"order is irrelevant", "5 and 7", "7 e 5", true},
		{"extra number", "5", "5 e 6", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := numbersMatch(c.en, c.pt)
			if got != c.want {
				t.Fatalf("numbersMatch(%q, %q) = %v, want %v (en %v, pt %v)", c.en, c.pt, got, c.want,
					numberValues(c.en, LanguageEn), numberValues(c.pt, LanguagePtPT))
			}
		})
	}
}

// translateFixture is a four-item validated draft with every analysis field.
func translateFixture(t *testing.T) validatedDraft {
	t.Helper()
	item := func(n string) string {
		return `{"kind":"highlight","category":"equities","headline":"Item ` + n + `","summary":"The S&P 500 fell 0.42%.",` +
			`"whyItMatters":"Why ` + n + ` matters.","tickers":["NVDA"],"sourceUrl":"https://example.com/` + n + `"}`
	}
	raw := `{"greeting":"Good morning,","regime":"Calm tape.","read":"A calm session.","watch":["If X, Y.","If Z, W."],"items":[` +
		item("one") + `,` + item("two") + `,` + item("three") + `,` + item("four") + `]}`
	return validated(t, raw)
}

type scriptedRung struct {
	replies []func(user string) (string, error)
	calls   [][]ai.Message
	tools   [][]ai.Tool
	formats []string
}

func (s *scriptedRung) Chat(_ context.Context, m []ai.Message, tools []ai.Tool, format string) (ai.Message, error) {
	i := len(s.calls)
	s.calls = append(s.calls, m)
	s.tools = append(s.tools, tools)
	s.formats = append(s.formats, format)
	if i >= len(s.replies) {
		i = len(s.replies) - 1
	}
	out, err := s.replies[i](m[1].ContentString())
	if err != nil {
		return ai.Message{}, err
	}
	return ai.Text("assistant", out), nil
}

// stringsOf decodes the STRINGS: object of a user turn.
func stringsOf(t *testing.T, user string) map[string]string {
	t.Helper()
	_, body, ok := strings.Cut(user, "STRINGS:")
	if !ok {
		t.Fatalf("no STRINGS: in %q", user)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// echoPt answers with every string prefixed "PT ", after tweak edits it.
func echoPt(t *testing.T, tweak func(m map[string]string)) func(string) (string, error) {
	return func(user string) (string, error) {
		m := stringsOf(t, user)
		for k, v := range m {
			m[k] = "PT " + strings.ReplaceAll(v, "0.42", "0,42")
		}
		if tweak != nil {
			tweak(m)
		}
		b, _ := json.Marshal(m)
		return "```json\n" + string(b) + "\n```", nil
	}
}

func rungOf(s *scriptedRung) []TranslateRung {
	return []TranslateRung{{Client: s, Model: "claude-haiku-5-5"}}
}

var fixedNow = func() time.Time { return time.Unix(0, 0) }

func TestTranslateHappyPath(t *testing.T) {
	en := translateFixture(t)
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, nil)}}
	got, attempts, err := translate(context.Background(), rungOf(rung), en, SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Greeting == nil || *got.Greeting != "PT Good morning," {
		t.Fatalf("greeting %v", got.Greeting)
	}
	if len(got.Items) != 4 || len(got.Narrative.Items) != 4 || len(got.En.Items) != 4 {
		t.Fatalf("items %d/%d/%d", len(got.Items), len(got.Narrative.Items), len(got.En.Items))
	}
	for i, it := range got.Narrative.Items {
		want := en.Narrative.Items[i]
		if it.Headline != "PT "+want.Headline || it.Summary != "PT The S&P 500 fell 0,42%." {
			t.Fatalf("item %d text %+v", i, it)
		}
		if it.WhyItMatters == nil || *it.WhyItMatters != "PT "+*want.WhyItMatters {
			t.Fatalf("item %d why %v", i, it.WhyItMatters)
		}
		if it.Kind != want.Kind || it.Category != want.Category || it.Tickers[0] != "NVDA" || *it.SourceURL != *want.SourceURL {
			t.Fatalf("item %d copied fields %+v", i, it)
		}
		legacy := got.Items[i]
		if legacy.Text != it.Headline+". "+it.Summary || legacy.Kind != want.Kind || *legacy.SourceURL != *want.SourceURL || legacy.Tickers[0] != "NVDA" {
			t.Fatalf("item %d legacy %+v", i, legacy)
		}
	}
	if got.Narrative.Regime == nil || got.Narrative.Read == nil || len(got.Narrative.Watch) != 2 || got.Narrative.Watch[1] != "PT If Z, W." {
		t.Fatalf("narrative %+v", got.Narrative)
	}
	if got.Untranslated != 0 || got.OmittedAnalysis != 0 {
		t.Fatalf("counters %d %d", got.Untranslated, got.OmittedAnalysis)
	}
	if len(attempts) != 1 || attempts[0] != (ProvenanceAttempt{Model: "claude-haiku-5-5", Outcome: AttemptOK, Stage: "translate"}) {
		t.Fatalf("attempts %+v", attempts)
	}
}

func TestTranslateDropsItemOnParity(t *testing.T) {
	en := translateFixture(t)
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) {
		m["item.1.summary"] = "PT The S&P 500 fell 0,24%."
	})}}
	got, _, err := translate(context.Background(), rungOf(rung), en, SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Untranslated != 1 || len(got.Items) != 3 || len(got.En.Items) != 3 || len(got.En.Narrative.Items) != 3 || len(got.Narrative.Items) != 3 {
		t.Fatalf("untranslated %d, items %d", got.Untranslated, len(got.Items))
	}
	for i, h := range []string{"Item one", "Item three", "Item four"} {
		if got.En.Narrative.Items[i].Headline != h || got.Narrative.Items[i].Headline != "PT "+h || got.En.Items[i].Text != en.Items[[]int{0, 2, 3}[i]].Text {
			t.Fatalf("item %d not aligned: %+v / %+v", i, got.En.Narrative.Items[i], got.Narrative.Items[i])
		}
	}
	if len(en.Items) != 4 || len(en.Narrative.Items) != 4 {
		t.Fatal("the input draft was modified")
	}
}

func TestTranslateOmitsAnalysisOnFailure(t *testing.T) {
	for name, c := range map[string]struct {
		id, text string
		check    func(t *testing.T, got translated)
	}{
		"read parity": {"read", "PT Subiu 9%.", func(t *testing.T, got translated) {
			if got.Narrative.Read != nil || got.En.Narrative.Read != nil {
				t.Fatal("read kept")
			}
		}},
		"regime banned term": {"regime", "Mercado calmo, na minha opinião.", func(t *testing.T, got translated) {
			if got.Narrative.Regime != nil || got.En.Narrative.Regime != nil {
				t.Fatal("regime kept")
			}
		}},
		"regime ticker": {"regime", "Calmo com $NVDA.", func(t *testing.T, got translated) {
			if got.Narrative.Regime != nil || got.En.Narrative.Regime != nil {
				t.Fatal("regime kept")
			}
		}},
		"watch entry": {"watch.0", "PT If X, Y, " + strings.Repeat("longo ", 40), func(t *testing.T, got translated) {
			if len(got.Narrative.Watch) != 1 || got.Narrative.Watch[0] != "PT If Z, W." || len(got.En.Narrative.Watch) != 1 || got.En.Narrative.Watch[0] != "If Z, W." {
				t.Fatalf("watch %v / %v", got.Narrative.Watch, got.En.Narrative.Watch)
			}
		}},
		"why parity": {"item.2.why", "PT Why 5 matters.", func(t *testing.T, got translated) {
			if got.Narrative.Items[2].WhyItMatters != nil || got.En.Narrative.Items[2].WhyItMatters != nil || got.Narrative.Items[1].WhyItMatters == nil {
				t.Fatal("why not omitted in both, or the wrong item")
			}
		}},
		"why may name a ticker": {"item.2.why", "PT Why $NVDA matters.", func(t *testing.T, got translated) {
			if got.Narrative.Items[2].WhyItMatters == nil {
				t.Fatal("why with ticker omitted")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) { m[c.id] = c.text })}}
			got, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow)
			if err != nil {
				t.Fatal(err)
			}
			if name == "why may name a ticker" {
				if got.OmittedAnalysis != 0 {
					t.Fatalf("omitted %d", got.OmittedAnalysis)
				}
			} else if got.OmittedAnalysis != 1 {
				t.Fatalf("omitted %d", got.OmittedAnalysis)
			}
			c.check(t, got)
			if len(got.Items) != 4 || got.Untranslated != 0 {
				t.Fatal("items must be unaffected")
			}
		})
	}
}

func TestTranslateOmitsReadOnParity(t *testing.T) {
	en := translateFixture(t)
	*en.Narrative.Read = "Yields rose 14 basis points."
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) { m["read"] = "Yields subiram 41 pontos base." })}}
	got, _, err := translate(context.Background(), rungOf(rung), en, SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Narrative.Read != nil || got.En.Narrative.Read != nil || got.OmittedAnalysis != 1 {
		t.Fatalf("read %v / %v, omitted %d", got.Narrative.Read, got.En.Narrative.Read, got.OmittedAnalysis)
	}
}

func TestTranslateGreetingFailureIsNilInBoth(t *testing.T) {
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) { m["greeting"] = "Bom dia, " + strings.Repeat("x", 200) })}}
	got, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Greeting != nil || got.En.Greeting != nil {
		t.Fatal("greeting kept")
	}
}

func TestTranslateLimitIsEnglishTimesFiveQuarters(t *testing.T) {
	// The headline limit is 90, so pt-PT may use 112 but not 113.
	for n, kept := range map[int]bool{112: true, 113: false} {
		rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) { m["item.0.headline"] = strings.Repeat("a", n) })}}
		got, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow)
		if err != nil {
			t.Fatal(err)
		}
		if (got.Untranslated == 0) != kept {
			t.Fatalf("%d chars: untranslated %d", n, got.Untranslated)
		}
	}
}

func TestTranslateFallsThroughRungs(t *testing.T) {
	r1 := &scriptedRung{replies: []func(string) (string, error){func(string) (string, error) { return "", errors.New("boom") }}}
	r2 := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) { delete(m, "regime") })}}
	r3 := &scriptedRung{replies: []func(string) (string, error){echoPt(t, nil)}}
	rungs := []TranslateRung{{Client: r1, Model: "m1"}, {Client: r2, Model: "m2"}, {Client: r3, Model: "m3"}}
	got, attempts, err := translate(context.Background(), rungs, translateFixture(t), SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 3 || attempts[0].Outcome != AttemptFailed || attempts[1].Outcome != AttemptFailed || attempts[2].Outcome != AttemptOK {
		t.Fatalf("attempts %+v", attempts)
	}
	for i, a := range attempts {
		if a.Stage != "translate" || a.Model != []string{"m1", "m2", "m3"}[i] {
			t.Fatalf("attempt %d %+v", i, a)
		}
	}
	if attempts[0].Error == "" || attempts[1].Error != "unparseable_draft" || got.Narrative.Regime == nil {
		t.Fatalf("attempts %+v", attempts)
	}
}

func TestTranslateRejectsBadReplies(t *testing.T) {
	for name, reply := range map[string]string{
		"no object":    "sorry",
		"not strings":  `{"greeting":1}`,
		"empty string": "EMPTY",
	} {
		t.Run(name, func(t *testing.T) {
			bad := func(user string) (string, error) {
				if reply != "EMPTY" {
					return reply, nil
				}
				m := stringsOf(t, user)
				m["read"] = "  "
				b, _ := json.Marshal(m)
				return string(b), nil
			}
			rungs := []TranslateRung{{Client: &scriptedRung{replies: []func(string) (string, error){bad}}, Model: "m1"}}
			_, attempts, err := translate(context.Background(), rungs, translateFixture(t), SlotMorning, fixedNow)
			if !errors.Is(err, errTranslationExhausted) || len(attempts) != 1 || attempts[0].Outcome != AttemptFailed {
				t.Fatalf("err %v attempts %+v", err, attempts)
			}
		})
	}
}

func TestTranslateExhausted(t *testing.T) {
	fail := func(string) (string, error) { return "", errors.New("down") }
	rungs := []TranslateRung{
		{Client: &scriptedRung{replies: []func(string) (string, error){fail}}, Model: "m1"},
		{Client: &scriptedRung{replies: []func(string) (string, error){fail}}, Model: "m2"},
	}
	_, attempts, err := translate(context.Background(), rungs, translateFixture(t), SlotMorning, fixedNow)
	if !errors.Is(err, errTranslationExhausted) || len(attempts) != 2 {
		t.Fatalf("err %v attempts %+v", err, attempts)
	}
	if _, _, err := translate(context.Background(), nil, translateFixture(t), SlotMorning, fixedNow); !errors.Is(err, errTranslationExhausted) {
		t.Fatalf("no rungs: %v", err)
	}
}

// Too few items from one rung is that rung's failure: the next rung is
// tried. Only when every rung fails is the translation exhausted, and it
// still unwraps to the last tooFewItemsError.
func TestTranslateTooFewItemsTriesNextRung(t *testing.T) {
	// Dropping two of four items leaves two, below minItems.
	tweak := func(m map[string]string) {
		m["item.0.summary"] = "PT 1"
		m["item.1.summary"] = "PT 2"
	}
	r1 := &scriptedRung{replies: []func(string) (string, error){echoPt(t, tweak)}}
	r2 := &scriptedRung{replies: []func(string) (string, error){echoPt(t, nil)}}
	rungs := []TranslateRung{{Client: r1, Model: "m1"}, {Client: r2, Model: "m2"}}
	got, attempts, err := translate(context.Background(), rungs, translateFixture(t), SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.calls) != 1 || len(got.Items) != 4 || len(attempts) != 2 ||
		attempts[0].Outcome != AttemptFailed || attempts[0].Error != "too_few_items" || attempts[1].Outcome != AttemptOK {
		t.Fatalf("attempts %+v, rung 2 calls %d, items %d", attempts, len(r2.calls), len(got.Items))
	}

	r1 = &scriptedRung{replies: []func(string) (string, error){echoPt(t, tweak)}}
	r2 = &scriptedRung{replies: []func(string) (string, error){echoPt(t, tweak)}}
	rungs = []TranslateRung{{Client: r1, Model: "m1"}, {Client: r2, Model: "m2"}}
	_, attempts, err = translate(context.Background(), rungs, translateFixture(t), SlotMorning, fixedNow)
	var tooFew *tooFewItemsError
	if !errors.As(err, &tooFew) || tooFew.Language != LanguagePtPT || !errors.Is(err, errTranslationExhausted) {
		t.Fatalf("err %v", err)
	}
	if len(attempts) != 2 || attempts[1].Error != "too_few_items" {
		t.Fatalf("attempts %+v", attempts)
	}
}

func TestTranslateRequestShape(t *testing.T) {
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, nil)}}
	if _, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow); err != nil {
		t.Fatal(err)
	}
	msgs := rung.calls[0]
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" {
		t.Fatalf("messages %+v", msgs)
	}
	if msgs[0].ContentString() != translatePrompt {
		t.Fatal("system message is not translatePrompt")
	}
	if len(rung.tools[0]) != 0 || rung.formats[0] != ai.ResponseFormatJSON {
		t.Fatalf("tools %v format %q", rung.tools[0], rung.formats[0])
	}
	user := msgs[1].ContentString()
	m := stringsOf(t, user)
	want := []string{
		"greeting", "regime", "read", "watch.0", "watch.1",
		"item.0.headline", "item.0.summary", "item.0.why", "item.3.headline", "item.3.summary", "item.3.why",
	}
	for _, id := range want {
		if m[id] == "" {
			t.Errorf("id %q not sent", id)
		}
	}
	if len(m) != len(want)+6 || m["item.1.headline"] != "Item two" {
		t.Fatalf("ids %v", m)
	}
	for _, rule := range []string{"European Portuguese", "pontos base", "$TICKER", "25.032"} {
		if !strings.Contains(translatePrompt, rule) {
			t.Errorf("translatePrompt lacks %q", rule)
		}
	}
}

func TestTranslateSummaryLimitFollowsTheSlot(t *testing.T) {
	// Morning summaries are capped at 300 (pt-PT 375); the other slot's at 800 (pt-PT 1000).
	for _, c := range []struct {
		slot    string
		n       int
		wantCut bool
	}{{SlotMorning, 375, false}, {SlotMorning, 376, true}, {SlotEvening, 1000, false}, {SlotEvening, 1001, true}} {
		en := translateFixture(t)
		rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) {
			m["item.0.summary"] = strings.Repeat("a", c.n-9) + " 500 0,42"
		})}}
		// The fixture's English summary carries 500 and 0.42, so this keeps parity.
		got, _, err := translate(context.Background(), rungOf(rung), en, c.slot, fixedNow)
		if err != nil {
			t.Fatal(err)
		}
		if (got.Untranslated == 1) != c.wantCut {
			t.Fatalf("%s %d chars: untranslated %d", c.slot, c.n, got.Untranslated)
		}
	}
}

// A pt-PT analysis field is one paragraph too.
func TestTranslateAnalysisIsOneParagraph(t *testing.T) {
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) {
		m["read"] = "Uma sessão\n\ncalma."
		m["item.0.why"] = "Porque\n importa."
	})}}
	got, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if *got.Narrative.Read != "Uma sessão calma." || *got.Narrative.Items[0].WhyItMatters != "Porque importa." {
		t.Fatalf("read %q why %q", *got.Narrative.Read, *got.Narrative.Items[0].WhyItMatters)
	}
}

// The pt-PT regime, read and watch get the same symbol check; whyItMatters
// stays exempt.
func TestTranslateRejectsSingleCompanyAnalysis(t *testing.T) {
	rung := &scriptedRung{replies: []func(string) (string, error){echoPt(t, func(m map[string]string) {
		m["read"] = "Uma sessão calma, com a NVDA em foco."
		m["watch.0"] = "Se a NVDA falhar, o Nasdaq pode cair."
		m["item.0.why"] = "A NVDA pesa no índice."
	})}}
	got, _, err := translate(context.Background(), rungOf(rung), translateFixture(t), SlotMorning, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Narrative.Read != nil || got.En.Narrative.Read != nil || len(got.Narrative.Watch) != 1 || got.OmittedAnalysis != 2 {
		t.Fatalf("narrative %+v omitted %d", got.Narrative, got.OmittedAnalysis)
	}
	if got.Narrative.Items[0].WhyItMatters == nil {
		t.Fatal("whyItMatters may name its ticker")
	}
}
