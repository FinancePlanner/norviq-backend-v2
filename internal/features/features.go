// Package features is the registry of ported Vapor controllers and
// background jobs. A route listed here is served; every other route is a 404.
package features

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"norviq-api/internal/config"
	"norviq-api/internal/features/accountdeletion"
	"norviq-api/internal/features/achievements"
	"norviq-api/internal/features/activity"
	"norviq-api/internal/features/admin"
	"norviq-api/internal/features/aiplatform"
	"norviq-api/internal/features/articles"
	"norviq-api/internal/features/assets"
	"norviq-api/internal/features/assistant"
	"norviq-api/internal/features/autobuys"
	"norviq-api/internal/features/automation"
	"norviq-api/internal/features/badges"
	"norviq-api/internal/features/banking"
	"norviq-api/internal/features/billing"
	"norviq-api/internal/features/boards"
	"norviq-api/internal/features/brokers"
	"norviq-api/internal/features/budgeting"
	"norviq-api/internal/features/cadence"
	"norviq-api/internal/features/crypto"
	"norviq-api/internal/features/dashboard"
	"norviq-api/internal/features/dataexport"
	"norviq-api/internal/features/digest"
	"norviq-api/internal/features/dips"
	"norviq-api/internal/features/earnings"
	"norviq-api/internal/features/expenseimport"
	"norviq-api/internal/features/expenses"
	"norviq-api/internal/features/feedback"
	"norviq-api/internal/features/financing"
	"norviq-api/internal/features/fxrates"
	"norviq-api/internal/features/goalplanning"
	"norviq-api/internal/features/goals"
	"norviq-api/internal/features/groups"
	"norviq-api/internal/features/identity"
	"norviq-api/internal/features/insights"
	"norviq-api/internal/features/integrations"
	"norviq-api/internal/features/macro"
	"norviq-api/internal/features/market"
	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketmood"
	"norviq-api/internal/features/marketshare"
	"norviq-api/internal/features/networth"
	"norviq-api/internal/features/news"
	"norviq-api/internal/features/notifications"
	"norviq-api/internal/features/ops"
	"norviq-api/internal/features/ownership"
	"norviq-api/internal/features/pilots"
	"norviq-api/internal/features/planning"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/portfoliomgmt"
	"norviq-api/internal/features/rebalancing"
	"norviq-api/internal/features/recaps"
	"norviq-api/internal/features/receipts"
	"norviq-api/internal/features/reporting"
	"norviq-api/internal/features/research"
	"norviq-api/internal/features/retirement"
	"norviq-api/internal/features/scenarios"
	"norviq-api/internal/features/sharing"
	"norviq-api/internal/features/simulations"
	"norviq-api/internal/features/social"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/features/stocks"
	"norviq-api/internal/features/tax"
	"norviq-api/internal/features/terminalpositions"
	"norviq-api/internal/features/watchlist"
	"norviq-api/internal/platform/achievementhooks"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/queue"
	"norviq-api/internal/server"
	"norviq-api/internal/store/cryptodb"

	"github.com/google/uuid"
)

// All returns every ported feature, in Vapor's registration order where it
// matters (a route registered twice is an error, not an override).
//
// ctx is the process lifetime: detached work (exports, group fan-out, live
// achievement checks) runs under it and ends when serve cancels it.
func All(ctx context.Context) []server.Feature {
	return []server.Feature{
		billing.Feature{},
		notifications.Feature{Premium: func(d *server.Deps) notifications.PremiumGate {
			return entitlements.NamedGate{Service: entitlements.NewFromEnv(d.DB)}
		}},
		activity.Feature{},
		// BadgeService records each new tier as a legacy achievement
		// (AchievementService.recordLegacyBadge).
		badges.Feature{OnEarned: func(d *server.Deps) badges.EarnedHook {
			return func(ctx context.Context, userID uuid.UUID, badgeType, tier string, earnedAt time.Time) {
				achievements.RecordLegacyBadge(ctx, d.DB, d.Logger, userID, badgeType, tier, earnedAt)
			}
		}},
		feedback.Feature{},
		assets.Feature{Search: func(d *server.Deps) (assets.SymbolSearch, error) {
			svc, err := market.SharedService(d)
			if err != nil {
				return nil, err
			}
			return marketSearch{svc}, nil
		}},
		aiplatform.Feature{},
		market.Feature{Premium: func(d *server.Deps) market.PremiumGate {
			return entitlements.NamedGate{Service: entitlements.NewFromEnv(d.DB)}
		}},
		cadence.Feature{Premium: func(d *server.Deps) cadence.PremiumGate {
			return entitlements.NamedGate{Service: entitlements.NewFromEnv(d.DB)}
		}},
		// Dip finder (/v1/dips).
		dips.Feature{},
		// MarketBriefController (/v1/market/brief, behind MARKET_BRIEF_ENABLED).
		marketbrief.Feature{},
		// Market mood (/v1/market/mood, behind MARKET_MOOD_ENABLED).
		marketmood.Feature{},
		// Who holds a US stock (/v1/ownership, behind OWNERSHIP_ENABLED).
		ownership.Feature{},
		marketshare.Feature{},
		earnings.Feature{},
		// MacroController (/v1/macro/*).
		macro.Feature{},
		// Watchlist, lists, CSV import, price targets, smart screens and
		// holding risk profiles.
		watchlist.Feature{},
		// TaxController (/v1/tax/*).
		tax.Feature{},
		// Identity: auth, tokens, OAuth server, profile and
		// onboarding.
		identity.Feature{},
		statistics.Feature{},
		// BudgetingEngineController (drift, reallocations, templates).
		budgeting.Feature{},
		reporting.Feature{},
		// Expenses, budget snapshots/items and reports. Expense writes run
		// the budgeting engine's drift evaluator, as DefaultExpensesService
		// did; the reports overview reads the statistics overview.
		expenses.Feature{
			Drift: budgetDrift,
			Overview: func(d *server.Deps) expenses.OverviewSource {
				return expenses.StatisticsOverview{Cross: statistics.SharedCross(d)}
			},
		},
		// Spreadsheet import and receipts (throttled groups in routes.swift).
		expenseimport.Feature{},
		receipts.Feature{},
		// PortfolioController, PortfolioShareController (authenticated
		// routes).
		portfolio.Feature{},
		// Portfolio management: /v1/portfolios CRUD, members,
		// invitations, cash positions, account assignment.
		portfoliomgmt.Feature{},
		// Portfolio rebalancing (portfolio-scoped routes) and simulations.
		rebalancing.Feature{ScheduleAchievementCheck: scheduleAchievementCheck},
		simulations.Feature{},
		// Holdings, manual transactions and the stock share page.
		stocks.Feature{},
		// StockController research notes (/v1/research).
		research.Feature{},
		// RetirementController portfolio routes.
		retirement.Feature{ScheduleAchievementCheck: scheduleAchievementCheck},
		// ScenarioController: snapshot, scenario and scenario-run routes.
		scenarios.Feature{},
		// GoalPlanningController (/v1/financial-goals); unregistered when
		// GOAL_PLANNING_ENABLED is off, as in routes.swift.
		goalplanning.Feature{ScheduleAchievementCheck: scheduleAchievementCheck},
		// Dashboard GoalsController (/v1/goals).
		goals.Feature{ScheduleAchievementCheck: scheduleAchievementCheck},
		// WealthAutomationController rebalancing-policy routes.
		automation.Feature{},
		// Community boards (BoardsController).
		boards.Feature{},
		// Social graph, discovery and gamification (SocialController,
		// GamificationController).
		social.Feature{},
		// Achievements and the friends' activity feed; installs the
		// achievementhooks evaluator.
		achievements.Feature{HooksContext: ctx},
		// User-published articles; behind ARTICLES_ENABLED.
		articles.Feature{},
		// Pilot follows (PILOTS_ENABLED, checked per request).
		pilots.Feature{},
		// FinancingController (/v1/financing/*).
		financing.Feature{},
		// NewsController (/v1/news/*) and FinnhubWebhookController.
		news.Feature{},
		// DashboardController (dashboard, insights, why-moved).
		dashboard.Feature{},
		// /v1/net-worth (404 while FX valuation is disabled).
		networth.Feature{},
		// CryptoController (/v1/crypto/*, incl. the markets view).
		crypto.Feature{},
		// AI assistant, memos, action catalog, AI chat/insights/view
		// summaries.
		assistant.Feature{Sources: assistantSources},
		// Terminal position sizing and its AI suggestions
		// (TerminalPositionsController, TerminalPositionsAIController).
		terminalpositions.Feature{},
		// /v1/admin moderation (CommunityAdminController,
		// SocialModerationController).
		admin.Feature{},
		// UserProfileService.delete (DELETE /v1/users, /v1/users/:id).
		accountdeletion.Feature{},
		// DataExportController, ExportFileController (/v1/api/v3/export).
		dataexport.Feature{ProcessCtx: ctx},
		// PortfolioShareController's public route.
		sharing.Feature{},
		// /docs, /openapi.yaml, /metrics, /internal/metrics.
		ops.Feature{},
		// InsightsController (/v1/insights/*): Hermes insights and retail
		// sentiment.
		insights.Feature{},
		// Groups (GroupsController, GroupMessagesController) and the
		// realtime stream; behind SOCIAL_ENABLED and GROUPS_ENABLED, read
		// per request.
		groups.Feature{ProcessCtx: ctx},
		// DigestController: /v1/digests and /v1/digest-preferences behind
		// DIGEST_ENABLED (read once at boot); /v1/digest/unsubscribe always.
		digest.Feature{},
		// RecapController (/v1/recaps); 404 unless RECAP_ENABLED=true.
		recaps.Feature{ScheduleAchievementCheck: scheduleAchievementCheck},
		// TerminalPositionsController's /v1/autobuys routes.
		autobuys.Feature{},
		// PlanningController (/v1/planning).
		planning.Feature{},
		// BankController, the hosted-link callbacks and the Plaid webhook.
		banking.Feature{},
		// MessagingController (/v1/integrations/telegram).
		integrations.Feature{},
		// BrokerController and the IBKR OAuth callback.
		brokers.Feature{},
	}
}

// budgetDrift is the budgeting engine's BudgetDriftEvaluator, which
// ExpensesService and the bulk importers call after writes. A config error
// disables drift evaluation (it is best effort in Vapor too).
func budgetDrift(d *server.Deps) expenses.DriftEvaluator {
	e, err := budgeting.NewEngine(d)
	if err != nil || e.Evaluator == nil {
		d.Logger.Error("budget drift evaluator unavailable", "error", err)
		return nil
	}
	return e.Evaluator
}

// marketSearch adapts the market data service to assets.SymbolSearch; the
// result types share fields and tags.
type marketSearch struct{ svc *marketdata.Service }

func (m marketSearch) Search(ctx context.Context, q string) ([]assets.SearchResult, error) {
	rs, err := m.svc.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]assets.SearchResult, len(rs))
	for i, r := range rs {
		out[i] = assets.SearchResult(r)
	}
	return out, nil
}

// scheduleAchievementCheck is req.scheduleAchievementCheck(for:).
func scheduleAchievementCheck(userID uuid.UUID) { achievementhooks.Schedule(userID) }

// Job is a background loop: one Vapor LifecycleHandler.
type Job interface {
	Name() string
	// Run blocks until ctx is canceled.
	Run(ctx context.Context, d *server.Deps)
}

// AllJobs returns every ported background job.
func AllJobs() []Job {
	return []Job{
		identity.CleanupJob{},
		billing.TrialExpirationJob{},
		market.HistoryIngestionJob{},
		cadence.ZonesJob{},
		reporting.WorkerJob{},
		reporting.RetentionJob{},
		expenseimport.RetentionJob{},
		portfolio.SnapshotJob{},
		fxrates.ECBJob{},
		achievements.SweepJob{},
		pilots.IngestionJob{},
		pilots.MirrorJob{},
		watchlist.TargetAlertJob{},
		watchlist.EarningsReminderJob{},
		// Tax: report queue, report expiry, daily projections.
		tax.ReportGenerationJob{},
		tax.ReportCleanupJob{},
		tax.ProjectionJob{},
		news.IngestionJob{},
		news.NotificationJob{},
		// MacroRefreshJob.
		macro.RefreshJob{},
		// Crypto markets snapshot (CoinGecko + FMP YTD bases).
		crypto.RefreshJob{},
		// AI assistant: thread/tip/proposal retention, daily tips, standing
		// tasks (the last needs every read-tool source; see assistantSources).
		assistant.RetentionJob{},
		assistant.DailyTipJob{},
		assistant.WatchJob{Sources: assistantSources},
		// TelegramPoller (development only: never with a webhook secret, never
		// in production) and TelegramCommandMenu (setMyCommands once at boot).
		assistant.TelegramPollerJob{Sources: assistantSources},
		assistant.TelegramCommandMenuJob{},
		// DataExportCleanupJob.
		dataexport.CleanupJob{},
		// Insights: Hermes pull, daily sentiment roll-up, retention.
		insights.HermesSyncJob{},
		insights.SentimentAggregationJob{},
		insights.SentimentRetentionJob{},
		// WeeklyDigestJob (lock weekly_digest_job); runs only with
		// DIGEST_ENABLED on, and Vapor's copy is off once Vapor has
		// DIGEST_ENABLED=false.
		digest.Job{},
		// Planning: rebalancing drift alerts.
		rebalancing.AlertJob{},
		// WealthAutomationDailyJob (lease 'wealth-automation-daily'; Vapor has no
		// flag to turn its copy off, see automation/dailyjob.go).
		automation.DailyJob{},
		// Scenario planning: run queue (claim + lease, no JobLock) and
		// retention; both no-ops unless SCENARIO_PLANNING_ENABLED.
		scenarios.RunWorkerJob{},
		scenarios.RetentionJob{},
		// GoalPlanningDailyJob (Vapor: GOAL_EVALUATOR_ENABLED=false).
		goalplanning.DailyJob{},
		// DailyBoardPostJob (also needs DAILY_BOARD_POST_ENABLED, as in Vapor).
		boards.DailyPostJob{},
		// MarketBriefJob (also needs MARKET_BRIEF_ENABLED, as in Vapor).
		marketbrief.Job{},
		// Daily market mood score and its alerts (also needs MARKET_MOOD_ENABLED).
		marketmood.Job{},
		// Public comparisons: fresh figures after each trading day.
		marketshare.RefreshJob{},
		// Bank reconcile sync (bank_sync_job).
		banking.SyncJob{},
		// IBKR daily sync (ibkr_sync_job).
		brokers.IBKRSyncJob{},
	}
}

// assistantSources wires the other domains' services the AI surfaces read
// (assistant.Sources): Vapor's app.insightsService, dashboardService,
// macroService, cryptoService and marketNewsArchiveService. Tax is filled by
// the assistant itself (tax.SharedDashboard).
func assistantSources(d *server.Deps) (assistant.Sources, error) {
	var src assistant.Sources
	ins, err := insights.SharedService(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	src.InsightsSummary = func(ctx context.Context, days int) (any, error) {
		return ins.Summary(ctx, days)
	}

	// dashboardService.dashboard / .insights.
	dash, err := dashboard.SharedService(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	src.Dashboard = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return dash.Dashboard(ctx, userID)
	}
	src.DashboardInsights = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return dash.Insights(ctx, userID)
	}

	// macroService.currentInflation / .economy / .policyWatch. The assistant
	// passes MacroCountry's raw value, already validated.
	mac, err := macro.SharedService(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	country := func(raw string) macro.Country {
		if c, ok := macro.ParseCountry(&raw); ok {
			return c
		}
		return macro.US
	}
	src.Inflation = func(ctx context.Context, c string) (any, error) {
		return mac.CurrentInflation(ctx, country(c))
	}
	src.Economy = func(ctx context.Context, c string) (any, error) {
		return mac.Economy(ctx, country(c))
	}
	src.PolicyWatch = func(ctx context.Context, c string) (any, error) {
		return mac.PolicyWatch(ctx, country(c))
	}

	// cryptoService.listPortfolio / .batchQuotes(short: true).
	cp, err := crypto.SharedProvider(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	store := crypto.PortfolioStore{Q: cryptodb.New(d.DB)}
	src.CryptoPortfolio = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return store.List(ctx, userID)
	}
	src.CryptoQuotesShort = func(ctx context.Context) (any, error) {
		return cp.BatchQuotes(ctx, true)
	}

	// thesisWatchService.feed(scope: .forYou), for the Telegram /news command.
	thesis, err := news.SharedService(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	src.ThesisFeed = func(ctx context.Context, userID uuid.UUID, limit int) (any, error) {
		return thesis.ThesisFeed(ctx, userID, news.ScopeForYou, nil, limit, nil)
	}

	// marketNewsArchiveService.news(symbol:limit:).
	archive, err := market.SharedNewsArchive(d)
	if err != nil {
		return assistant.Sources{}, err
	}
	src.StockNews = func(ctx context.Context, symbol string, limit int) (any, error) {
		return archive.News(ctx, symbol, &limit)
	}
	wireQuickAssistantSources(d, &src)
	return src, nil
}

// wireQuickAssistantSources fills the read sources added for the quick
// assistant. These are optional by design: a source that cannot be built is
// logged and left nil, so the tool reports itself unavailable and the API still
// boots with AI chat working.
func wireQuickAssistantSources(d *server.Deps, src *assistant.Sources) {
	if held, err := stocks.NewActions(d); err != nil {
		d.Logger.Error("assistant_source_unavailable", "source", "holdings", "error", err)
	} else {
		src.Holdings = func(ctx context.Context, userID uuid.UUID, portfolioID *string, limit int) (any, error) {
			return held.ListHoldings(ctx, userID, portfolioID, limit)
		}
	}

	reader := portfoliomgmt.NewReader(d)
	src.Portfolios = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return reader.List(ctx, userID)
	}

	if read, err := (marketbrief.Feature{}).LatestReader(d); err != nil {
		d.Logger.Error("assistant_source_unavailable", "source", "market_brief", "error", err)
	} else {
		src.MarketBrief = func(ctx context.Context, language string) (any, error) {
			return read(ctx, language)
		}
	}

	if calendar, err := earnings.CalendarFromEnv(&http.Client{Timeout: 30 * time.Second}); err != nil {
		d.Logger.Error("assistant_source_unavailable", "source", "earnings", "error", err)
	} else {
		src.Earnings = calendar.Fetch
	}
	src.ExtendedReads = extendedAssistantReads(d)

	if svc, err := market.SharedService(d); err != nil {
		d.Logger.Error("assistant_source_unavailable", "source", "chart_data", "error", err)
	} else {
		gate := entitlements.NamedGate{Service: entitlements.NewFromEnv(d.DB)}
		src.ChartData = withChartFailureLog(d.Logger, newChartDataSource(gate, func(ctx context.Context, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
			return market.BuildChartPartial(ctx, svc, q)
		}))
	}

	if store, err := insights.SharedSentimentQueries(d); err != nil {
		d.Logger.Error("assistant_source_unavailable", "source", "sentiment", "error", err)
	} else {
		src.SymbolSentiment, src.TrendingSentiment = newSentimentSources(store)
	}
}

// sentimentStore is the stored-sentiment read path the Q sentiment tools use
// (insights.SentimentQueries).
type sentimentStore interface {
	Batch(ctx context.Context, symbols []string, includeThemes bool) (insights.SymbolSentimentBatchResponse, error)
	History(ctx context.Context, symbol string, limit int) ([]insights.SymbolSentimentResponse, error)
	Trending(ctx context.Context, limit int) (insights.TrendingResponse, error)
}

// errSentimentSymbol rejects a symbol the tool should already have refused.
var errSentimentSymbol = errors.New("invalid sentiment symbol")

// newSentimentSources builds assistant.Sources.SymbolSentiment and
// .TrendingSentiment. History is read only when asked for (Pro) and when the
// symbol has a current daily row; themes are never read.
func newSentimentSources(store sentimentStore) (
	symbol func(ctx context.Context, symbol string, withHistory bool) (assistant.SymbolSentimentResult, error),
	trending func(ctx context.Context) (assistant.TrendingSentimentResult, error),
) {
	symbol = func(ctx context.Context, raw string, withHistory bool) (assistant.SymbolSentimentResult, error) {
		sym, ok := assistant.NormalizeSentimentSymbol(raw)
		if !ok {
			return assistant.SymbolSentimentResult{}, errSentimentSymbol
		}
		batch, err := store.Batch(ctx, []string{sym}, false)
		if err != nil {
			return assistant.SymbolSentimentResult{}, err
		}
		var history []insights.SymbolSentimentResponse
		if _, tracked := batch.Symbols[sym]; tracked && withHistory {
			if history, err = store.History(ctx, sym, assistant.SentimentHistoryLimit); err != nil {
				return assistant.SymbolSentimentResult{}, err
			}
		}
		return assistant.ProjectSymbolSentiment(sym, batch, history), nil
	}
	trending = func(ctx context.Context) (assistant.TrendingSentimentResult, error) {
		t, err := store.Trending(ctx, assistant.TrendingSentimentLimit)
		if err != nil {
			return assistant.TrendingSentimentResult{}, err
		}
		return assistant.ProjectTrendingSentiment(t), nil
	}
	return symbol, trending
}

// chartDataFunc is assistant.Sources.ChartData.
type chartDataFunc = func(ctx context.Context, userID uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error)

// chartFailureWorthLogging is true for a ChartData failure the model only
// sees as a fixed string: a provider error or a gate lookup error. A
// validation error, missing symbols, an upgrade denial and a canceled turn
// are expected and reach the model or the client as they are.
func chartFailureWorthLogging(ctx context.Context, err error, missing []market.MissingSymbol) bool {
	if err == nil || len(missing) > 0 || ctx.Err() != nil {
		return false
	}
	var upgrade *entitlements.UpgradeRequiredError
	return !errors.Is(err, market.ErrChartQueryInvalid) && !errors.As(err, &upgrade)
}

// secretQueryParam matches a credential in a URL query. marketdata already
// strips the query from transport errors; this catches any URL that still
// reaches a log through another path.
var secretQueryParam = regexp.MustCompile(`(?i)\b(apikey|api_key|token|access_token|key)=[^&\s"']*`)

func redactSecrets(s string) string {
	return secretQueryParam.ReplaceAllString(s, "${1}=REDACTED")
}

// withChartFailureLog logs the failures chartFailureWorthLogging picks, with
// any key in the text redacted, and passes every result through unchanged.
func withChartFailureLog(log *slog.Logger, data chartDataFunc) chartDataFunc {
	return func(ctx context.Context, userID uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		resp, missing, err := data(ctx, userID, q)
		if chartFailureWorthLogging(ctx, err, missing) {
			log.Warn("assistant_chart_build_failed", "error", redactSecrets(err.Error()))
		}
		return resp, missing, err
	}
}

// chartPremiumGate is the premium check build_chart's data passes first.
type chartPremiumGate interface {
	RequirePremium(ctx context.Context, feature string, userID uuid.UUID) error
}

// newChartDataSource is assistant.Sources.ChartData: the market-fundamentals
// premium gate, the same one the chart-builder route uses, then build. A
// denial returns the gate's error and never builds.
func newChartDataSource(
	gate chartPremiumGate,
	build func(ctx context.Context, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error),
) func(ctx context.Context, userID uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
	return func(ctx context.Context, userID uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
		if err := gate.RequirePremium(ctx, market.PremiumMarketFundamentals, userID); err != nil {
			return market.ChartBuilderResponse{}, nil, err
		}
		return build(ctx, q)
	}
}

// extendedAssistantReads builds the readers behind the extended tools. A feature
// that is off, or fails to build, gets no entry: its tool reports itself
// unavailable.
func extendedAssistantReads(d *server.Deps) map[string]assistant.ExtendedRead {
	const maxRows = 30
	reads := map[string]assistant.ExtendedRead{}
	unavailable := func(source string, err error) {
		d.Logger.Error("assistant_source_unavailable", "source", source, "error", err)
	}

	if goalplanning.RoutesEnabled() {
		if reader, err := (goalplanning.Feature{}).Reader(d); err != nil {
			unavailable("goals", err)
		} else {
			reads["get_financial_goals"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
				return reader.Overview(ctx, userID)
			}
		}
	}

	retirementPlans := retirement.NewReader(d)
	reads["get_retirement_projection"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return retirementPlans.Plans(ctx, userID)
	}

	if reader, err := (planning.Feature{}).Reader(d); err != nil {
		unavailable("planning", err)
	} else {
		reads["get_planning_summary"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
			return reader.Summary(ctx, userID)
		}
	}

	settings, err := config.Load[rebalancing.Settings]()
	switch {
	case err != nil:
		unavailable("rebalancing", err)
	case config.Bool(settings.Enabled, true):
		if md, err := rebalancing.SharedMarket(d); err != nil {
			unavailable("rebalancing", err)
		} else {
			svc := rebalancing.NewService(d, md)
			reads["get_rebalancing_status"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
				dashboard, err := svc.Dashboard(ctx, userID)
				if err != nil {
					return nil, err
				}
				alerts, err := svc.Alerts(ctx, userID)
				if err != nil {
					return nil, err
				}
				return map[string]any{"dashboard": dashboard, "alerts": alerts}, nil
			}
		}
	}

	targets := watchlist.NewActions(d)
	reads["list_price_targets"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return targets.ListTargets(ctx, userID, maxRows)
	}

	notes := research.NewReader(d)
	reads["list_research_notes"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return notes.Recent(ctx, userID, maxRows)
	}

	recapList := recaps.NewReader(d)
	reads["get_latest_recap"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
		return recapList.List(ctx, userID, time.Now())
	}

	if achievementhooks.Enabled() {
		if svc, err := achievements.NewService(d); err != nil {
			unavailable("achievements", err)
		} else {
			reads["list_achievements"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
				return svc.Digest(ctx, userID, achievements.LanguageFrom(""), time.Now())
			}
		}
	}

	if groups.Enabled() {
		memberships := groups.NewReader(d)
		reads["list_groups"] = func(ctx context.Context, userID uuid.UUID) (any, error) {
			return memberships.Memberships(ctx, userID)
		}
	}
	return reads
}

// Jobs tracks running jobs for shutdown.
type Jobs struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]struct{}
}

// Wait blocks until every job returned or ctx ends, logging the jobs still
// inside Run in that case.
func (j *Jobs) Wait(ctx context.Context, logger *slog.Logger) {
	done := make(chan struct{})
	go func() { j.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		j.mu.Lock()
		names := slices.Sorted(maps.Keys(j.running))
		j.mu.Unlock()
		logger.Warn("jobs shutdown timed out; still running", "jobs", names)
	}
}

// StartJobs starts the jobs named in V2_JOBS (comma-separated, or "all").
//
// The default is none, so a process started without V2_JOBS (a local run, a
// one-off command) sends no pushes or emails. Production and staging set
// "all". The opt-in dates from the migration, when Vapor ran its own copies
// of these loops and a job in both processes would have sent everything twice.
func StartJobs(ctx context.Context, d *server.Deps) *Jobs {
	enabled := jobsEnabled()
	j := &Jobs{running: map[string]struct{}{}}
	for _, job := range AllJobs() {
		if !enabled(job.Name()) {
			continue
		}
		d.Logger.Info("job starting", "job", job.Name())
		name := job.Name()
		j.mu.Lock()
		j.running[name] = struct{}{}
		j.mu.Unlock()
		j.wg.Go(func() {
			defer func() {
				j.mu.Lock()
				delete(j.running, name)
				j.mu.Unlock()
			}()
			job.Run(ctx, d)
		})
	}
	return j
}

// QueueJobs returns the River jobs that V2_JOBS names, for queue.Start. There
// are none yet.
func QueueJobs(_ *server.Deps) []queue.Job {
	return enabledQueueJobs([]queue.Job{})
}

func enabledQueueJobs(jobs []queue.Job) []queue.Job {
	enabled := jobsEnabled()
	return slices.DeleteFunc(jobs, func(job queue.Job) bool { return !enabled(job.Name()) })
}

// jobsEnabled reads V2_JOBS and returns whether it names a job.
func jobsEnabled() func(name string) bool {
	names := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("V2_JOBS"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names[n] = true
		}
	}
	return func(name string) bool { return names["all"] || names[name] }
}
