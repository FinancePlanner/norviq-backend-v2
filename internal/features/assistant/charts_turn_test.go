package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

var chartsOn = map[string]string{chartToolEnv: "true"}

// chartHarness is a turnHarness whose ChartData is a chartStub.
type chartHarness struct {
	*turnHarness
	stub *chartStub
	logs *syncedLog
}

func newChartHarness(t *testing.T, env map[string]string) *chartHarness {
	t.Helper()
	ch := &chartHarness{stub: newChartStub(), logs: &syncedLog{}}
	ch.turnHarness = newTurnHarnessWith(t, env, func(d *server.Deps) (Sources, error) {
		src, err := stubSources(d)
		src.ChartData = ch.stub.fn
		return src, err
	}, func(d *server.Deps) { d.Logger = slog.New(slog.NewTextHandler(ch.logs, nil)) })
	return ch
}

func chartArgs(title, metric string, symbols ...string) string {
	quoted, _ := json.Marshal(symbols)
	return `{"title":"` + title + `","period":"annual","years":3,"panels":[{"title":"P","kind":"bar","metric":"` + metric + `","symbols":` + string(quoted) + `}]}`
}

// chat runs one text turn and returns the decoded and raw response.
func (ch *chartHarness) chat(token, conv string, replies ...ai.Message) (turnResponse, *testutil.Response) {
	ch.T.Helper()
	ch.client.replies = replies
	r := ch.Do("POST", chatPath(conv), token, map[string]any{"content": "how did revenue trend?"})
	if r.Status != 200 {
		ch.T.Fatalf("chat = %d %s", r.Status, r.Body)
	}
	var turn turnResponse
	r.JSON(ch.T, &turn)
	return turn, r
}

func (ch *chartHarness) reload(token, conv string) (conversationResponse, *testutil.Response) {
	ch.T.Helper()
	r := ch.Do("GET", "/v1/ai/assistant/conversations/"+conv, token, nil)
	if r.Status != 200 {
		ch.T.Fatalf("reload = %d %s", r.Status, r.Body)
	}
	var out conversationResponse
	r.JSON(ch.T, &out)
	return out, r
}

// toolResult is the tool message the model read at the start of round n.
func (ch *chartHarness) toolResult(n int) string {
	ch.T.Helper()
	m := lastMessage(ch.client.seen[n])
	if m.Role != "tool" || m.Content == nil {
		ch.T.Fatalf("round %d: last message = %+v", n, m)
	}
	return *m.Content
}

func (ch *chartHarness) storedCharts() int {
	ch.T.Helper()
	return ch.count(`SELECT count(*) FROM ai_messages WHERE chart_encrypted IS NOT NULL`)
}

// The flag and the allowlist come in through Feature.Env, so this also covers
// how Register reads ASSISTANT_CHART_TOOL_ENABLED and
// ASSISTANT_Q_CHARTS_ALLOWLIST.
func TestChartToolGating(t *testing.T) {
	user := uuid.New()
	listed := uuid.NewString() + ", " + user.String()
	cases := []struct {
		name      string
		flag      string
		allowlist string
		free      bool
		scoped    bool
		linked    bool
		want      bool
	}{
		{name: "flag on", flag: "true", want: true},
		{name: "flag off, no allowlist"},
		{name: "flag off, user on the allowlist", allowlist: listed, want: true},
		{name: "flag off, another user on the allowlist", allowlist: uuid.NewString()},
		{name: "free user on the allowlist", allowlist: listed, free: true},
		{name: "scoped session", flag: "true", allowlist: listed, scoped: true},
		{name: "conversation a messaging chat reads", flag: "true", allowlist: listed, linked: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ch := newChartHarness(t, map[string]string{chartToolEnv: c.flag, qChartsAllowlistEnv: c.allowlist})
			ch.exec(`INSERT INTO users (id, email, password_hash, created_at, is_verified) VALUES ($1, 'gate@example.com', 'x', now(), true)`, user)
			if !c.free {
				ch.makePro(user)
			}
			conv := ch.conversation(user)
			if c.linked {
				ch.exec(`INSERT INTO messaging_links (id, user_id, platform, external_id, created_at, conversation_id)
					VALUES ($1, $2, 'telegram', '4242', now(), $3)`, uuid.New(), user, conv)
			}
			token := ch.Token(user)
			if c.scoped {
				token = ch.pat(user, "assistant:write")
			}
			ch.chat(token, conv, say("Fine."))
			if got := offeredTools(ch.turnHarness)[buildChartToolName]; got != c.want {
				t.Fatalf("build_chart offered = %v, want %v", got, c.want)
			}
		})
	}
}

func TestChartToolNotOfferedToFreeUser(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user := ch.CreateUser("free@example.com")
	conv := ch.conversation(user)
	// The model calls it anyway.
	turn, _ := ch.chat(ch.Token(user), conv, callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL")), say("No chart."))
	if offeredTools(ch.turnHarness)[buildChartToolName] {
		t.Fatal("build_chart offered to a free user")
	}
	if got := ch.toolResult(1); got != unknownToolPayload {
		t.Fatalf("tool result = %s", got)
	}
	if len(ch.stub.calls) != 0 || turn.Chart != nil || ch.storedCharts() != 0 {
		t.Fatalf("ChartData calls = %v, chart = %+v", ch.stub.calls, turn.Chart)
	}
}

func TestChartsForTurnSkipsEntitlementsWhenGateIsShut(t *testing.T) {
	// A nil entitlements service panics when asked.
	if (&handlers{}).chartsForTurn(context.Background(), uuid.New(), false) {
		t.Fatal("charts allowed with the gate shut")
	}
}

func TestChartToolNotOfferedOnFileOrReadOnlyTurn(t *testing.T) {
	ch := newChartHarness(t, map[string]string{chartToolEnv: "true", "ASSISTANT_IMAGES_ENABLED": "true"})
	user, conv := ch.proConversation("file@example.com")
	convID := uuid.MustParse(conv)
	ctx := context.Background()
	call := callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL"))

	reset := func() {
		ch.client.seen, ch.client.tools, ch.client.replies = nil, nil, []ai.Message{call, say("No chart.")}
	}
	refused := func(name, want string) {
		t.Helper()
		if ch.client.calls() != 2 {
			t.Fatalf("%s: model calls = %d", name, ch.client.calls())
		}
		if toolNames(ch.client.tools[0])[buildChartToolName] != 0 {
			t.Fatalf("%s: build_chart offered", name)
		}
		if got := ch.toolResult(1); got != want {
			t.Fatalf("%s: tool result = %s", name, got)
		}
		if len(ch.stub.calls) != 0 || ch.storedCharts() != 0 {
			t.Fatalf("%s: ChartData called %d times", name, len(ch.stub.calls))
		}
	}

	reset()
	if r := ch.DoMultipart(chatPath(conv), ch.Token(user), "chart this", fakePNG(256)); r.Status != 200 {
		t.Fatalf("image turn = %d %s", r.Status, r.Body)
	}
	refused("image turn", unknownToolPayload)

	reset()
	ch.h.chartTool = true // ch.h is not the registered handler.
	if _, err := ch.h.runProactive(ctx, user, convID, "check"); err != nil {
		t.Fatal(err)
	}
	refused("scheduled check", readOnlyRefusal)

	// generate itself refuses, whatever the caller asked for.
	reset()
	if _, err := ch.h.generate(ctx, ch.client, user, convID, turnOptions{readOnly: true, charts: true}); err != nil {
		t.Fatal(err)
	}
	refused("read-only with charts set", readOnlyRefusal)

	reset()
	csv := "a,b"
	if _, err := ch.h.generate(ctx, ch.client, user, convID, turnOptions{mode: modeDeferredEveryWrite, csvText: &csv, charts: true}); err != nil {
		t.Fatal(err)
	}
	refused("file with charts set", unknownToolPayload)
}

// An earlier image shuts the extended tools, not the chart tool: it reads only
// public data.
func TestChartToolStaysWhenOnlyHistoryHasAFile(t *testing.T) {
	t.Setenv(extendedEnv, "true")
	ch := newChartHarness(t, map[string]string{chartToolEnv: "true", "ASSISTANT_IMAGES_ENABLED": "true"})
	user, conv := ch.proConversation("history@example.com")
	ch.client.replies = []ai.Message{say("A cat.")}
	if r := ch.DoMultipart(chatPath(conv), ch.Token(user), "what is this", fakePNG(256)); r.Status != 200 {
		t.Fatalf("image turn = %d %s", r.Status, r.Body)
	}
	ch.client.replies = []ai.Message{callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL")), say("Up.")}
	r := ch.Do("POST", chatPath(conv), ch.Token(user), map[string]any{"content": "chart revenue", "context": quickContext})
	var turn turnResponse
	r.JSON(t, &turn)
	if r.Status != 200 || turn.Chart == nil || !offeredTools(ch.turnHarness)[buildChartToolName] {
		t.Fatalf("turn = %d %s", r.Status, r.Body)
	}
	assertExtended(t, ch.turnHarness, false)
}

func TestChartTurnAttachesAndPersistsChart(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("chart@example.com")
	token := ch.Token(user)

	plain, r := ch.chat(token, conv, say("Hi."))
	if plain.Chart != nil || plain.Message.Chart != nil || strings.Contains(string(r.Body), `"chart"`) {
		t.Fatalf("turn without a chart = %s", r.Body)
	}

	turn, _ := ch.chat(token, conv, callTool("1", buildChartToolName, twoPanelArgs), say("Revenue rose."))
	if turn.Kind != "message" || turn.Message.Content != "Revenue rose." || turn.Chart == nil {
		t.Fatalf("turn = %+v", turn)
	}
	c := turn.Chart
	if c.Version != 1 || c.ID == "" || c.Title != "AAPL vs MSFT" || len(c.Panels) != 2 || len(c.Panels[0].Series) != 2 ||
		!reflect.DeepEqual(c.Panels[0].Series[1].Values, []*float64{fp(4), fp(5), fp(6)}) {
		t.Fatalf("chart = %+v", c)
	}
	if !reflect.DeepEqual(turn.Message.Chart, c) {
		t.Fatalf("message chart %+v differs from turn chart %+v", turn.Message.Chart, c)
	}
	if got := ch.toolResult(2); !strings.Contains(got, `"status":"chart_attached"`) {
		t.Fatalf("tool result = %s", got)
	}

	saved, r := ch.reload(token, conv)
	if len(saved.Messages) != 4 {
		t.Fatalf("messages = %d", len(saved.Messages))
	}
	last := saved.Messages[3]
	if last.ID != turn.Message.ID || !reflect.DeepEqual(last.Chart, c) {
		t.Fatalf("reloaded = %+v, want %+v", last, c)
	}
	if n := strings.Count(string(r.Body), `"chart":`); n != 1 {
		t.Fatalf("chart keys on reload = %d, want 1: %s", n, r.Body)
	}

	var sealed []byte
	if err := ch.Deps.DB.QueryRow(context.Background(), `SELECT chart_encrypted FROM ai_messages WHERE id = $1`,
		uuid.MustParse(turn.Message.ID)).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("AAPL")) {
		t.Fatal("chart stored in the clear")
	}
}

func TestChartTurnStreams(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("stream@example.com")
	ch.client.replies = []ai.Message{callTool("1", buildChartToolName, twoPanelArgs), say("Revenue rose.")}
	r := ch.Do("POST", "/v1/ai/assistant/conversations/"+conv+"/stream", ch.Token(user), map[string]any{"content": "chart it"})
	frames := parseFrames(t, r.Body)
	if events(frames) != "started,tool,turn,done" || frames[1].data != `{"label":"Building a chart…"}` {
		t.Fatalf("frames = %+v", frames)
	}
	var turn turnResponse
	if err := json.Unmarshal([]byte(frames[2].data), &turn); err != nil {
		t.Fatal(err)
	}
	if turn.Chart == nil || !reflect.DeepEqual(turn.Chart, turn.Message.Chart) {
		t.Fatalf("turn = %s", frames[2].data)
	}
}

func TestTwoBuildChartCallsLastWins(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("two@example.com")
	turn, _ := ch.chat(
		ch.Token(user), conv,
		callTool("1", buildChartToolName, chartArgs("First", "revenue", "AAPL")),
		callTool("2", buildChartToolName, chartArgs("Second", "netIncome", "AAPL")),
		say("Done."),
	)
	if turn.Chart == nil || turn.Chart.Title != "Second" {
		t.Fatalf("chart = %+v", turn.Chart)
	}
	saved, _ := ch.reload(ch.Token(user), conv)
	if !reflect.DeepEqual(saved.Messages[1].Chart, turn.Chart) {
		t.Fatalf("reloaded = %+v", saved.Messages[1].Chart)
	}
}

func TestTwoBuildChartCallsFailedSecondKeepsFirst(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	ch.stub.errFor = map[string]error{"netIncome": errors.New("upstream down")}
	user, conv := ch.proConversation("second@example.com")
	turn, _ := ch.chat(
		ch.Token(user), conv,
		callTool("1", buildChartToolName, chartArgs("First", "revenue", "AAPL")),
		callTool("2", buildChartToolName, chartArgs("Second", "netIncome", "AAPL")),
		say("Done."),
	)
	if len(ch.stub.calls) != 2 || ch.toolResult(2) != chartUnavailablePayload {
		t.Fatalf("calls = %d, result = %s", len(ch.stub.calls), ch.toolResult(2))
	}
	if turn.Chart == nil || turn.Chart.Title != "First" {
		t.Fatalf("chart = %+v", turn.Chart)
	}
}

func TestChartTurnKeepsChartPastTheRoundLimit(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("rounds@example.com")
	replies := []ai.Message{callTool("1", buildChartToolName, chartArgs("Early", "revenue", "AAPL"))}
	for range maxToolRounds - 1 {
		replies = append(replies, callTool("2", "get_financial_overview", `{}`))
	}
	turn, _ := ch.chat(ch.Token(user), conv, append(replies, say("Final."))...)
	if ch.client.calls() != maxToolRounds+1 || *lastMessage(ch.client.seen[maxToolRounds]).Content != finalAnswerAsk {
		t.Fatalf("model calls = %d", ch.client.calls())
	}
	if turn.Message.Content != "Final." || turn.Chart == nil || turn.Chart.Title != "Early" {
		t.Fatalf("turn = %+v", turn)
	}
}

func TestChartTurnEndingInProposalDropsChart(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("proposal@example.com")
	turn, r := ch.chat(
		ch.Token(user), conv,
		callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL")),
		callTool("2", "delete_goal", `{"id":"`+uuid.NewString()+`"}`),
	)
	if turn.Kind != "confirmation_required" || len(ch.stub.calls) != 1 {
		t.Fatalf("turn = %s", r.Body)
	}
	if strings.Contains(string(r.Body), `"chart"`) || ch.storedCharts() != 0 {
		t.Fatalf("a proposal kept its chart: %s", r.Body)
	}
}

// A run that built a chart and then failed on the user's own key leaves nothing
// to the run that replaces it.
func TestChartTurnCredentialFallbackStartsClean(t *testing.T) {
	ch := newChartHarness(t, map[string]string{chartToolEnv: "true", "AI_USER_CREDENTIAL_FALLBACK": "true"})
	user, conv := ch.proConversation("fallback@example.com")
	own := &scripted{replies: []ai.Message{callTool("1", buildChartToolName, chartArgs("Own key", "revenue", "AAPL"))}}
	own.before = func(context.Context, []ai.Message) error {
		if own.calls() == 1 {
			return &ai.UpstreamError{Status: http.StatusUnauthorized}
		}
		return nil
	}
	ch.client.replies = []ai.Message{say("From Norviq's key.")}
	resolved := ai.ResolvedClient{Client: own, Credential: &ai.Credential{ID: uuid.New(), UserID: user, Provider: "openai"}}
	res, err := ch.h.runTurn(context.Background(), resolved, user, uuid.MustParse(conv), turnOptions{mode: modeDeferredDestructiveOnly, charts: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.stub.calls) != 1 || res.text != "From Norviq's key." || res.chart != nil {
		t.Fatalf("calls = %d, result = %+v", len(ch.stub.calls), res)
	}
	if !offeredTools(ch.turnHarness)[buildChartToolName] {
		t.Fatal("the second run lost build_chart")
	}
}

func TestChartToolErrorsFollowTheReadTools(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("errors@example.com")
	opt := turnOptions{mode: modeDeferredDestructiveOnly, charts: true}
	call := callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL"))

	ch.h.src.ChartData = nil // unwired: the tool returns an error.
	ch.client.replies = []ai.Message{call, say("No data.")}
	res, err := ch.h.generate(context.Background(), ch.client, user, uuid.MustParse(conv), opt)
	if err != nil || res.text != "No data." || res.chart != nil {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if got := ch.toolResult(1); got != readToolFailure {
		t.Fatalf("tool result = %s", got)
	}
	if !strings.Contains(ch.logs.String(), "ai_read_tool_failed tool=build_chart") {
		t.Fatalf("log = %s", ch.logs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch.h.src.ChartData = func(context.Context, uuid.UUID, market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		cancel()
		return market.ChartBuilderResponse{}, nil, context.Canceled
	}
	ch.client.replies = []ai.Message{call, say("Too late.")}
	if _, err := ch.h.generate(ctx, ch.client, user, uuid.MustParse(conv), opt); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// Infinity has no JSON form, so such a chart can be neither stored nor sent.
// build_chart never makes one; persistReply must keep the reply all the same.
func TestChartTurnKeepsReplyWhenChartCannotBeEncoded(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("inf@example.com")
	bad := &AssistantChart{Version: assistantChartVersion, Panels: []AssistantChartPanel{{
		Series: []AssistantChartSeries{{Symbol: "AAPL", Values: []*float64{fp(math.Inf(1))}}},
	}}}
	id, _, saved, err := ch.h.persistReply(context.Background(), user, uuid.MustParse(conv), "Up.", bad)
	if err != nil || id == uuid.Nil || saved != nil {
		t.Fatalf("persistReply = %v, %+v, %v", id, saved, err)
	}
	if got := ch.storedMessages(conv); len(got) != 1 || got[0] != "Up." || ch.storedCharts() != 0 {
		t.Fatalf("stored = %q", got)
	}
	if !strings.Contains(ch.logs.String(), "ai_chart_not_saved") {
		t.Fatalf("log = %s", ch.logs)
	}
}

func TestChartTurnPersistsNonFiniteValueAsGap(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	ch.stub.values["revenue"]["AAPL"] = []*float64{fp(1), fp(math.Inf(1)), fp(3)}
	user, conv := ch.proConversation("gap@example.com")
	turn, _ := ch.chat(ch.Token(user), conv, callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL")), say("Up."))
	if turn.Chart == nil || !reflect.DeepEqual(turn.Chart.Panels[0].Series[0].Values, []*float64{fp(1), nil, fp(3)}) {
		t.Fatalf("chart = %+v", turn.Chart)
	}
	saved, _ := ch.reload(ch.Token(user), conv)
	if !reflect.DeepEqual(saved.Messages[1].Chart, turn.Chart) {
		t.Fatalf("reloaded = %+v", saved.Messages[1].Chart)
	}
}

// An empty answer becomes "I couldn't generate a reliable response", which must
// not sit above a chart.
func TestChartTurnFallbackTextDropsChart(t *testing.T) {
	build := callTool("1", buildChartToolName, chartArgs("T", "revenue", "AAPL"))
	pastLimit := []ai.Message{build}
	for range maxToolRounds - 1 {
		pastLimit = append(pastLimit, callTool("2", "get_financial_overview", `{}`))
	}
	for name, replies := range map[string][]ai.Message{
		"reply without a tool call":    {build, say(" \n")},
		"final answer after the limit": append(pastLimit, say("")),
	} {
		t.Run(name, func(t *testing.T) {
			ch := newChartHarness(t, chartsOn)
			user, conv := ch.proConversation("empty@example.com")
			turn, r := ch.chat(ch.Token(user), conv, replies...)
			if len(ch.stub.calls) != 1 || ch.client.calls() != len(replies) || turn.Message.Content != emptyAnswerText {
				t.Fatalf("turn = %s", r.Body)
			}
			if strings.Contains(string(r.Body), `"chart"`) || ch.storedCharts() != 0 {
				t.Fatalf("the fallback text kept a chart: %s", r.Body)
			}
		})
	}
}

func TestReloadWithCorruptChartOmitsChart(t *testing.T) {
	ch := newChartHarness(t, chartsOn)
	user, conv := ch.proConversation("corrupt@example.com")
	token := ch.Token(user)
	turn, _ := ch.chat(token, conv, callTool("1", buildChartToolName, twoPanelArgs), say("Revenue rose."))
	if turn.Chart == nil {
		t.Fatal("no chart to corrupt")
	}
	seal := func(plain string) []byte {
		t.Helper()
		b, err := ch.h.pii.EncryptString(plain)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, c := range []struct {
		name, reason string
		stored       []byte
	}{
		{"not an envelope", "decrypt", []byte("SECRETCHART")},
		{"not JSON", "decode", seal("SECRETCHART")},
		{"wrong type", "decode", seal(`{"version":1,"panels":"SECRETCHART"}`)},
		{"null", "version", seal(`null`)},
		{"no panels", "empty", seal(`{"version":1,"title":"SECRETCHART","panels":[]}`)},
		{"later version", "version", seal(`{"version":2,"title":"SECRETCHART","panels":[]}`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(ch.logs.String())
			ch.exec(`UPDATE ai_messages SET chart_encrypted = $1 WHERE id = $2`, c.stored, uuid.MustParse(turn.Message.ID))
			saved, r := ch.reload(token, conv)
			if len(saved.Messages) != 2 || saved.Messages[1].Content != "Revenue rose." || strings.Contains(string(r.Body), `"chart"`) {
				t.Fatalf("reload = %s", r.Body)
			}
			log := ch.logs.String()[before:]
			if !strings.Contains(log, "level=WARN msg=ai_chart_omitted") || !strings.Contains(log, "reason="+c.reason) || strings.Contains(log, "SECRETCHART") {
				t.Fatalf("log = %s", log)
			}
		})
	}
}

// assistant_chart_turn.golden.json is the decode fixture the web and iOS apps
// copy. The chart comes out of build_chart; only its random id is replaced.
func TestChartJSONShape(t *testing.T) {
	stub := newChartStub()
	stub.periods = []string{"FY2022", "FY2023", "FY2024"}
	stub.values = map[string]map[string][]*float64{
		"revenue":           {"AAPL": {fp(394328000000), fp(383285000000), fp(391035000000)}, "MSFT": {fp(198270000000), nil, fp(245122000000)}},
		"grossProfitMargin": {"AAPL": {fp(0.4331), fp(0.4413), fp(0.4621)}},
	}
	stub.missing = map[string]string{"VOO": "unavailable"}
	tools := &readTools{src: &Sources{ChartData: func(ctx context.Context, user uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		resp, missing, err := stub.fn(ctx, user, q)
		for i := range resp.Series {
			if resp.Series[i].MetricKey == "grossProfitMargin" {
				resp.Series[i].Format, resp.Series[i].Currency = "percent", nil
			}
		}
		return resp, missing, err
	}}}
	slot := &chartSlot{}
	runChart(t, tools, slot, `{"title":"Apple vs Microsoft","subtitle":"Annual reports","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["AAPL","MSFT","VOO"]},
		{"title":"Apple gross margin","kind":"line","metric":"grossProfitMargin","symbols":["AAPL"]}]}`)
	if slot.chart == nil {
		t.Fatal("no chart")
	}
	slot.chart.ID = "7c1f5f0e-2d0b-4a56-9a0e-5f3b1c8d2e47"

	origin, conv := originReply, "3B0A6C1E-5C7B-4F0E-8B1D-6E2F4A9C7D10"
	raw, err := apijson.Marshal(turnResponse{
		Kind: "message", ConversationID: conv,
		Message: messageResponse{
			ID: "A4D2E8B6-1F3C-4E5A-9B7D-0C8E6F2A1B34", ConversationID: conv, Role: roleAssistant,
			Content:   "Apple's revenue was $391.0B in FY2024, against $245.1B for Microsoft. Apple's gross margin rose to 46.2%.",
			CreatedAt: "2026-12-02T09:30:00Z", Origin: &origin, Chart: slot.chart,
		},
		Chart: slot.chart,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Indent(&got, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	got.WriteByte('\n')
	want, err := os.ReadFile("testdata/assistant_chart_turn.golden.json")
	if err != nil || got.String() != string(want) {
		t.Fatalf("golden differs (%v); this build sends:\n%s", err, got.String())
	}
}
