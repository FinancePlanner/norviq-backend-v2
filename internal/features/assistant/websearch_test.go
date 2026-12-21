package assistant

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/aiplatform"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/server"

	"github.com/google/uuid"
)

// anthropicStub stands in for the Messages API the nested search call uses.
// No real key and no network: the harness points ANTHROPIC_BASE_URL here.
type anthropicStub struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []string
	status int
}

const stubSearchReply = `{"id":"msg_1","model":"claude-haiku-5-5","stop_reason":"end_turn","content":[` +
	`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"RKLB analyst consensus"}},` +
	`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[` +
	`{"type":"web_search_result","url":"https://example.com/rklb-targets","title":"RKLB price targets","encrypted_content":"enc","page_age":"2026-12-18"},` +
	`{"type":"web_search_result","url":"javascript:alert(1)","title":"bad","encrypted_content":"enc"},` +
	`{"type":"web_search_result","url":"https://example.org/rklb-news?id=1&src=x","title":"Rocket Lab news","encrypted_content":"enc"}]},` +
	`{"type":"text","text":"Eleven analysts rate RKLB a buy; the median target is $30 (as of 2026-12-18)."}],` +
	`"usage":{"input_tokens":4000,"output_tokens":80,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"server_tool_use":{"web_search_requests":1}}}`

func newAnthropicStub(t *testing.T) *anthropicStub {
	t.Helper()
	s := &anthropicStub{status: http.StatusOK}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(body))
		status := s.status
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"down"}}`))
			return
		}
		_, _ = w.Write([]byte(stubSearchReply))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *anthropicStub) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.bodies...)
}

// trialEnv turns the Haiku trial on against the stub, which is what builds
// the Claude web-search client.
func trialEnv(stub *anthropicStub, extra map[string]string) map[string]string {
	env := map[string]string{
		"ANTHROPIC_API_KEY":  "sk-ant-test-not-real",
		"ANTHROPIC_FIRST":    "true",
		"ANTHROPIC_BASE_URL": stub.srv.URL,
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

type webSearchHarness struct {
	*turnHarness
	stub *anthropicStub
	logs *syncedLog
}

func newWebSearchHarness(t *testing.T, extra map[string]string) *webSearchHarness {
	t.Helper()
	wh := &webSearchHarness{stub: newAnthropicStub(t), logs: &syncedLog{}}
	wh.turnHarness = newTurnHarness(t, trialEnv(wh.stub, extra), func(d *server.Deps) {
		d.Logger = slog.New(slog.NewTextHandler(wh.logs, nil))
	})
	return wh
}

func (wh *webSearchHarness) chatAs(token, conv string, replies ...ai.Message) turnResponse {
	wh.T.Helper()
	wh.client.replies = replies
	r := wh.Do("POST", chatPath(conv), token, map[string]any{"content": "what do analysts think of RKLB?"})
	if r.Status != 200 {
		wh.T.Fatalf("chat = %d %s", r.Status, r.Body)
	}
	var turn turnResponse
	r.JSON(wh.T, &turn)
	return turn
}

// toolMessages are the tool turns in the model's last request, in order.
func (wh *webSearchHarness) toolMessages() []string {
	wh.T.Helper()
	wh.client.mu.Lock()
	defer wh.client.mu.Unlock()
	var out []string
	last := wh.client.seen[len(wh.client.seen)-1]
	for i := range last {
		if m := &last[i]; m.Role == "tool" && m.Content != nil {
			out = append(out, *m.Content)
		}
	}
	return out
}

func (wh *webSearchHarness) firstSystemPrompt() string {
	wh.T.Helper()
	wh.client.mu.Lock()
	defer wh.client.mu.Unlock()
	return wh.client.seen[0][0].ContentString()
}

func searchCall(id, query string) ai.ToolCall {
	return ai.ToolCall{ID: id, Type: "function", Function: ai.FunctionCall{Name: webSearchToolName, Arguments: `{"query":"` + query + `"}`}}
}

func TestWebSearchOfferedToProOnly(t *testing.T) {
	wh := newWebSearchHarness(t, nil)

	pro, proConv := wh.proConversation("pro-search@example.com")
	wh.chatAs(wh.Token(pro), proConv, say("Fine."))
	if !offeredTools(wh.turnHarness)[webSearchToolName] {
		t.Fatal("web_search not offered to a Pro user")
	}
	system := wh.firstSystemPrompt()
	if !strings.Contains(system, webSearchToolsPrompt) || strings.Contains(system, noWebBrowsing) {
		t.Fatalf("Pro system prompt lacks the web search rules or still denies browsing:\n%s", system)
	}

	free := wh.CreateUser("free-search@example.com")
	freeConv := wh.conversation(free)
	wh.client.seen, wh.client.tools = nil, nil
	// The model calls it anyway.
	wh.chatAs(wh.Token(free), freeConv, ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB")}}, say("No."))
	if offeredTools(wh.turnHarness)[webSearchToolName] {
		t.Fatal("web_search offered to a free user")
	}
	if got := wh.toolMessages(); len(got) != 1 || got[0] != unknownToolPayload {
		t.Fatalf("free user's tool result = %v", got)
	}
	if system := wh.firstSystemPrompt(); strings.Contains(system, webSearchToolsPrompt) || !strings.Contains(system, noWebBrowsing) {
		t.Fatalf("free system prompt mentions web search:\n%s", system)
	}
	if n := len(wh.stub.requests()); n != 0 {
		t.Fatalf("search provider called %d times", n)
	}
}

func TestWebSearchNotOffered(t *testing.T) {
	t.Run("kill switch off", func(t *testing.T) {
		wh := newWebSearchHarness(t, map[string]string{webSearchEnv: "false"})
		user, conv := wh.proConversation("off@example.com")
		wh.chatAs(wh.Token(user), conv, say("Fine."))
		if offeredTools(wh.turnHarness)[webSearchToolName] {
			t.Fatal("offered with ASSISTANT_WEB_SEARCH_ENABLED=false")
		}
	})
	t.Run("kill switch off for handlers built outside Register", func(t *testing.T) {
		t.Setenv(webSearchEnv, "false")
		wh := newWebSearchHarness(t, nil)
		if wh.h.webSearch != nil {
			t.Fatal("newHandlers ignored ASSISTANT_WEB_SEARCH_ENABLED=false")
		}
	})
	t.Run("on by default with the trial", func(t *testing.T) {
		wh := newWebSearchHarness(t, nil)
		if wh.h.webSearch == nil {
			t.Fatal("newHandlers built no searcher")
		}
	})
	t.Run("trial off", func(t *testing.T) {
		th := newTurnHarness(t, nil)
		user, conv := th.proConversation("notrial@example.com")
		th.client.replies = []ai.Message{say("Fine.")}
		if r := th.Do("POST", chatPath(conv), th.Token(user), map[string]any{"content": "hi"}); r.Status != 200 {
			t.Fatalf("chat = %d %s", r.Status, r.Body)
		}
		if offeredTools(th)[webSearchToolName] {
			t.Fatal("offered without the Claude web-search client")
		}
	})
	t.Run("scoped session", func(t *testing.T) {
		wh := newWebSearchHarness(t, nil)
		user, conv := wh.proConversation("pat@example.com")
		wh.chatAs(wh.pat(user, "assistant:write"), conv, say("Fine."))
		if offeredTools(wh.turnHarness)[webSearchToolName] {
			t.Fatal("offered to a PAT session")
		}
	})
}

func TestWebSearchResultsReachModelWithCitations(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	user, conv := wh.proConversation("cite@example.com")
	turn := wh.chatAs(wh.Token(user), conv,
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB analyst consensus")}},
		say("Per a web search, [RKLB price targets, 2026-12-18](https://example.com/rklb-targets) shows a $30 median target."))

	if !strings.Contains(turn.Message.Content, "](https://example.com/rklb-targets)") {
		t.Fatalf("reply = %q", turn.Message.Content)
	}
	tools := wh.toolMessages()
	if len(tools) != 1 {
		t.Fatalf("tool messages = %v", tools)
	}
	var got struct {
		Data webSearchPayload `json:"untrusted_data"`
	}
	if err := json.Unmarshal([]byte(tools[0]), &got); err != nil {
		t.Fatalf("tool result %q: %v", tools[0], err)
	}
	want := []webSearchResultRow{
		{Title: "RKLB price targets", URL: "https://example.com/rklb-targets", Date: "2026-12-18"},
		{Title: "Rocket Lab news", URL: "https://example.org/rklb-news?id=1&src=x"},
	}
	if len(got.Data.Results) != len(want) {
		t.Fatalf("results = %+v", got.Data.Results)
	}
	for i := range want {
		if got.Data.Results[i] != want[i] {
			t.Fatalf("result %d = %+v, want %+v", i, got.Data.Results[i], want[i])
		}
	}
	if got.Data.Query != "RKLB analyst consensus" || got.Data.Basis != webSearchBasis || got.Data.SearchesLeft != 1 ||
		!strings.Contains(got.Data.Summary, "median target is $30") {
		t.Fatalf("payload = %+v", got.Data)
	}
	// URLs reach the model exactly as they will be cited: no "\/", no "\u0026".
	if !strings.Contains(tools[0], `"https://example.org/rklb-news?id=1&src=x"`) {
		t.Fatalf("urls escaped: %s", tools[0])
	}

	reqs := wh.stub.requests()
	if len(reqs) != 1 {
		t.Fatalf("search requests = %d", len(reqs))
	}
	body := reqs[0]
	if !strings.Contains(body, `"type":"web_search_20250305","name":"web_search","max_uses":1`) {
		t.Fatalf("search tool not sent with max_uses 1: %s", body)
	}
	for _, banned := range []string{"temperature", "top_p", "top_k"} {
		if strings.Contains(body, banned) {
			t.Fatalf("%s sent to Haiku: %s", banned, body)
		}
	}
	if !strings.Contains(body, "RKLB analyst consensus") || strings.Contains(body, user.String()) {
		t.Fatalf("search request carries the wrong thing: %s", body)
	}
	logs := wh.logs.String()
	if !strings.Contains(logs, "msg=assistant_web_search outcome=ok results=2 web_search_requests=1 est_search_cost_usd_micros=10000") {
		t.Fatalf("search not metered:\n%s", logs)
	}
	if !strings.Contains(logs, "web_search_requests=1") || !strings.Contains(logs, "msg=ai_completion provider=anthropic") {
		t.Fatalf("nested completion not logged:\n%s", logs)
	}
}

func TestWebSearchCappedAtTwoPerAnswer(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	user, conv := wh.proConversation("cap@example.com")
	wh.chatAs(wh.Token(user), conv,
		// Two in one round, then a third in the next.
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB consensus"), searchCall("2", "RKLB news")}},
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("3", "RKLB guidance")}},
		say("Done."))

	if n := len(wh.stub.requests()); n != 2 {
		t.Fatalf("search requests = %d, want 2", n)
	}
	tools := wh.toolMessages()
	if len(tools) != 3 {
		t.Fatalf("tool messages = %v", tools)
	}
	for i := 0; i < 2; i++ {
		if !strings.HasPrefix(tools[i], `{"untrusted_data":`) {
			t.Fatalf("search %d = %s", i+1, tools[i])
		}
	}
	if tools[2] != errorPayload(webSearchLimitError) {
		t.Fatalf("third search = %s", tools[2])
	}
	if !strings.Contains(wh.logs.String(), "msg=assistant_web_search outcome=capped cap=2") {
		t.Fatalf("cap not logged:\n%s", wh.logs.String())
	}

	// The cap is per answer: the next turn searches again.
	wh.chatAs(wh.Token(user), conv,
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("4", "RKLB backlog")}},
		say("Done."))
	if n := len(wh.stub.requests()); n != 3 {
		t.Fatalf("search requests after a second turn = %d, want 3", n)
	}
}

func TestWebSearchFailureDegradesHonestly(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	wh.stub.status = http.StatusInternalServerError
	user, conv := wh.proConversation("fail@example.com")
	turn := wh.chatAs(wh.Token(user), conv,
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB")}},
		say("I could not search the web just now."))
	if tools := wh.toolMessages(); len(tools) != 1 || tools[0] != webSearchFailure {
		t.Fatalf("tool result = %v", tools)
	}
	if turn.Message.Content != "I could not search the web just now." {
		t.Fatalf("reply = %q", turn.Message.Content)
	}
}

// A page could ask the model to change something; after a search, every
// write in the turn waits for the user's confirmation.
func TestWritesAfterWebSearchNeedConfirmation(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	user, conv := wh.proConversation("defer@example.com")
	turn := wh.chatAs(wh.Token(user), conv,
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB")}},
		callTool("2", "add_expense", `{"title":"Lunch","amount":12,"pillar":"fun","occurred_on":"2026-12-01"}`),
		say("unreachable"))
	if turn.PendingAction == nil || turn.PendingAction.ToolName != "add_expense" {
		t.Fatalf("add_expense ran inline after a web search: %+v", turn)
	}
	if n := wh.count(`SELECT count(*) FROM expenses WHERE user_id = $1`, user); n != 0 {
		t.Fatalf("expenses written = %d", n)
	}
}

func TestWebSearchArgumentsValidatedBeforeSpending(t *testing.T) {
	h := &handlers{d: &server.Deps{Logger: silent}, webSearch: panicSearcher{}}
	used := 0
	for _, args := range []string{`{}`, `{"query":"   "}`, `{"query":"` + strings.Repeat("x", maxWebSearchQuery+1) + `"}`} {
		out, searched := h.runWebSearch(t.Context(), args, uuid.New(), &used)
		if searched || !isErrorPayload(out) {
			t.Fatalf("%s: out %s searched %v", args, out, searched)
		}
	}
	if used != 0 {
		t.Fatalf("used = %d", used)
	}
}

type panicSearcher struct{}

func (panicSearcher) search(context.Context, string) (webSearchOutcome, error) {
	panic("searched")
}

func TestWebSearchForTurnSkipsEntitlementsWhenShut(t *testing.T) {
	// A nil entitlements service panics when asked.
	h := &handlers{webSearch: claudeWebSearcher{}}
	if h.webSearchForTurn(t.Context(), uuid.New(), false) {
		t.Fatal("allowed with the base gate shut")
	}
	h.webSearch = nil
	if h.webSearchForTurn(t.Context(), uuid.New(), true) {
		t.Fatal("allowed without a searcher")
	}
}

func TestWebSearchRowsKeepOnlyWebLinks(t *testing.T) {
	var sources []ai.WebSource
	for i := 0; i < maxWebSearchResults+2; i++ {
		sources = append(sources, ai.WebSource{URL: "https://example.com/" + string(rune('a'+i)), Title: " T "})
	}
	sources = append([]ai.WebSource{{URL: "ftp://example.com/x"}, {URL: "https:///nohost"}, {URL: "data:text/html,x"}}, sources...)
	rows := webSearchRows(sources)
	if len(rows) != maxWebSearchResults || rows[0].URL != "https://example.com/a" || rows[0].Title != "T" {
		t.Fatalf("rows = %+v", rows)
	}
}

// memCounter is an in-memory ai.Counter: the Redis the daily budget counts in.
type memCounter struct {
	mu   sync.Mutex
	keys map[string]int64
}

func (c *memCounter) IncrBy(_ context.Context, key string, n int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys == nil {
		c.keys = map[string]int64{}
	}
	c.keys[key] += n
	return c.keys[key], nil
}

func (*memCounter) Expire(context.Context, string, time.Duration) error { return nil }

func (c *memCounter) get(key string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keys[key]
}

// installCounter gives the platform's DailyCap a counter, as REDIS_URL does.
func installCounter(t *testing.T, d *server.Deps) *memCounter {
	t.Helper()
	p, err := aiplatform.Platform(d)
	if err != nil {
		t.Fatal(err)
	}
	c := &memCounter{}
	p.Cap.Counter = c
	return c
}

func TestWebSearchDailyBudgetRefusesThe21stAndResetsNextDay(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	counter := installCounter(t, wh.Deps)
	if wh.h.webSearchDailyLimit != defaultWebSearchDailyLimit || defaultWebSearchDailyLimit != 20 {
		t.Fatalf("daily limit = %d", wh.h.webSearchDailyLimit)
	}
	now := time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC)
	wh.h.now = func() time.Time { return now }
	user, other := uuid.New(), uuid.New()
	search := func(who uuid.UUID) (string, bool) {
		used := 0 // a fresh answer each time: only the daily budget is in play
		return wh.h.runWebSearch(t.Context(), `{"query":"RKLB analyst consensus"}`, who, &used)
	}

	for i := 1; i <= 20; i++ {
		if out, ok := search(user); !ok {
			t.Fatalf("search %d refused: %s", i, out)
		}
	}
	if got := counter.get(webSearchCapBucket + ":" + apijson.FormatUUID(user) + ":2026-12-21"); got != 20 {
		t.Fatalf("counted %d", got)
	}
	out, ok := search(user)
	if ok || out != errorPayload(webSearchDailyError) {
		t.Fatalf("21st search = %s, %v", out, ok)
	}
	if n := len(wh.stub.requests()); n != 20 {
		t.Fatalf("provider called %d times, want 20", n)
	}
	if !strings.Contains(wh.logs.String(), "outcome=daily_limit limit=20") {
		t.Fatalf("daily limit not logged:\n%s", wh.logs.String())
	}
	// The budget is per user.
	if out, ok := search(other); !ok {
		t.Fatalf("another user refused: %s", out)
	}

	// Next UTC day: a fresh budget.
	now = now.Add(time.Hour)
	if out, ok := search(user); !ok {
		t.Fatalf("next day refused: %s", out)
	}
	if n := len(wh.stub.requests()); n != 22 {
		t.Fatalf("provider called %d times, want 22", n)
	}
}

func TestWebSearchDailyLimitReachesModelPlainly(t *testing.T) {
	t.Setenv(webSearchDailyLimitEnv, "1")
	wh := newWebSearchHarness(t, nil)
	installCounter(t, wh.Deps)
	user, conv := wh.proConversation("daily@example.com")
	wh.chatAs(wh.Token(user), conv,
		ai.Message{Role: "assistant", ToolCalls: []ai.ToolCall{searchCall("1", "RKLB consensus"), searchCall("2", "RKLB news")}},
		say("I've reached today's web search limit; try again tomorrow."))
	tools := wh.toolMessages()
	if len(tools) != 2 || !strings.HasPrefix(tools[0], `{"untrusted_data":`) || tools[1] != errorPayload(webSearchDailyError) {
		t.Fatalf("tool results = %v", tools)
	}
	if !strings.Contains(tools[1], "Daily web search limit reached; try again tomorrow") {
		t.Fatalf("message = %s", tools[1])
	}
	if n := len(wh.stub.requests()); n != 1 {
		t.Fatalf("provider called %d times, want 1", n)
	}
}

func TestWebSearchDailyLimitZeroRemovesTool(t *testing.T) {
	t.Setenv(webSearchDailyLimitEnv, "0")
	wh := newWebSearchHarness(t, nil)
	if wh.h.webSearch != nil {
		t.Fatal("searcher built with a daily limit of 0")
	}
	user, conv := wh.proConversation("zero@example.com")
	wh.chatAs(wh.Token(user), conv, say("Fine."))
	if offeredTools(wh.turnHarness)[webSearchToolName] {
		t.Fatal("web_search offered with a daily limit of 0")
	}
}

func TestWebSearchBudgetUnavailableRefuses(t *testing.T) {
	wh := newWebSearchHarness(t, nil)
	p, err := aiplatform.Platform(wh.Deps)
	if err != nil {
		t.Fatal(err)
	}
	p.Cap.Production = true // production with no Redis fails closed
	used := 0
	out, ok := wh.h.runWebSearch(t.Context(), `{"query":"RKLB"}`, uuid.New(), &used)
	if ok || out != webSearchFailure || used != 0 || len(wh.stub.requests()) != 0 {
		t.Fatalf("out %s ok %v used %d requests %d", out, ok, used, len(wh.stub.requests()))
	}
}
