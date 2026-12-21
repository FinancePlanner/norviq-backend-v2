// Package assistant ports the AI feature controllers: AIAssistantController
// (conversations, turns, tips, preferences, usage, pending actions, position
// memos), ActionCatalogController, AIChatController, AIInsightsController and
// AIViewSummaryController, plus the assistant's background jobs.
package assistant

import (
	"net/http"
	"os"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/features/aiplatform"
	"norviq-api/internal/features/market"
	"norviq-api/internal/features/tax"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/crypto"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/telegram"
	"norviq-api/internal/server"
	"norviq-api/internal/store/assistantdb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

// maxMessageCharacters is AIAssistantTurnCoordinator.maxMessageCharacters.
const maxMessageCharacters = 12000

// Feature mounts the AI feature routes.
type Feature struct {
	// Now overrides the clock (tests).
	Now func() time.Time
	// Sources wires the other domains' services the AI surfaces read; see
	// Sources. Nil leaves every source-dependent route unregistered (404).
	Sources SourcesFunc

	// Telegram overrides the environment's bot configuration (tests);
	// TelegramBaseURL points the bot client at a stand-in API.
	Telegram        *telegram.Config
	TelegramBaseURL string

	// Env overrides os.Getenv (tests).
	Env func(string) string

	// memo is PositionMemoService; tests inject one.
	memo memoGenerator
}

// Name implements server.Feature.
func (Feature) Name() string { return "assistant" }

type handlers struct {
	// extendedTools is ASSISTANT_EXTENDED_TOOLS_ENABLED.
	extendedTools bool

	// chartTool is ASSISTANT_CHART_TOOL_ENABLED and sentimentTools is
	// ASSISTANT_SENTIMENT_TOOLS_ENABLED; qChartsAllowlist is
	// ASSISTANT_Q_CHARTS_ALLOWLIST. See qToolsAllowed and chartToolAllowed.
	chartTool, sentimentTools bool
	qChartsAllowlist          map[uuid.UUID]bool

	d   *server.Deps
	q   *assistantdb.Queries
	pii *crypto.PII
	ai  *ai.Platform
	ent *entitlements.Service
	now func() time.Time

	src     Sources
	actions *actionServices
	reads   *readTools
	memo    memoGenerator
	bot     *telegramBot // nil without a configured Telegram bot

	// imagesEnabled is ASSISTANT_IMAGES_ENABLED: whether a turn may attach images.
	imagesEnabled bool
	// documentsEnabled is ASSISTANT_DOCUMENTS_ENABLED: whether a turn may attach
	// a PDF or CSV.
	documentsEnabled bool
	// webSearch runs Ask Q's web_search tool; nil when Claude's web search is
	// unavailable or ASSISTANT_WEB_SEARCH_ENABLED is off, and then no turn
	// offers the tool. See webSearchForTurn.
	webSearch webSearcher
	// webSearchDailyLimit is ASSISTANT_WEB_SEARCH_DAILY_LIMIT; see
	// chargeWebSearchBudget.
	webSearchDailyLimit int
	// largeTurns holds a slot per running large file turn; see holdLargeTurnSlot.
	// The server registers one handlers, so this is process-wide.
	largeTurns chan struct{}
}

func newHandlers(d *server.Deps, now func() time.Time, sources SourcesFunc) (*handlers, error) {
	p, err := aiplatform.Platform(d)
	if err != nil {
		return nil, err
	}
	pii, err := crypto.PIIFromEnv(d.Config.IsProduction(), d.Logger)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	q := assistantdb.New(d.DB)
	var src Sources
	if sources != nil {
		if src, err = sources(d); err != nil {
			return nil, err
		}
	}
	if src.Tax == nil {
		if src.Tax, err = tax.SharedDashboard(d); err != nil {
			return nil, err
		}
	}
	acts, err := newActionServices(d, q, now)
	if err != nil {
		return nil, err
	}
	mkt, err := market.SharedService(d)
	if err != nil {
		return nil, err
	}
	h := &handlers{
		d: d, q: q, pii: pii, ai: p, ent: entitlements.NewFromEnv(d.DB), now: now, src: src, actions: acts,
		largeTurns:    make(chan struct{}, maxLargeTurns),
		extendedTools: config.Bool(os.Getenv(extendedToolsEnv), false),
	}
	// Read here, not only in Register: the Telegram bridge and the jobs build
	// their own handlers and must honor the switch too.
	h.webSearchDailyLimit = config.Int(os.Getenv(webSearchDailyLimitEnv), defaultWebSearchDailyLimit)
	if config.Bool(os.Getenv(webSearchEnv), true) && h.webSearchDailyLimit > 0 {
		h.webSearch = webSearcherFor(p, d.Logger)
	}
	h.reads = &readTools{src: &h.src, expenses: acts.expenses, market: mkt, db: d.DB, now: now}
	var news memoNewsFunc
	if src.StockNews != nil {
		news = sourceMemoNews(src.StockNews)
	}
	h.memo = newPositionMemos(h, mkt, news)
	return h, nil
}

// Register mounts the routes as routes.swift and each boot(routes:) did.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	h, err := newHandlers(d, f.Now, f.Sources)
	if err != nil {
		return err
	}
	if f.memo != nil {
		h.memo = f.memo
	}
	env := f.Env
	if env == nil {
		env = os.Getenv
	}
	h.imagesEnabled = config.Bool(env(imagesEnabledEnv), false)
	h.documentsEnabled = config.Bool(env(documentsEnabledEnv), false)
	h.chartTool = config.Bool(env(chartToolEnv), false)
	h.sentimentTools = config.Bool(env(sentimentToolsEnv), false)
	if !config.Bool(env(webSearchEnv), true) {
		h.webSearch = nil
	}
	var invalid int
	h.qChartsAllowlist, invalid = parseUUIDAllowlist(env(qChartsAllowlistEnv))
	if invalid > 0 {
		d.Logger.Warn("assistant_q_charts_allowlist_invalid_entries", "env", qChartsAllowlistEnv, "invalid", invalid)
	}
	tg := f.Telegram
	if tg == nil {
		tg = telegram.Load(nil, d.Config.IsProduction(), d.Logger)
	}
	if h.bot = newTelegramBot(h, tg); h.bot != nil && f.TelegramBaseURL != "" {
		h.bot.client.BaseURL = f.TelegramBaseURL
	}
	// TelegramWebhookController: at the root, outside every authenticator;
	// the secret header is the whole door.
	r.Root.POST("/webhooks/telegram", h.telegramWebhook)

	// ActionCatalogController: any authenticated credential, no limiter.
	r.V1.GET("/actions/catalog", h.actionCatalog, d.Auth.Scoped(), auth.Guard())

	// AIAssistantController sits under routes.swift's `ratelimit:ai`, which
	// runs before the controller's authenticator (per client IP).
	aiLimit := d.Limiter.Limit(20, 60*time.Second, "ratelimit:ai")
	scoped := []echo.MiddlewareFunc{aiLimit, d.Auth.Scoped(), auth.Guard()}
	read := append(append([]echo.MiddlewareFunc{}, scoped...), auth.RequireScope(auth.ScopeAssistantRead))
	write := append(append([]echo.MiddlewareFunc{}, scoped...), auth.RequireScope(auth.ScopeAssistantWrite))

	a := "/ai/assistant"
	r.V1.GET(a+"/conversations", h.listConversations, read...)
	r.V1.GET(a+"/conversations/:id", h.getConversation, read...)
	r.V1.GET(a+"/preferences", h.getPreferences, read...)
	r.V1.GET(a+"/tips", h.listTips, read...)
	r.V1.GET(a+"/usage", h.getUsage, read...)
	r.V1.GET(a+"/actions", h.listPendingActions, read...)

	r.V1.POST(a+"/conversations", h.createConversation, write...)
	r.V1.DELETE(a+"/conversations/:id", h.deleteConversation, write...)
	r.V1.POST(a+"/conversations/:id/messages", h.createMessage, write...)
	r.V1.PUT(a+"/preferences", h.updatePreferences, write...)
	r.V1.POST(a+"/tips/:id/seen", h.markTipSeen, write...)
	r.V1.DELETE(a+"/tips/:id", h.dismissTip, write...)
	r.V1.POST(a+"/actions/:id/cancel", h.cancelAction, write...)

	// Turn surfaces read through AIReadToolRegistry and the memo writer, so
	// they are registered only once every read source and the memo writer
	// are wired; until then they answer 404.
	if h.turnsReady() {
		turn := write
		if h.imagesEnabled || h.documentsEnabled {
			// Three files outrun the app-wide body cap. With the flag off the
			// routes keep that cap and nothing buffers 16 MB for a disabled feature.
			r.AllowLargeBody(http.MethodPost, "/v1"+a+"/conversations/:id/chat", turnBodyLimit)
			r.AllowLargeBody(http.MethodPost, "/v1"+a+"/conversations/:id/stream", turnBodyLimit)
			// After the authenticator in write, so the bucket is per user. The slot
			// comes after the limiter, so a flood the limiter stops never holds one.
			turn = append(append([]echo.MiddlewareFunc{}, write...),
				onlyMultipart(d.Limiter.Limit(imageTurnsPerMinute, time.Minute, imageTurnLimitKey), h.holdLargeTurnSlot))
		}
		r.V1.POST(a+"/conversations/:id/chat", h.chat, turn...)
		r.V1.POST(a+"/conversations/:id/stream", h.streamChat, turn...)
		// /v1/ai/chat: SessionToken only, first-party, no scope middleware.
		r.V1.POST("/ai/chat", h.aiChat, aiLimit, d.Auth.Session(), auth.Guard())
	}
	// Confirming executes whatever write the assistant proposed, so it stays
	// first-party: SessionToken, guard, FirstPartyOnly (no scope check).
	r.V1.POST(a+"/actions/:id/confirm", h.confirmAction, aiLimit, d.Auth.Session(), auth.Guard(), auth.FirstPartyOnly())

	r.V1.GET("/ai/memos", h.listMemos, read...)
	r.V1.GET("/ai/memos/:id", h.getMemo, read...)
	r.V1.POST("/ai/memos/:id/bookmark", h.bookmarkMemo, write...)
	r.V1.DELETE("/ai/memos/:id", h.deleteMemo, write...)

	// AIInsightsController and AIViewSummaryController: the same
	// `ratelimit:ai` group, then their own authenticator, guard and
	// assistant.read scope. Each is registered only once its sources are
	// wired.
	if h.src.hasDashboard() {
		r.V1.GET("/ai/insights/expenses", h.insightHandler("expenses"), read...)
		r.V1.GET("/ai/insights/portfolio", h.insightHandler("portfolio"), read...)
		r.V1.GET("/ai/insights/summary", h.insightHandler("summary"), read...)
	}
	if h.src.viewSummaryReady() {
		r.V1.GET("/ai/view-summary/:scope", h.viewSummary, read...)
	}
	return nil
}
