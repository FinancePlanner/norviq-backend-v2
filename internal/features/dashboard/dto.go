package dashboard

import "norviq-api/internal/features/portfolio"

// Response is StockPlanShared.DashboardResponse.
type Response struct {
	TotalValue         float64         `json:"totalValue"`
	DailyChange        float64         `json:"dailyChange"`
	DailyChangePercent float64         `json:"dailyChangePercent"`
	TopPerformers      []PerformerDTO  `json:"topPerformers"`
	BottomPerformers   []PerformerDTO  `json:"bottomPerformers"`
	SectorAllocation   []AllocationDTO `json:"sectorAllocation"`
	// While FX valuation is enabled: the display currency every amount is
	// in, the conversion provenance, the currencies with no rate and the
	// symbols with no price (their holdings left out; each absent when none)
	// and where the display currency came from, all from the statistics
	// overview's run. FxMissing is the run's alone: the dashboard has no
	// calendar, so the calendar's own misses are not listed. While it is
	// disabled Currency and DisplayCurrencySource are null, the others absent.
	Currency              *string               `json:"currency"`
	Fx                    *portfolio.Provenance `json:"fx,omitempty"`
	FxMissing             []string              `json:"fxMissing,omitempty"`
	Unpriced              []string              `json:"unpriced,omitempty"`
	DisplayCurrencySource *string               `json:"displayCurrencySource"`
}

// PerformerDTO is StockPlanShared.DashboardPerformerDTO.
type PerformerDTO struct {
	Symbol        string  `json:"symbol"`
	Change        float64 `json:"change"`
	ChangePercent float64 `json:"changePercent"`
}

// AllocationDTO is StockPlanShared.DashboardAllocationDTO.
type AllocationDTO struct {
	Sector  string  `json:"sector"`
	Value   float64 `json:"value"`
	Percent float64 `json:"percent"`
}

// FinancialHealthStatus is StockPlanShared.FinancialHealthStatus.
type FinancialHealthStatus string

// Statuses.
const (
	AtRisk         FinancialHealthStatus = "atRisk"
	NeedsAttention FinancialHealthStatus = "needsAttention"
	Healthy        FinancialHealthStatus = "healthy"
	Excellent      FinancialHealthStatus = "excellent"
)

// FinancialHealthDTO is StockPlanShared.DashboardFinancialHealthDTO.
type FinancialHealthDTO struct {
	Score    int                   `json:"score"`
	MaxScore int                   `json:"maxScore"`
	Status   FinancialHealthStatus `json:"status"`
}

// InsightsResponse is StockPlanShared.DashboardInsightsResponse.
type InsightsResponse struct {
	SavingsRate     float64            `json:"savingsRate"`
	BudgetStreak    int                `json:"budgetStreak"`
	WatchlistCount  int                `json:"watchlistCount"`
	CashBuffer      float64            `json:"cashBuffer"`
	FinancialHealth FinancialHealthDTO `json:"financialHealth"`
	// While FX valuation is enabled: the display currency CashBuffer is in,
	// the cash currencies left out of it for want of a rate, and the
	// provenance of the rates it was converted at. All absent while it is
	// disabled; FxMissing also when empty.
	Currency  *string               `json:"currency,omitempty"`
	FxMissing []string              `json:"fxMissing,omitempty"`
	Fx        *portfolio.Provenance `json:"fx,omitempty"`
}

// --- GET /v1/dashboard/why-moved (Dashboard/WhyMovedDTOs.swift) ---

// WhyMovedResponse is WhyMovedResponse.
type WhyMovedResponse struct {
	AsOf                   string                   `json:"asOf"`
	PortfolioChangePercent *float64                 `json:"portfolioChangePercent,omitempty"`
	PortfolioChangeValue   *float64                 `json:"portfolioChangeValue,omitempty"`
	Movers                 []WhyMovedMover          `json:"movers"`
	Context                WhyMovedContext          `json:"context"`
	AISummary              *WhyMovedAISummary       `json:"aiSummary,omitempty"`
	SentimentSource        *WhyMovedSentimentSource `json:"sentimentSource,omitempty"`
	// Currency is the display currency portfolioChangeValue and the
	// contributions are in while FX valuation is enabled; null while it is
	// disabled.
	Currency *string `json:"currency"`
}

// WhyMovedSentimentSource is WhyMovedSentimentSource.
type WhyMovedSentimentSource struct {
	PostsAnalyzed  int     `json:"postsAnalyzed"`
	SymbolsCovered int     `json:"symbolsCovered"`
	WindowDays     int     `json:"windowDays"`
	LastPostAt     *string `json:"lastPostAt,omitempty"`
}

// WhyMovedMover is WhyMovedMover.
type WhyMovedMover struct {
	Symbol        string             `json:"symbol"`
	ChangePercent float64            `json:"changePercent"`
	Contribution  *float64           `json:"contribution,omitempty"`
	WeightPercent *float64           `json:"weightPercent,omitempty"`
	Sentiment     *WhyMovedSentiment `json:"sentiment,omitempty"`
}

// WhyMovedSentiment is WhyMovedSentiment.
type WhyMovedSentiment struct {
	Label     string   `json:"label"`
	Score     *float64 `json:"score,omitempty"`
	PostCount int      `json:"postCount"`
}

// WhyMovedContext is WhyMovedContext.
type WhyMovedContext struct {
	Indices []WhyMovedIndex `json:"indices"`
	Topics  []WhyMovedTopic `json:"topics"`
}

// WhyMovedIndex is WhyMovedIndex.
type WhyMovedIndex struct {
	Symbol        string  `json:"symbol"`
	Label         string  `json:"label"`
	ChangePercent float64 `json:"changePercent"`
}

// WhyMovedTopic is WhyMovedTopic.
type WhyMovedTopic struct {
	Topic string `json:"topic"`
	Count int    `json:"count"`
}

// WhyMovedAISummary is WhyMovedAISummary.
type WhyMovedAISummary struct {
	Text        string `json:"text"`
	GeneratedAt string `json:"generatedAt"`
}
