package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"

	"norviq-api/internal/features/insights"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/server"
	"norviq-api/internal/store/billingdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var sentimentOn = map[string]string{sentimentToolsEnv: "true"}

func f64(v float64) *float64 { return &v }

type symbolSentimentCall struct {
	symbol      string
	withHistory bool
}

// sentimentStub stands in for Sources.SymbolSentiment and
// Sources.TrendingSentiment and records what the tools asked for.
type sentimentStub struct {
	mu            sync.Mutex
	symbolCalls   []symbolSentimentCall
	trendingCalls int
	symbol        SymbolSentimentResult
	trending      TrendingSentimentResult
	err           error
}

func (s *sentimentStub) symbolFn(_ context.Context, symbol string, withHistory bool) (SymbolSentimentResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.symbolCalls = append(s.symbolCalls, symbolSentimentCall{symbol, withHistory})
	res := s.symbol
	if res.Symbol == "" {
		res.Symbol = symbol
	}
	return res, s.err
}

func (s *sentimentStub) trendingFn(context.Context) (TrendingSentimentResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trendingCalls++
	return s.trending, s.err
}

func (s *sentimentStub) calls() []symbolSentimentCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]symbolSentimentCall(nil), s.symbolCalls...)
}

func (s *sentimentStub) sources() *Sources {
	return &Sources{SymbolSentiment: s.symbolFn, TrendingSentiment: s.trendingFn}
}

// runSentiment runs a sentiment tool outside a turn.
func runSentiment(t *testing.T, src *Sources, name, args string, pro bool) (string, error) {
	t.Helper()
	r := &readTools{src: src}
	return r.executeSentiment(context.Background(), name, parseArgs(args), pro)
}

// decodeUntrusted returns the object inside the untrusted_data envelope.
func decodeUntrusted(t *testing.T, out string) map[string]any {
	t.Helper()
	var env map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	data, ok := env["untrusted_data"]
	if !ok || len(env) != 1 {
		t.Fatalf("not wrapped as untrusted_data: %s", out)
	}
	return data
}

func assertNoSocialAttribution(t *testing.T, out string) {
	t.Helper()
	lower := strings.ToLower(out)
	if strings.Contains(lower, "tocktwits") || strings.Contains(lower, "retail") {
		t.Fatalf("result attributes social or retail sentiment: %s", out)
	}
}

func TestSentimentToolDefinitions(t *testing.T) {
	var names []string
	for _, tool := range sentimentToolDefinitions() {
		names = append(names, tool.Function.Name)
	}
	if !reflect.DeepEqual(names, []string{"get_symbol_sentiment", "get_trending_sentiment"}) {
		t.Fatalf("names = %v", names)
	}
	for _, name := range names {
		if isReadTool(name) || isExtendedTool(name) {
			t.Fatalf("%s must be offered only through the sentiment gate", name)
		}
		if activityLabel(name) == activityLabel("no_such_tool") {
			t.Fatalf("%s has no activity label", name)
		}
	}
	symbolTool := sentimentToolDefinitions()[0]
	if _, ok := symbolTool.Function.Parameters.Properties["symbol"]; !ok || len(symbolTool.Function.Parameters.Properties) != 1 {
		t.Fatalf("get_symbol_sentiment takes exactly a symbol: %+v", symbolTool.Function.Parameters.Properties)
	}
}

// Free and Pro both read the latest reading; only Pro asks for history. The
// flag reaches h.sentimentTools through Feature.Env, so this also covers how
// Register reads ASSISTANT_SENTIMENT_TOOLS_ENABLED.
func TestSymbolSentimentHistoryOnlyForPro(t *testing.T) {
	for _, c := range []struct {
		name string
		pro  bool
	}{{"free", false}, {"pro", true}} {
		t.Run(c.name, func(t *testing.T) {
			sh := newSentimentHarness(t, sentimentOn)
			user := sh.CreateUser(c.name + "@example.com")
			if c.pro {
				sh.makePro(user)
			}
			sh.chat(sh.Token(user), sh.conversation(user),
				callTool("1", symbolSentimentToolName, `{"symbol":"sofi"}`), say("Neutral."))
			want := []symbolSentimentCall{{"SOFI", c.pro}}
			if got := sh.stub.calls(); !reflect.DeepEqual(got, want) {
				t.Fatalf("calls = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSentimentToolDescriptionsAreHonest(t *testing.T) {
	description := sentimentToolDefinitions()[0].Function.Description
	if !strings.HasSuffix(description, "If the result has no reading, say so; there is no other source.") {
		t.Fatalf("description = %q", description)
	}
	for _, bad := range []string{"not tracked", "Some users"} {
		if strings.Contains(description, bad) {
			t.Fatalf("description has %q: %q", bad, description)
		}
	}
}

// proHistory is a Batch and History answer for SOFI, history oldest first.
func proHistory() SymbolSentimentResult {
	reading := func(day string, posts int) insights.SymbolSentimentResponse {
		return insights.SymbolSentimentResponse{
			Symbol: "SOFI", AsOfDate: day, PostCount: posts, Score: f64(0.2), Label: "positive",
			SourceCounts: insights.SourceCounts{News: posts},
		}
	}
	history := []insights.SymbolSentimentResponse{reading("2026-12-10", 3), reading("2026-12-11", 4), reading("2026-12-12", 5)}
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{"SOFI": history[2]}}
	return ProjectSymbolSentiment("SOFI", batch, history)
}

func TestProTurnReadsHistoryNewestFirst(t *testing.T) {
	sh := newSentimentHarness(t, sentimentOn)
	sh.stub.symbol = proHistory()
	user, conv := sh.proConversation("pro-history@example.com")
	sh.chat(sh.Token(user), conv, callTool("1", symbolSentimentToolName, `{"symbol":"SOFI"}`), say("Positive for three days."))

	if got := sh.stub.calls(); !reflect.DeepEqual(got, []symbolSentimentCall{{"SOFI", true}}) {
		t.Fatalf("calls = %+v", got)
	}
	out := sh.toolResult()
	data := decodeUntrusted(t, out)
	history, _ := data["history"].([]any)
	var days []string
	for _, h := range history {
		days = append(days, h.(map[string]any)["asOf"].(string))
	}
	if !reflect.DeepEqual(days, []string{"2026-12-12", "2026-12-11", "2026-12-10"}) {
		t.Fatalf("history days = %v in %s", days, out)
	}
	if _, ok := data["historyNote"]; ok {
		t.Fatalf("a Pro result carries the upsell: %s", out)
	}
}

// secondPlanLookupFails lets the turn's allowance check read the plan and
// fails the next read, which is the history gate's.
type secondPlanLookupFails struct {
	billingdb.DBTX
	lookups int
}

func (d *secondPlanLookupFails) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "-- name: EntitlementByUser ") {
		if d.lookups++; d.lookups > 1 {
			return linkRow{err: errors.New("db down")}
		}
	}
	return d.DBTX.QueryRow(ctx, sql, args...)
}

func TestFailedPlanLookupDropsHistoryNotTheTurn(t *testing.T) {
	sh := newSentimentHarness(t, sentimentOn)
	sh.stub.symbol = proHistory()
	user, conv := sh.proConversation("plan-lookup@example.com")
	db := &secondPlanLookupFails{DBTX: sh.Deps.DB}
	sh.h.sentimentTools, sh.h.ent = true, sh.h.ent.WithDB(db) // sh.h is not the registered handler.
	sh.client.replies = []ai.Message{callTool("1", symbolSentimentToolName, `{"symbol":"SOFI"}`), say("Positive.")}

	out, err := sh.h.runCoordinator(context.Background(), func() error { return nil }, user, uuid.MustParse(conv),
		"what is the sentiment on SOFI?", turnFiles{}, false, clientContext{}, nil)
	if err != nil || out.text != "Positive." {
		t.Fatalf("turn = %+v, %v", out, err)
	}
	if db.lookups != 2 || !strings.Contains(sh.logs.String(), "ai_sentiment_entitlement_lookup_failed") {
		t.Fatalf("plan lookups = %d, log = %s", db.lookups, sh.logs)
	}
	if got := sh.stub.calls(); !reflect.DeepEqual(got, []symbolSentimentCall{{"SOFI", false}}) {
		t.Fatalf("calls = %+v", got)
	}
	data := decodeUntrusted(t, sh.toolResult())
	if _, ok := data["history"]; ok || data["latest"] == nil {
		t.Fatalf("result = %v", data)
	}
	// The turn cannot tell a failed lookup from a free plan.
	if data["historyNote"] != "Daily history is part of Norviq Pro." {
		t.Fatalf("historyNote = %v", data["historyNote"])
	}
}

func TestHistoryNoteOnlyOnFreeReadings(t *testing.T) {
	reading := proHistory()
	for _, c := range []struct {
		name string
		res  SymbolSentimentResult
		pro  bool
		want any
	}{
		{"free with a reading", reading, false, "Daily history is part of Norviq Pro."},
		{"pro with a reading", reading, true, nil},
		{"free without a reading", SymbolSentimentResult{Symbol: "SOFI"}, false, nil},
	} {
		stub := &sentimentStub{symbol: c.res}
		out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"SOFI"}`, c.pro)
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeUntrusted(t, out)["historyNote"]; got != c.want {
			t.Errorf("%s: historyNote = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTrendingSentimentEmptyNote(t *testing.T) {
	one := []TrendingSentimentEntry{{Symbol: "NVDA", PostCount: 2}}
	for _, c := range []struct {
		name string
		res  TrendingSentimentResult
		want any
	}{
		{"empty", ProjectTrendingSentiment(insights.TrendingResponse{}), "No sentiment readings are available right now."},
		{"most discussed only", TrendingSentimentResult{MostDiscussed: one}, nil},
		{"bullish only", TrendingSentimentResult{Bullish: one}, nil},
		{"bearish only", TrendingSentimentResult{Bearish: one}, nil},
		{"swings only", TrendingSentimentResult{BiggestSwings: one}, nil},
	} {
		stub := &sentimentStub{trending: c.res}
		out, err := runSentiment(t, stub.sources(), trendingSentimentToolName, `{}`, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeUntrusted(t, out)["note"]; got != c.want {
			t.Errorf("%s: note = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSentimentProSkipsEntitlementsWhenToolsAreOff(t *testing.T) {
	// A nil entitlements service panics when asked.
	if (&handlers{}).sentimentHistoryForTurn(context.Background(), uuid.New(), false) {
		t.Fatal("history allowed with the sentiment tools off")
	}
}

func TestSymbolWithoutReadingSaysSo(t *testing.T) {
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{}}
	history := []insights.SymbolSentimentResponse{{Symbol: "XYZ", AsOfDate: "2026-11-01", PostCount: 3}}
	res := ProjectSymbolSentiment("XYZ", batch, history)
	if res.Tracked || res.Latest != nil || res.History != nil || res.Symbol != "XYZ" {
		t.Fatalf("projection = %+v", res)
	}

	stub := &sentimentStub{symbol: res}
	out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"XYZ"}`, true)
	if err != nil {
		t.Fatal(err)
	}
	data := decodeUntrusted(t, out)
	if data["tracked"] != false || data["note"] != "Norviq has no recent sentiment reading for this symbol. Symbols that users hold or watch are picked up by the next daily run." || data["basis"] != "news sentiment" {
		t.Fatalf("result = %s", out)
	}
	if _, ok := data["latest"]; ok {
		t.Fatalf("untracked result has a reading: %s", out)
	}
}

func TestTrackedSymbolWithNoPostsHasNoScore(t *testing.T) {
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{
		"SOFI": {Symbol: "SOFI", AsOfDate: "2026-12-09", Score: f64(0), Label: "neutral", Confidence: f64(0.2), PostCount: 0},
	}}
	res := ProjectSymbolSentiment("SOFI", batch, nil)
	stub := &sentimentStub{symbol: res}
	out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"SOFI"}`, false)
	if err != nil {
		t.Fatal(err)
	}
	data := decodeUntrusted(t, out)
	latest, ok := data["latest"].(map[string]any)
	if !ok || data["tracked"] != true {
		t.Fatalf("result = %s", out)
	}
	for _, key := range []string{"score", "label", "confidence"} {
		if _, ok := latest[key]; ok {
			t.Fatalf("latest has %s with no posts: %s", key, out)
		}
	}
	if latest["asOf"] != "2026-12-09" || latest["postCount"] != float64(0) {
		t.Fatalf("latest = %v", latest)
	}
	if sources, ok := latest["sources"].([]any); !ok || len(sources) != 0 {
		t.Fatalf("sources = %v, want []", latest["sources"])
	}
	if data["note"] != "No recent coverage for this symbol." {
		t.Fatalf("note = %v", data["note"])
	}
}

func TestSymbolSentimentSourcesListed(t *testing.T) {
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{
		"NVDA": {
			Symbol: "NVDA", AsOfDate: "2026-12-09", Score: f64(0.31), Label: "bullish", Confidence: f64(0.7),
			PostCount: 13, Delta1d: f64(0.05), VolumeZ: f64(1.2), SourceCounts: insights.SourceCounts{News: 13},
		},
	}}
	res := ProjectSymbolSentiment("NVDA", batch, nil)
	if res.Latest == nil || !reflect.DeepEqual(res.Latest.Sources, []string{"news"}) {
		t.Fatalf("latest = %+v", res.Latest)
	}
	if *res.Latest.Score != 0.31 || res.Latest.Label != "bullish" || *res.Latest.Confidence != 0.7 ||
		*res.Latest.Delta1d != 0.05 || *res.Latest.VolumeZ != 1.2 || res.Latest.PostCount != 13 {
		t.Fatalf("latest = %+v", *res.Latest)
	}
	stub := &sentimentStub{symbol: res}
	out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"NVDA"}`, false)
	if err != nil {
		t.Fatal(err)
	}
	data := decodeUntrusted(t, out)
	if data["basis"] != "news sentiment" {
		t.Fatalf("basis = %v", data["basis"])
	}
	if _, ok := data["note"]; ok {
		t.Fatalf("a reading with posts carries a note: %s", out)
	}
	assertNoSocialAttribution(t, out)
}

func TestSymbolSentimentSocialSourcesListed(t *testing.T) {
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{
		"TSLA": {
			Symbol: "TSLA", AsOfDate: "2026-12-09", Score: f64(-0.2), Label: "bearish", PostCount: 7,
			SourceCounts: insights.SourceCounts{X: 2, News: 5},
		},
	}}
	res := ProjectSymbolSentiment("TSLA", batch, nil)
	if res.Latest == nil || !reflect.DeepEqual(res.Latest.Sources, []string{"x", "news"}) {
		t.Fatalf("latest = %+v", res.Latest)
	}
}

func TestSymbolSentimentHistoryNewestFirstAndCapped(t *testing.T) {
	latest := insights.SymbolSentimentResponse{Symbol: "AAPL", AsOfDate: "2026-12-09", PostCount: 4, Label: "neutral", Score: f64(0)}
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{"AAPL": latest}}
	var history []insights.SymbolSentimentResponse // oldest first, as History returns it
	for i := range 35 {
		history = append(history, insights.SymbolSentimentResponse{Symbol: "AAPL", AsOfDate: "day" + string(rune('A'+i)), PostCount: i})
	}
	res := ProjectSymbolSentiment("AAPL", batch, history)
	if len(res.History) != SentimentHistoryLimit {
		t.Fatalf("history = %d entries", len(res.History))
	}
	if res.History[0].AsOfDate != history[34].AsOfDate || res.History[29].AsOfDate != history[5].AsOfDate {
		t.Fatalf("history order = %s … %s", res.History[0].AsOfDate, res.History[29].AsOfDate)
	}
	// The tool drops any history a free turn was handed anyway.
	stub := &sentimentStub{symbol: res}
	out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"AAPL"}`, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodeUntrusted(t, out)["history"]; ok {
		t.Fatalf("free result has history: %s", out)
	}
}

func TestTrendingSentimentHasNoStocktwitsAttribution(t *testing.T) {
	asOf := "2026-12-09"
	entry := func(sym string, posts int, score float64) insights.TrendingEntry {
		return insights.TrendingEntry{Symbol: sym, Score: f64(score), Label: "bullish", PostCount: posts, Delta1d: f64(0.1), VolumeZ: f64(2)}
	}
	res := ProjectTrendingSentiment(insights.TrendingResponse{
		AsOfDate: &asOf, WindowDays: 7,
		MostDiscussed: []insights.TrendingEntry{entry("NVDA", 20, 0.4), entry("ZERO", 0, 0)},
		Bullish:       []insights.TrendingEntry{entry("NVDA", 20, 0.4)},
		Bearish:       []insights.TrendingEntry{entry("ZERO", 0, -0.5)},
		BiggestSwings: nil,
	})
	if res.AsOfDate != asOf || len(res.MostDiscussed) != 1 || res.MostDiscussed[0].Symbol != "NVDA" || len(res.Bullish) != 1 {
		t.Fatalf("projection = %+v", res)
	}
	if res.Bearish == nil || len(res.Bearish) != 0 || res.BiggestSwings == nil {
		t.Fatalf("empty lists must encode as []: %+v", res)
	}

	stub := &sentimentStub{trending: res}
	out, err := runSentiment(t, stub.sources(), trendingSentimentToolName, `{}`, false)
	if err != nil {
		t.Fatal(err)
	}
	data := decodeUntrusted(t, out)
	if data["basis"] != "Norviq tracked-symbol news sentiment" || stub.trendingCalls != 1 {
		t.Fatalf("result = %s", out)
	}
	if strings.Contains(out, "ZERO") || strings.Contains(out, "volumeZ") || strings.Contains(out, "null") {
		t.Fatalf("result = %s", out)
	}
	assertNoSocialAttribution(t, out)
}

func TestSentimentResultsHaveNoThemesOrPostText(t *testing.T) {
	summary := "POST TEXT the crowd is piling in"
	themes := &insights.ThemesPayload{Themes: []insights.Theme{{Label: "THEME squeeze talk", Stance: "bullish", EvidenceCount: 4}}, Summary: &summary}
	reading := insights.SymbolSentimentResponse{
		Symbol: "GME", AsOfDate: "2026-12-09", Score: f64(0.5), Label: "bullish", PostCount: 9,
		SourceCounts: insights.SourceCounts{News: 9}, Themes: themes,
	}
	batch := insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{"GME": reading}}
	res := ProjectSymbolSentiment("GME", batch, []insights.SymbolSentimentResponse{reading})
	stub := &sentimentStub{symbol: res}
	out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, `{"symbol":"GME"}`, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"themes", "THEME", "POST TEXT", "sourceCounts", "summary"} {
		if strings.Contains(out, bad) {
			t.Fatalf("result has %q: %s", bad, out)
		}
	}
	if _, ok := decodeUntrusted(t, out)["history"]; !ok {
		t.Fatalf("pro result lost its history: %s", out)
	}
}

func TestSymbolSentimentRejectsBadSymbol(t *testing.T) {
	for _, args := range []string{`{}`, `{"symbol":""}`, `{"symbol":"sofi;drop"}`, `{"symbol":"1ABC"}`, `{"symbol":"ABCDEFGHIJK"}`} {
		stub := &sentimentStub{}
		out, err := runSentiment(t, stub.sources(), symbolSentimentToolName, args, true)
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		var payload map[string]string
		if json.Unmarshal([]byte(out), &payload) != nil || payload["error"] == "" {
			t.Fatalf("%s: result = %s", args, out)
		}
		if len(stub.calls()) != 0 {
			t.Fatalf("%s: Sources called %v", args, stub.calls())
		}
	}
	for _, c := range []struct{ raw, want string }{{"sofi", "SOFI"}, {" $brk.b ", "BRK.B"}} {
		raw, want := c.raw, c.want
		stub := &sentimentStub{}
		args, _ := json.Marshal(map[string]string{"symbol": raw})
		if _, err := runSentiment(t, stub.sources(), symbolSentimentToolName, string(args), false); err != nil {
			t.Fatal(err)
		}
		if got := stub.calls(); len(got) != 1 || got[0].symbol != want {
			t.Fatalf("%q: calls = %+v", raw, got)
		}
	}
}

func TestSentimentToolsUnwiredReportUnavailable(t *testing.T) {
	for _, name := range []string{symbolSentimentToolName, trendingSentimentToolName} {
		if _, err := runSentiment(t, &Sources{}, name, `{"symbol":"AAPL"}`, false); !errors.Is(err, errSourceUnwired) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

// sentimentHarness is a turnHarness whose sentiment sources are a sentimentStub.
type sentimentHarness struct {
	*turnHarness
	stub *sentimentStub
	logs *syncedLog
}

func newSentimentHarness(t *testing.T, env map[string]string) *sentimentHarness {
	t.Helper()
	sh := &sentimentHarness{stub: &sentimentStub{}, logs: &syncedLog{}}
	sh.turnHarness = newTurnHarnessWith(t, env, func(d *server.Deps) (Sources, error) {
		src, err := stubSources(d)
		src.SymbolSentiment, src.TrendingSentiment = sh.stub.symbolFn, sh.stub.trendingFn
		return src, err
	}, func(d *server.Deps) { d.Logger = slog.New(slog.NewTextHandler(sh.logs, nil)) })
	return sh
}

func (sh *sentimentHarness) chat(token, conv string, replies ...ai.Message) {
	sh.T.Helper()
	sh.client.replies = replies
	if r := sh.Do("POST", chatPath(conv), token, map[string]any{"content": "what is the sentiment on SOFI?"}); r.Status != 200 {
		sh.T.Fatalf("chat = %d %s", r.Status, r.Body)
	}
}

// toolResult is the tool message the model read in its second call.
func (sh *sentimentHarness) toolResult() string {
	sh.T.Helper()
	m := lastMessage(sh.client.seen[1])
	if m.Role != "tool" || m.Content == nil {
		sh.T.Fatalf("second call: last message = %+v", m)
	}
	return *m.Content
}

func (sh *sentimentHarness) systemPrompt(n int) string {
	sh.T.Helper()
	m := sh.client.seen[n][0]
	if m.Role != "system" || m.Content == nil {
		sh.T.Fatalf("round %d: first message = %+v", n, m)
	}
	return *m.Content
}

func TestSentimentToolsExcludedOnFileReadOnlyScoped(t *testing.T) {
	sh := newSentimentHarness(t, map[string]string{sentimentToolsEnv: "true", "ASSISTANT_IMAGES_ENABLED": "true"})
	user, conv := sh.proConversation("excluded@example.com")
	convID := uuid.MustParse(conv)
	ctx := context.Background()
	call := callTool("1", symbolSentimentToolName, `{"symbol":"SOFI"}`)

	reset := func() {
		sh.client.seen, sh.client.tools, sh.client.replies = nil, nil, []ai.Message{call, say("No reading.")}
	}
	refused := func(name, want string) {
		t.Helper()
		if sh.client.calls() != 2 {
			t.Fatalf("%s: model calls = %d", name, sh.client.calls())
		}
		offered := toolNames(sh.client.tools[0])
		if offered[symbolSentimentToolName] != 0 || offered[trendingSentimentToolName] != 0 {
			t.Fatalf("%s: sentiment tools offered", name)
		}
		if strings.Contains(sh.systemPrompt(0), symbolSentimentToolName) {
			t.Fatalf("%s: prompt describes tools it does not offer", name)
		}
		if got := sh.toolResult(); got != want {
			t.Fatalf("%s: tool result = %s", name, got)
		}
		if n := len(sh.stub.calls()); n != 0 {
			t.Fatalf("%s: SymbolSentiment called %d times", name, n)
		}
	}

	// Positive control: a plain in-app turn offers both tools and the prompt.
	reset()
	sh.chat(sh.Token(user), conv, say("Fine."))
	offered := offeredTools(sh.turnHarness)
	if !offered[symbolSentimentToolName] || !offered[trendingSentimentToolName] {
		t.Fatalf("plain turn: offered = %v", offered)
	}
	if !strings.Contains(sh.systemPrompt(0), sentimentToolsPrompt) {
		t.Fatal("plain turn: prompt lacks the sentiment paragraph")
	}

	reset()
	if r := sh.DoMultipart(chatPath(conv), sh.Token(user), "sentiment on this", fakePNG(256)); r.Status != 200 {
		t.Fatalf("image turn = %d %s", r.Status, r.Body)
	}
	refused("image turn", unknownToolPayload)

	reset()
	sh.h.sentimentTools = true // sh.h is not the registered handler.
	if _, err := sh.h.runProactive(ctx, user, convID, "check"); err != nil {
		t.Fatal(err)
	}
	refused("scheduled check", readOnlyRefusal)

	// generate itself refuses, whatever the caller asked for.
	reset()
	if _, err := sh.h.generate(ctx, sh.client, user, convID, turnOptions{readOnly: true, sentiment: true, pro: true}); err != nil {
		t.Fatal(err)
	}
	refused("read-only with sentiment set", readOnlyRefusal)

	reset()
	csv := "a,b"
	if _, err := sh.h.generate(ctx, sh.client, user, convID, turnOptions{mode: modeDeferredEveryWrite, csvText: &csv, sentiment: true}); err != nil {
		t.Fatal(err)
	}
	refused("file with sentiment set", unknownToolPayload)

	reset()
	sh.chat(sh.pat(user, "assistant:write"), conv, call, say("No reading."))
	refused("scoped session", unknownToolPayload)

	reset()
	linked := sh.conversation(user)
	sh.exec(`INSERT INTO messaging_links (id, user_id, platform, external_id, created_at, conversation_id)
		VALUES ($1, $2, 'telegram', '4243', now(), $3)`, uuid.New(), user, linked)
	sh.chat(sh.Token(user), linked, call, say("No reading."))
	if offered := offeredTools(sh.turnHarness); !offered[symbolSentimentToolName] || !offered[trendingSentimentToolName] {
		t.Fatalf("conversation a messaging chat reads: offered = %v", offered)
	}
	if n := len(sh.stub.calls()); n != 1 {
		t.Fatalf("conversation a messaging chat reads: SymbolSentiment called %d times", n)
	}
}

func TestSentimentToolErrorDegradesHonestly(t *testing.T) {
	sh := newSentimentHarness(t, sentimentOn)
	user, conv := sh.proConversation("degrade@example.com")
	opt := turnOptions{mode: modeDeferredDestructiveOnly, sentiment: true, pro: true}
	sh.stub.err = errors.New("db down")

	for i, call := range []ai.Message{
		callTool("1", symbolSentimentToolName, `{"symbol":"SOFI"}`),
		callTool("2", trendingSentimentToolName, `{}`),
	} {
		sh.client.seen, sh.client.replies = nil, []ai.Message{call, say("Sentiment is unavailable right now.")}
		res, err := sh.h.generate(context.Background(), sh.client, user, uuid.MustParse(conv), opt)
		if err != nil || res.text != "Sentiment is unavailable right now." {
			t.Fatalf("call %d: result = %+v, %v", i, res, err)
		}
		if got := sh.toolResult(); got != readToolFailure || !strings.Contains(got, "unavailable") {
			t.Fatalf("call %d: tool result = %s", i, got)
		}
		name := call.ToolCalls[0].Function.Name
		if !strings.Contains(sh.logs.String(), "ai_read_tool_failed tool="+name) {
			t.Fatalf("call %d: log = %s", i, sh.logs)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sh.h.src.TrendingSentiment = func(context.Context) (TrendingSentimentResult, error) {
		cancel()
		return TrendingSentimentResult{}, context.Canceled
	}
	sh.client.replies = []ai.Message{callTool("3", trendingSentimentToolName, `{}`), say("Too late.")}
	if _, err := sh.h.generate(ctx, sh.client, user, uuid.MustParse(conv), opt); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
