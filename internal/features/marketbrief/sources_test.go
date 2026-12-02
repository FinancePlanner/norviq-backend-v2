package marketbrief

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"norviq-api/internal/platform/ai"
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
