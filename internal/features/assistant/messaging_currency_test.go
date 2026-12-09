package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// summaryMessenger answers /finance and /portfolio from fixed dashboard and
// insights bodies, as the dashboard service encodes them.
func summaryMessenger(dashboard, insights map[string]any) *messenger {
	return &messenger{h: &handlers{src: Sources{
		Dashboard:         func(context.Context, uuid.UUID) (any, error) { return dashboard, nil },
		DashboardInsights: func(context.Context, uuid.UUID) (any, error) { return insights, nil },
	}}}
}

func summaryDashboard() map[string]any {
	return map[string]any{
		"totalValue": 12345.6, "dailyChange": -100, "dailyChangePercent": -0.8,
		"topPerformers":    []any{map[string]any{"symbol": "AAPL", "change": 12.5, "changePercent": 1.25}},
		"bottomPerformers": []any{map[string]any{"symbol": "NOVO", "change": -30, "changePercent": -2.5}},
		"sectorAllocation": []any{map[string]any{"sector": "Technology", "value": 9000, "percent": 72.9}},
	}
}

func summaryInsights() map[string]any {
	return map[string]any{
		"savingsRate": 17.25, "budgetStreak": 2, "watchlistCount": 4, "cashBuffer": 1000,
		"financialHealth": map[string]any{"score": 72, "maxScore": 100, "status": "healthy"},
	}
}

const (
	flagOffFinance   = "**Your finances**\n\nPortfolio  **12,345.60**  ▼ -0.80% today\nCash buffer  1,000.00\nSavings rate  17.25%\nHealth  72/100 — healthy\nBudget streak  2 months\n\n_/portfolio, /budget, /expenses for detail._"
	flagOffPortfolio = "**Portfolio**  12,345.60\n▼ -100.00 (-0.80%) today\n\n**Leading**\nAAPL  ▲ 1.25%\n\n**Lagging**\nNOVO  ▼ -2.50%\n\n**Sectors**\nTechnology — 72.90%"
)

func summaryReplies(t *testing.T, m *messenger) (finance, portfolio string) {
	t.Helper()
	var err error
	if finance, err = m.financeReply(t.Context(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	if portfolio, err = m.portfolioReply(t.Context(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	return finance, portfolio
}

// Characterisation: the /finance and /portfolio texts with the flag off, as
// the code before display currency writes them, with no currency key and with
// the dashboard's always-present null currency alike.
func TestTelegramSummaryFlagOffLiteral(t *testing.T) {
	for name, dash := range map[string]map[string]any{
		"no currency key": summaryDashboard(),
		"null currency":   func() map[string]any { d := summaryDashboard(); d["currency"] = nil; return d }(),
	} {
		t.Run(name, func(t *testing.T) {
			finance, portfolio := summaryReplies(t, summaryMessenger(dash, summaryInsights()))
			if finance != flagOffFinance {
				t.Errorf("finance = %q", finance)
			}
			if portfolio != flagOffPortfolio {
				t.Errorf("portfolio = %q", portfolio)
			}
		})
	}
}

// While FX valuation is enabled each printed amount carries the currency of
// the response it comes from: the portfolio total and day change the
// dashboard's display currency, the cash buffer the insights'. Percentages
// carry none. Both replies print only cross-portfolio figures.
func TestTelegramSummaryShowsCurrency(t *testing.T) {
	dash := summaryDashboard()
	dash["currency"] = "EUR"
	ins := summaryInsights()
	ins["currency"] = "EUR"
	finance, portfolio := summaryReplies(t, summaryMessenger(dash, ins))
	wantFinance := "**Your finances**\n\nPortfolio  **12,345.60 EUR**  ▼ -0.80% today\nCash buffer  1,000.00 EUR\nSavings rate  17.25%\nHealth  72/100 — healthy\nBudget streak  2 months\n\n_/portfolio, /budget, /expenses for detail._"
	wantPortfolio := "**Portfolio**  12,345.60 EUR\n▼ -100.00 EUR (-0.80%) today\n\n**Leading**\nAAPL  ▲ 1.25%\n\n**Lagging**\nNOVO  ▼ -2.50%\n\n**Sectors**\nTechnology — 72.90%"
	if finance != wantFinance {
		t.Errorf("finance = %q", finance)
	}
	if portfolio != wantPortfolio {
		t.Errorf("portfolio = %q", portfolio)
	}

	// Each amount its own source's code.
	ins["currency"] = "CHF"
	if finance, _ = summaryReplies(t, summaryMessenger(dash, ins)); !strings.Contains(finance, "**12,345.60 EUR**") || !strings.Contains(finance, "Cash buffer  1,000.00 CHF\n") {
		t.Errorf("per source = %q", finance)
	}
	// Flag off (currency null), the text is unchanged.
	dash["currency"] = nil
	delete(ins, "currency")
	if finance, portfolio = summaryReplies(t, summaryMessenger(dash, ins)); finance != flagOffFinance || portfolio != flagOffPortfolio {
		t.Errorf("flag off = %q / %q", finance, portfolio)
	}
}
