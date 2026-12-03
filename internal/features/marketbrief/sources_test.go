package marketbrief

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/newsprovider"
	"norviq-api/internal/platform/yahoochart"
)

func TestCanonicalSourceURL(t *testing.T) {
	same := []string{
		"https://www.Reuters.com/markets/x/", "https://reuters.com/markets/x", "https://reuters.com/markets/x#top",
		"https://reuters.com/markets/x?utm_source=a&utm_medium=b",
	}
	for _, raw := range same {
		got, ok := canonicalSourceURL(raw)
		if !ok || got != "reuters.com/markets/x" {
			t.Errorf("%s: %q %v", raw, got, ok)
		}
	}
	if got, _ := canonicalSourceURL("https://reuters.com/markets/x?id=2&b=1"); got != "reuters.com/markets/x?b=1&id=2" {
		t.Errorf("query: %q", got)
	}
	if got, _ := canonicalSourceURL("https://reuters.com/markets/y"); got == "reuters.com/markets/x" {
		t.Error("different path collapsed")
	}
	if got, ok := canonicalSourceURL("https://reuters.com/markets/x?id=1&utm_source=x"); !ok || got != "reuters.com/markets/x?id=1" {
		t.Errorf("utm mixed: %q", got)
	}
	for _, other := range []string{"https://reuters.co.uk/markets/x", "https://evil.example/markets/x"} {
		if got, _ := canonicalSourceURL(other); got == "reuters.com/markets/x" {
			t.Errorf("%s collapsed into reuters.com", other)
		}
	}
	for _, raw := range []string{"http://reuters.com/x", "ftp://x", "not a url", "https:///nohost"} {
		if _, ok := canonicalSourceURL(raw); ok {
			t.Errorf("%s: want not ok", raw)
		}
	}
}

func citing(text, url string) draftItem {
	return draftItem{Kind: KindHighlight, Text: text, SourceURL: ptr(url)}
}

func TestValidateMatchesCanonicalSource(t *testing.T) {
	idx := newSourceIndex([]ai.WebSource{{URL: "https://www.reuters.com/markets/x/", Title: "X"}}, nil)
	out, err := validateSection(section(withFiller(citing("S&P futures rose 9.99%", "https://reuters.com/markets/x#a"))), SlotMorning, LanguageEn, nil, idx)
	if err != nil || out.Dropped != 0 || out.Items[0].SourceURL == nil || *out.Items[0].SourceURL != "https://www.reuters.com/markets/x/" {
		t.Fatalf("listed: %+v %v", out, err)
	}
	out, err = validateSection(section(withFiller(citing("S&P futures rose 9.99%", "https://reuters.com/markets/other"))), SlotMorning, LanguageEn, nil, idx)
	if err != nil || out.Dropped != 1 || out.Ungrounded != 1 || out.Unlisted != 1 || len(out.Items) != 3 {
		t.Fatalf("unlisted ungrounded: %+v %v", out, err)
	}
	out, err = validateSection(section(withFiller(citing("Futures were quiet.", "https://reuters.com/markets/other"))), SlotMorning, LanguageEn, nil, idx)
	if err != nil || out.Dropped != 0 || len(out.Items) != 4 || out.Items[0].SourceURL != nil {
		t.Fatalf("unlisted grounded: %+v %v", out, err)
	}
}

func TestValidateNilIndexKeepsAnyHTTPS(t *testing.T) {
	out, err := validateSection(section(withFiller(citing("S&P futures rose 9.99%", "https://anything.example/p"))), SlotMorning, LanguageEn, nil, nil)
	if err != nil || out.Dropped != 0 || *out.Items[0].SourceURL != "https://anything.example/p" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestValidateHeadlineURLAllowedOnWebRung(t *testing.T) {
	idx := newSourceIndex([]ai.WebSource{}, []FactHeadline{{Title: "H1", URL: ptr("https://feeds.example/h1")}})
	out, err := validateSection(section(withFiller(citing("S&P futures rose 9.99%", "https://feeds.example/h1"))), SlotMorning, LanguageEn, nil, idx)
	if err != nil || out.Dropped != 0 || *out.Items[0].SourceURL != "https://feeds.example/h1" {
		t.Fatalf("%+v %v", out, err)
	}
	if s, _ := idx.lookup("https://feeds.example/h1"); s.Via != SourceViaHeadline {
		t.Fatalf("via %q", s.Via)
	}
}

func TestEditionSourcesInItemOrder(t *testing.T) {
	idx := newSourceIndex(
		[]ai.WebSource{{URL: "https://a.example/a", Title: "A", PageAge: "1 day ago"}, {URL: "https://www.b.example/b", Title: "B"}},
		[]FactHeadline{{Title: "C", Source: ptr("Reuters"), URL: ptr("https://c.example/c"), PublishedAt: "2026-12-02T07:10:00Z"}})
	resp := func(urls ...string) Response {
		var items []Item
		for _, u := range urls {
			it := Item{Kind: KindHighlight, Text: "x"}
			if u != "" {
				it.SourceURL = ptr(u)
			}
			items = append(items, it)
		}
		return Response{Items: items}
	}
	got := editionSources([]Response{
		resp("https://www.b.example/b", "", "https://a.example/a"),
		resp("https://a.example/a", "https://c.example/c"),
	}, idx)
	want := []EditionSource{
		{URL: "https://www.b.example/b", Title: "B", Publisher: "b.example", Via: SourceViaWebSearch},
		{URL: "https://a.example/a", Title: "A", Publisher: "a.example", PageAge: "1 day ago", Via: SourceViaWebSearch},
		{URL: "https://c.example/c", Title: "C", Publisher: "Reuters", PublishedAt: "2026-12-02T07:10:00Z", Via: SourceViaHeadline},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if editionSources([]Response{resp("", "")}, idx) != nil {
		t.Fatal("uncited should be nil")
	}
}

// sourcedDraft writes the same brief in both languages with one cited item.
func sourcedDraft(text, url string) string {
	items := make([]string, 0, 4)
	for i := 1; i <= 3; i++ {
		items = append(items, fmt.Sprintf(`{"kind":"highlight","text":"Line %d of the brief.","tickers":[],"sourceUrl":null}`, i))
	}
	items = append(items, fmt.Sprintf(`{"kind":"highlight","text":%q,"tickers":[],"sourceUrl":%q}`, text, url))
	list := strings.Join(items, ",")
	return `{"en":{"greeting":"Good morning,","items":[` + list + `]},"pt-PT":{"greeting":"Bom dia,","items":[` + list + `]}}`
}

func TestEditionSourcesFromBackupRung(t *testing.T) {
	claude := &scriptedClient{replies: []any{fmt.Errorf("boom")}}
	web := &scriptedClient{replies: []any{sourcedDraft("S&P futures rose 9.99%", "https://www.example.com/p")}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{})
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	want := []EditionSource{{URL: "https://www.example.com/p", Publisher: "example.com", Via: SourceViaModel}}
	if !reflect.DeepEqual(brief.Edition.Sources, want) {
		t.Fatalf("%+v", brief.Edition.Sources)
	}
}

func TestGenerateFailsClosedOnUnlistedSource(t *testing.T) {
	// Two cited items per language: a listed one and an unlisted ungrounded one.
	mk := func() string {
		items := `{"kind":"highlight","text":"Line 1 of the brief.","tickers":[],"sourceUrl":null},` +
			`{"kind":"highlight","text":"Line 2 of the brief.","tickers":[],"sourceUrl":null},` +
			`{"kind":"highlight","text":"Line 3 of the brief.","tickers":[],"sourceUrl":null},` +
			`{"kind":"highlight","text":"Line 4 of the brief.","tickers":[],"sourceUrl":"https://listed.example/a#x"},` +
			`{"kind":"highlight","text":"S&P futures rose 9.99%","tickers":[],"sourceUrl":"https://made-up.example/z"}`
		return `{"en":{"greeting":"Hi,","items":[` + items + `]},"pt-PT":{"greeting":"Ola,","items":[` + items + `]}}`
	}
	claude := &scriptedClient{replies: []any{ai.Message{
		Role: "assistant", Content: ptr(mk()), Sources: []ai.WebSource{{URL: "https://listed.example/a", Title: "A"}},
	}}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, nil, &scriptedClient{})
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	if len(brief.Responses[0].Items) != 4 {
		t.Fatalf("items %d", len(brief.Responses[0].Items))
	}
	if !reflect.DeepEqual(brief.Edition.Provenance.DroppedItems, map[string]int{"en": 1, "pt-PT": 1}) {
		t.Fatalf("dropped %v", brief.Edition.Provenance.DroppedItems)
	}
	for _, r := range brief.Responses {
		if r.Items[3].SourceURL == nil || *r.Items[3].SourceURL != "https://listed.example/a" {
			t.Fatalf("%s: not rewritten: %+v", r.Language, r.Items[3])
		}
	}
	want := []EditionSource{{URL: "https://listed.example/a", Title: "A", Publisher: "listed.example", Via: SourceViaWebSearch}}
	if !reflect.DeepEqual(brief.Edition.Sources, want) {
		t.Fatalf("%+v", brief.Edition.Sources)
	}
}

func TestOldEditionHasNoSources(t *testing.T) {
	raw, err := json.Marshal(Edition{})
	if err != nil || strings.Contains(string(raw), `"sources"`) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestIndexStoresCleanHTTPSURLs(t *testing.T) {
	idx := newSourceIndex(
		[]ai.WebSource{{URL: " https://www.x.com/a\n", Title: "A"}, {URL: "HTTPS://X.com/up", Title: "Up"}},
		[]FactHeadline{{Title: "H", URL: ptr("\thttps://h.example/p ")}})
	for key, s := range idx.entries {
		if httpsURL(&s.URL) == nil || s.URL != strings.TrimSpace(s.URL) {
			t.Errorf("%s: stored unclean url %q", key, s.URL)
		}
	}
	if s, ok := idx.lookup("https://x.com/a"); !ok || s.URL != "https://www.x.com/a" {
		t.Errorf("padded web url: %+v %v", s, ok)
	}
	out, err := validateSection(section(withFiller(citing("S&P futures rose 9.99%", "https://h.example/p"))), SlotMorning, LanguageEn, nil, idx)
	if err != nil || out.Dropped != 0 || httpsURL(out.Items[0].SourceURL) == nil {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestIndexSanitizesAndCapsText(t *testing.T) {
	title := "A\x00B\nC  D" + strings.Repeat("é", 400)
	idx := newSourceIndex([]ai.WebSource{{URL: "https://x.com/a", Title: title, PageAge: "3\x00 days   ago " + strings.Repeat("z", 100)}},
		[]FactHeadline{{Title: "H", Source: ptr("Pub\x07 " + strings.Repeat("p", 200)), URL: ptr("https://h.example/p")}})
	w, _ := idx.lookup("https://x.com/a")
	h, _ := idx.lookup("https://h.example/p")
	if n := len([]rune(w.Title)); n > 300 || !strings.HasPrefix(w.Title, "AB C D") || !strings.HasSuffix(w.Title, "…") {
		t.Errorf("title %d runes: %q", n, w.Title)
	}
	if len([]rune(w.PageAge)) > 64 || strings.ContainsAny(w.PageAge, "\x00") || !strings.HasPrefix(w.PageAge, "3 days ago") {
		t.Errorf("pageAge %q", w.PageAge)
	}
	if len([]rune(h.Publisher)) > 100 || strings.ContainsAny(h.Publisher, "\x07") || !strings.HasSuffix(h.Publisher, "…") {
		t.Errorf("publisher %q", h.Publisher)
	}
	raw, err := json.Marshal(Edition{Sources: []EditionSource{w, h}})
	if err != nil || strings.Contains(string(raw), `\u0000`) {
		t.Fatalf("%s %v", raw, err)
	}
}

type newsStub struct{ items []newsprovider.Item }

func (newsStub) Name() string { return "stub" }
func (s newsStub) Fetch(context.Context, []string) ([]newsprovider.Item, error) {
	return s.items, nil
}
func (s newsStub) FetchGeneral(context.Context) ([]newsprovider.Item, error) { return s.items, nil }

func TestFallbackRungFailsClosedOnUnlistedSource(t *testing.T) {
	items := `{"kind":"highlight","text":"Line 1 of the brief.","tickers":[],"sourceUrl":null},` +
		`{"kind":"highlight","text":"Line 2 of the brief.","tickers":[],"sourceUrl":null},` +
		`{"kind":"highlight","text":"Line 3 of the brief.","tickers":[],"sourceUrl":null},` +
		`{"kind":"highlight","text":"Line 4 of the brief.","tickers":[],"sourceUrl":"https://www.feeds.example/h1#frag"},` +
		`{"kind":"highlight","text":"S&P futures rose 9.99%","tickers":[],"sourceUrl":"https://made-up.example/z"}`
	draft := `{"en":{"greeting":"Hi,","items":[` + items + `]},"pt-PT":{"greeting":"Ola,","items":[` + items + `]}}`
	fallback := &scriptedClient{replies: []any{draft}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, nil, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = &scriptedClient{replies: []any{fmt.Errorf("boom")}}, claudeWebLabel
	g.News = newsStub{items: []newsprovider.Item{{
		Headline: "Feed headline", Source: ptr("Feeds"), URL: ptr("https://feeds.example/h1"), PublishedAt: testNow.Add(-time.Hour),
	}}}
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range brief.Responses {
		if len(r.Items) != 4 || r.Items[3].SourceURL == nil || *r.Items[3].SourceURL != "https://feeds.example/h1" {
			t.Fatalf("%s items %+v", r.Language, r.Items)
		}
	}
	if !reflect.DeepEqual(brief.Edition.Provenance.DroppedItems, map[string]int{"en": 1, "pt-PT": 1}) {
		t.Fatalf("dropped %v", brief.Edition.Provenance.DroppedItems)
	}
	want := []EditionSource{{URL: "https://feeds.example/h1", Title: "Feed headline", Publisher: "Feeds", PublishedAt: formatISOSeconds(testNow.Add(-time.Hour)), Via: SourceViaHeadline}}
	if !reflect.DeepEqual(brief.Edition.Sources, want) {
		t.Fatalf("%+v", brief.Edition.Sources)
	}
}

func TestClaudeRungWithoutSourcesFailsClosed(t *testing.T) {
	claude := &scriptedClient{replies: []any{sourcedDraft("S&P futures rose 9.99%", "https://made-up.example/z")}}
	fallback := &scriptedClient{replies: []any{draftJSON(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, nil, fallback)
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	brief, err := g.Generate(context.Background(), testDue)
	if err != nil {
		t.Fatal(err)
	}
	if brief.Model != claudeWebLabel || len(brief.Responses[0].Items) != 3 {
		t.Fatalf("model %q items %d", brief.Model, len(brief.Responses[0].Items))
	}
	if !reflect.DeepEqual(brief.Edition.Provenance.DroppedItems, map[string]int{"en": 1, "pt-PT": 1}) || brief.Edition.Sources != nil {
		t.Fatalf("%v %v", brief.Edition.Provenance.DroppedItems, brief.Edition.Sources)
	}
}
