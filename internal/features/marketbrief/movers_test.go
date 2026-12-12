package marketbrief

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
)

type stubMovers struct {
	mu              sync.Mutex
	calls           int
	n               []int
	gainers, losers []marketdata.LargeCapMover
	err             error
}

func (s *stubMovers) LargeCapMovers(_ context.Context, n int) ([]marketdata.LargeCapMover, []marketdata.LargeCapMover, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.n = append(s.n, n)
	return s.gainers, s.losers, s.err
}

func nyTime(t *testing.T, date string, hour, minute int) int64 {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, loc).Unix()
}

func eveningDue(date string) Due { return Due{TradingDate: date, Slot: SlotEvening} }

// eveningDraft is a draft the Close slot accepts: it only takes "story" items.
func eveningDraft(count int) string {
	return strings.ReplaceAll(draftJSON(count), `"kind":"highlight"`, `"kind":"story"`)
}

func moversGenerator(src MoversSource) (*LLMGenerator, *scriptedClient) {
	web := &scriptedClient{replies: []any{eveningDraft(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{})
	g.Movers = src
	return g, web
}

func hasMissingMovers(e *Edition) bool {
	for _, m := range e.Quality.Missing {
		if m == MissingMovers {
			return true
		}
	}
	return false
}

func TestMoversEveningOnly(t *testing.T) {
	stub := &stubMovers{}
	g, web := moversGenerator(stub)
	web.replies = []any{draftJSON(5)}
	brief, err := g.Generate(context.Background(), Due{TradingDate: "2026-12-03", Slot: SlotMorning})
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 0 || brief.Edition.Movers != nil || hasMissingMovers(brief.Edition) {
		t.Fatalf("calls=%d movers=%v missing=%v", stub.calls, brief.Edition.Movers, brief.Edition.Quality.Missing)
	}
}

func TestMoversInFactsAndEdition(t *testing.T) {
	older, newest := nyTime(t, "2026-12-03", 15, 59), nyTime(t, "2026-12-03", 16, 0)
	stub := &stubMovers{
		gainers: []marketdata.LargeCapMover{
			{Symbol: "AAA", Name: "Alpha Inc", Price: 101.234, ChangePct: 7.456, Timestamp: older},
			{Symbol: "BBB", Name: "Beta Corp", Price: 50.005, ChangePct: 3.111, Timestamp: newest},
		},
		losers: []marketdata.LargeCapMover{{Symbol: "CCC", Name: "Gamma Co", Price: 20.5, ChangePct: -4.449, Timestamp: older}},
	}
	g, web := moversGenerator(stub)
	closeRun := g.Now
	g.Now = func() time.Time { return time.Date(2026, 12, 3, 22, 30, 0, 0, time.UTC) }
	defer func() { g.Now = closeRun }()
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 1 || stub.n[0] != moversPerSide {
		t.Fatalf("calls=%d n=%v", stub.calls, stub.n)
	}
	if !strings.Contains(web.calls[0][1].ContentString(), `"movers":{"gainers":[`) {
		t.Fatalf("FACTS lack movers: %s", web.calls[0][1].ContentString())
	}
	m := brief.Edition.Movers
	if m == nil || len(m.Gainers) != 2 || len(m.Losers) != 1 || m.Universe != "us_large_cap" {
		t.Fatalf("%+v", m)
	}
	if m.AsOf != formatISOSeconds(time.Unix(newest, 0)) {
		t.Fatalf("asOf %s", m.AsOf)
	}
	if g0 := m.Gainers[0]; g0.Symbol != "AAA" || g0.Name != "Alpha Inc" || g0.Price != 101.23 || g0.ChangePct != 7.46 || g0.CatalystItem != nil {
		t.Fatalf("%+v", g0)
	}
	if l0 := m.Losers[0]; l0.ChangePct != -4.45 || l0.Price != 20.5 {
		t.Fatalf("%+v", l0)
	}
	if hasMissingMovers(brief.Edition) || brief.Edition.Quality.Degraded {
		t.Fatalf("%+v", brief.Edition.Quality)
	}
}

func TestMoversDegradeUnavailable(t *testing.T) {
	stub := &stubMovers{err: errors.New("fmp down")}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	q := brief.Edition.Quality
	if brief.Edition.Movers != nil || q.MissingReasons[MissingMovers] != ReasonUnavailable || q.Degraded || brief.Responses[0].Degraded {
		t.Fatalf("%+v movers=%v", q, brief.Edition.Movers)
	}
}

func TestMoversHolidaySkips(t *testing.T) {
	stub := &stubMovers{}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-25"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 0 || brief.Edition.Movers != nil || brief.Edition.Quality.MissingReasons[MissingMovers] != ReasonHoliday {
		t.Fatalf("calls=%d %+v", stub.calls, brief.Edition.Quality)
	}
}

func TestMoversShortenedSessionFetches(t *testing.T) {
	ts := nyTime(t, "2026-11-27", 13, 0)
	stub := &stubMovers{gainers: []marketdata.LargeCapMover{{Symbol: "AAA", Name: "Alpha", Price: 10, ChangePct: 2, Timestamp: ts}}}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-11-27"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 1 || brief.Edition.Movers == nil || len(brief.Edition.Movers.Gainers) != 1 {
		t.Fatalf("calls=%d movers=%+v", stub.calls, brief.Edition.Movers)
	}
}

func TestMoversPreviousSessionDropped(t *testing.T) {
	prev, today := nyTime(t, "2026-12-02", 16, 0), nyTime(t, "2026-12-03", 16, 0)
	t.Run("all previous", func(t *testing.T) {
		stub := &stubMovers{
			gainers: []marketdata.LargeCapMover{{Symbol: "AAA", Price: 10, ChangePct: 2, Timestamp: prev}},
			losers:  []marketdata.LargeCapMover{{Symbol: "BBB", Price: 10, ChangePct: -2, Timestamp: prev}},
		}
		g, _ := moversGenerator(stub)
		brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
		if err != nil {
			t.Fatal(err)
		}
		q := brief.Edition.Quality
		if brief.Edition.Movers != nil || q.MissingReasons[MissingMovers] != ReasonPreviousSession || q.Degraded {
			t.Fatalf("%+v", q)
		}
	})
	t.Run("mixed", func(t *testing.T) {
		stub := &stubMovers{
			gainers: []marketdata.LargeCapMover{
				{Symbol: "OLD", Price: 10, ChangePct: 9, Timestamp: prev},
				{Symbol: "NEW", Price: 10, ChangePct: 5, Timestamp: today},
			},
			losers: []marketdata.LargeCapMover{{Symbol: "OLD2", Price: 10, ChangePct: -9, Timestamp: prev}},
		}
		g, _ := moversGenerator(stub)
		brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
		if err != nil {
			t.Fatal(err)
		}
		m := brief.Edition.Movers
		if m == nil || len(m.Gainers) != 1 || m.Gainers[0].Symbol != "NEW" || len(m.Losers) != 0 || hasMissingMovers(brief.Edition) {
			t.Fatalf("%+v", m)
		}
	})
}

func TestMoversNilSourceAbsent(t *testing.T) {
	g, web := moversGenerator(nil)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	if brief.Edition.Movers != nil || hasMissingMovers(brief.Edition) || strings.Contains(web.calls[0][1].ContentString(), `"movers"`) {
		t.Fatalf("%+v", brief.Edition.Quality)
	}
}

func TestMoverNumbers(t *testing.T) {
	if (Facts{}).MoverNumbers() != nil {
		t.Fatal("nil Movers must give nil")
	}
	f := Facts{Movers: &FactMovers{
		Gainers: []FactMover{{Price: 10.5, ChangePercent: 2.25}},
		Losers:  []FactMover{{Price: 20, ChangePercent: -3.5}},
	}}
	got := f.MoverNumbers()
	want := []float64{10.5, 2.25, 2.25, 20, -3.5, 3.5}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
}

func catalystSources(via string) []EditionSource {
	return []EditionSource{{URL: "https://www.reuters.com/markets/nvda/", Publisher: "reuters.com", Via: via}}
}

func nvdaMovers() *EditionMovers {
	return &EditionMovers{Gainers: []EditionMover{{Symbol: "NVDA"}}}
}

func citedItem(url *string, tickers ...string) NarrativeItem {
	return NarrativeItem{Kind: KindStory, Headline: "h", Summary: "s", Tickers: tickers, SourceURL: url}
}

func TestLinkCatalystsCitedMatch(t *testing.T) {
	m := nvdaMovers()
	items := []NarrativeItem{citedItem(nil), citedItem(nil, "AMD"), citedItem(ptr("https://reuters.com/markets/nvda#x"), "NVDA")}
	linkCatalysts(m, items, catalystSources(SourceViaWebSearch))
	if got := m.Gainers[0].CatalystItem; got == nil || *got != 2 {
		t.Fatalf("%v", got)
	}
	m = nvdaMovers()
	linkCatalysts(m, items, catalystSources(SourceViaHeadline))
	if m.Gainers[0].CatalystItem == nil {
		t.Fatal("headline source not linked")
	}
}

func TestLinkCatalystsUnverifiedIgnored(t *testing.T) {
	m := nvdaMovers()
	linkCatalysts(m, []NarrativeItem{citedItem(ptr("https://www.reuters.com/markets/nvda"), "NVDA")}, catalystSources(SourceViaModel))
	if m.Gainers[0].CatalystItem != nil {
		t.Fatalf("%d", *m.Gainers[0].CatalystItem)
	}
}

func TestLinkCatalystsUncited(t *testing.T) {
	m := nvdaMovers()
	items := []NarrativeItem{citedItem(nil, "NVDA"), citedItem(ptr("https://www.reuters.com/markets/nvda"), "AMD")}
	linkCatalysts(m, items, catalystSources(SourceViaWebSearch))
	if m.Gainers[0].CatalystItem != nil {
		t.Fatalf("%d", *m.Gainers[0].CatalystItem)
	}
}

func TestLinkCatalystsTickerSpelling(t *testing.T) {
	m := &EditionMovers{Losers: []EditionMover{{Symbol: "BRK-B"}}}
	linkCatalysts(m, []NarrativeItem{citedItem(ptr("https://www.reuters.com/markets/nvda"), "$brk.b")}, catalystSources(SourceViaWebSearch))
	if m.Losers[0].CatalystItem == nil {
		t.Fatal("BRK-B did not match BRK.B")
	}
}

func TestLinkCatalystsFirstWins(t *testing.T) {
	m := nvdaMovers()
	u := ptr("https://www.reuters.com/markets/nvda")
	linkCatalysts(m, []NarrativeItem{citedItem(nil), citedItem(u, "NVDA"), citedItem(u, "NVDA")}, catalystSources(SourceViaWebSearch))
	if got := m.Gainers[0].CatalystItem; got == nil || *got != 1 {
		t.Fatalf("%v", got)
	}
}

// tickerItemJSON is a story item with tickers and an optional source.
func tickerItemJSON(headline, summary, url string, tickers ...string) string {
	source := "null"
	if url != "" {
		source = fmt.Sprintf("%q", url)
	}
	quoted := make([]string, len(tickers))
	for i, t := range tickers {
		quoted[i] = fmt.Sprintf("%q", t)
	}
	return fmt.Sprintf(`{"kind":"story","category":"equities","headline":%q,"summary":%q,"whyItMatters":null,"tickers":[%s],"sourceUrl":%s}`,
		headline, summary, strings.Join(quoted, ","), source)
}

// catalystRun generates the Close edition from a scripted Claude web reply
// holding the given read and extra items, with NVDA at -13.65%.
func catalystRun(t *testing.T, read string, extra ...string) GeneratedBrief {
	t.Helper()
	const nvdaURL = "https://www.reuters.com/markets/nvda"
	items := append(lineItemsStory(2), extra...)
	items = append(items, tickerItemJSON("Nvidia slides", "Nvidia fell on export curbs.", nvdaURL, "NVDA"))
	draft := strings.Replace(enDraftOf(items...), `"read":"A quiet session."`, fmt.Sprintf(`"read":%q`, read), 1)
	claude := &scriptedClient{replies: []any{ai.Message{
		Role: "assistant", Content: ptr(draft), Sources: []ai.WebSource{{URL: nvdaURL, Title: "NVDA"}},
	}}}
	stub := &stubMovers{
		gainers: []marketdata.LargeCapMover{{Symbol: "AMD", Name: "AMD", Price: 150, ChangePct: 6.5, Timestamp: nyTime(t, "2026-12-03", 16, 0)}},
		losers:  []marketdata.LargeCapMover{{Symbol: "NVDA", Name: "Nvidia", Price: 100, ChangePct: -13.65, Timestamp: nyTime(t, "2026-12-03", 16, 0)}},
	}
	g := newGenerator([]yahoochart.Quote{daxQuote}, nil, &scriptedClient{})
	g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
	g.Movers = stub
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	return brief
}

func lineItemsStory(n int) []string {
	out := lineItems(n)
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], `"kind":"highlight"`, `"kind":"story"`)
	}
	return out
}

func TestGenerateMoversCatalystEndToEnd(t *testing.T) {
	brief := catalystRun(t, "A quiet session.")
	m := brief.Edition.Movers
	if m == nil || len(m.Losers) != 1 || m.Losers[0].CatalystItem == nil {
		t.Fatalf("%+v", m)
	}
	idx := *m.Losers[0].CatalystItem
	for _, r := range brief.Responses {
		if idx >= len(r.Narrative.Items) || len(r.Narrative.Items[idx].Tickers) != 1 || r.Narrative.Items[idx].Tickers[0] != "NVDA" {
			t.Fatalf("%s: idx %d items %+v", r.Language, idx, r.Narrative.Items)
		}
	}
	if brief.Responses[0].Narrative.Read == nil {
		t.Fatal("clean read was omitted")
	}

	// (b) a read naming a mover symbol is omitted, including one that no
	// item lists (AMD), so the reporting wire is what drops it.
	if r := catalystRun(t, "AMD led the gains today.").Responses[0].Narrative.Read; r != nil {
		t.Fatalf("read naming AMD kept: %q", *r)
	}
	// (c) a read citing a mover-only figure is omitted.
	if r := catalystRun(t, "The worst name fell 13.65% today.").Responses[0].Narrative.Read; r != nil {
		t.Fatalf("read citing 13.65%% kept: %q", *r)
	}
	// (d) an unsourced story citing a mover figure is kept.
	b := catalystRun(t, "A quiet session.", tickerItemJSON("Chip rout", "A large chip name fell 13.65%.", ""))
	kept := false
	for _, it := range b.Responses[0].Narrative.Items {
		kept = kept || strings.Contains(it.Summary, "13.65%")
	}
	if !kept {
		t.Fatalf("unsourced mover-figure story dropped: %+v", b.Responses[0].Narrative.Items)
	}
}

func TestMoversZeroRowsUnavailable(t *testing.T) {
	g, _ := moversGenerator(&stubMovers{})
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	q := brief.Edition.Quality
	if brief.Edition.Movers != nil || q.MissingReasons[MissingMovers] != ReasonUnavailable || q.Degraded {
		t.Fatalf("%+v", q)
	}
}

// TestGenerateMoversHyphenatedSymbol: FMP spells the class share BRK-B; FACTS
// and the reporting wire carry BRK.B so a model copy links and is blocked.
func TestGenerateMoversHyphenatedSymbol(t *testing.T) {
	const url = "https://www.reuters.com/markets/brk"
	run := func(read string) (GeneratedBrief, *scriptedClient) {
		items := append(lineItemsStory(2), tickerItemJSON("Berkshire climbs", "Berkshire rose on buybacks.", url, "BRK.B"))
		draft := strings.Replace(enDraftOf(items...), `"read":"A quiet session."`, fmt.Sprintf(`"read":%q`, read), 1)
		claude := &scriptedClient{replies: []any{ai.Message{
			Role: "assistant", Content: ptr(draft), Sources: []ai.WebSource{{URL: url, Title: "BRK"}},
		}}}
		g := newGenerator([]yahoochart.Quote{daxQuote}, nil, &scriptedClient{})
		g.ClaudeWebClient, g.ClaudeWebModel = claude, claudeWebLabel
		g.Movers = &stubMovers{gainers: []marketdata.LargeCapMover{
			{Symbol: "BRK-B", Name: "Berkshire", Price: 480, ChangePct: 3.2, Timestamp: nyTime(t, "2026-12-03", 16, 0)},
		}}
		brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
		if err != nil {
			t.Fatal(err)
		}
		return brief, claude
	}
	brief, claude := run("A quiet session.")
	if facts := claude.calls[0][1].ContentString(); strings.Contains(facts, "BRK-B") || !strings.Contains(facts, `"BRK.B"`) {
		t.Fatalf("FACTS spelling: %s", facts)
	}
	m := brief.Edition.Movers
	if m == nil || len(m.Gainers) != 1 || m.Gainers[0].Symbol != "BRK-B" || m.Gainers[0].CatalystItem == nil {
		t.Fatalf("%+v", m)
	}
	if r := brief.Responses[0].Narrative.Read; r == nil {
		t.Fatal("clean read was omitted")
	}
	if r, _ := run("BRK.B led the gains today."); r.Responses[0].Narrative.Read != nil {
		t.Fatalf("read naming BRK.B kept: %q", *r.Responses[0].Narrative.Read)
	}
}

// The movers' "as of" is the NYSE close: 16:00 New York, the verified early
// close on a half day, never later than the run.
func TestNYSECloseAt(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	late := time.Date(2026, 12, 24, 22, 30, 0, 0, time.UTC)
	if got := nyseCloseAt("2026-12-03", nil, ny, late); got != nyTime(t, "2026-12-03", 16, 0) {
		t.Fatalf("regular close: %v", time.Unix(got, 0).UTC())
	}
	early := "2026-12-24T18:00:00Z"
	half := []MarketSession{{Market: "xetra", Status: SessionClosed}, {Market: "nyse", Status: SessionEarlyClose, CloseAt: &early}}
	if got := nyseCloseAt("2026-12-24", half, ny, late); got != nyTime(t, "2026-12-24", 13, 0) {
		t.Fatalf("early close: %v", time.Unix(got, 0).UTC())
	}
	mid := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	if got := nyseCloseAt("2026-12-03", nil, ny, mid); got != mid.Unix() {
		t.Fatalf("capped at now: %v", time.Unix(got, 0).UTC())
	}
}
