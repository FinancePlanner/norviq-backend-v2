package assistant

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/ai"
	"norviq-api/internal/platform/entitlements"

	"github.com/google/uuid"
)

const buildChartToolName = "build_chart"

// curatedChartMetrics are the chart-builder keys the model may ask for: a
// small subset of the ~220-key catalog, to keep every Q request short.
// returnOnEquity and returnOnAssets were candidates but are not catalog keys.
var curatedChartMetrics = []string{
	// Income statement.
	"revenue", "costOfRevenue", "grossProfit", "operatingIncome", "netIncome", "ebitda", "eps", "epsDiluted",
	"researchAndDevelopmentExpenses", "sellingGeneralAndAdministrativeExpenses", "sellingAndMarketingExpenses",
	"operatingExpenses", "interestExpense", "weightedAverageShsOutDil",
	// Balance sheet.
	"totalAssets", "totalLiabilities", "totalDebt", "netDebt", "cashAndCashEquivalents", "totalStockholdersEquity",
	// Cash flow.
	"operatingCashFlow", "capitalExpenditure", "freeCashFlow", "stockBasedCompensation",
	// Ratios.
	"grossProfitMargin", "operatingProfitMargin", "netProfitMargin", "currentRatio", "debtToEquityRatio",
	"priceToEarningsRatio",
	// Growth.
	"revenueGrowth", "epsgrowth",
}

var curatedChartMetricSet = func() map[string]bool {
	m := make(map[string]bool, len(curatedChartMetrics))
	for _, k := range curatedChartMetrics {
		m[k] = true
	}
	return m
}()

// chartTickerShape is what a normalised symbol must look like: a ticker,
// class share (BRK.B, BRK-B, BRK^A) or FX-style suffix (EURUSD=X). Anything
// else is model text, and would reach FMP, the footnote and the stored chart.
var chartTickerShape = regexp.MustCompile(`^[A-Z0-9][A-Z0-9.\-^=]{0,11}$`)

var (
	chartKinds   = []string{"line", "area", "bar"}
	chartPeriods = []string{"annual", "quarterly"}
)

const (
	chartMaxPanels       = 4
	chartMaxSymbols      = 4
	chartMaxYears        = 10
	chartTitleRunes      = 80
	chartSubtitleRunes   = 120
	chartPanelTitleRunes = 60
)

// Fixed tool results. Neither carries an error's text: a wrapped provider
// error can hold a URL or a key.
const (
	chartUnavailablePayload = `{"error":"Chart data is temporarily unavailable. Answer in text without a chart, and do not invent numbers."}`
	chartNeedsProPayload    = `{"error":"Charts need Norviq Pro. Answer in text without a chart, and do not invent numbers."}`
	chartNoDataMessage      = "No chart data is available for the requested symbols and metrics. Say so, and do not invent numbers."
	chartAttachedNote       = "The chart is shown under your reply. Your reply must stand alone without it; quote only numbers from this result."
)

// buildChartToolDefinition is the build_chart tool. The turn offers it only
// to users entitled to market fundamentals.
func buildChartToolDefinition() ai.Tool {
	maxPanels, maxSymbols := chartMaxPanels, chartMaxSymbols
	return readTool(buildChartToolName,
		"Attach a chart of company fundamentals to your answer: 1 to 4 panels, one metric each, for at most 4 companies "+
			"across the whole chart. Use it only when the user asks for a chart or asks how a figure trended over time. "+
			"The server fills in every number and the chart is shown under your reply. Your text answer must stand alone, "+
			"since some readers only see the text, and must never state a number that is not in this tool's result. "+
			"ETFs and many European tickers may be unavailable; the result says which were left out.",
		map[string]ai.Parameter{
			"title":    param("string", "Chart title, at most 80 characters."),
			"subtitle": param("string", "Optional subtitle, at most 120 characters."),
			"period":   enumParam("Annual or quarterly reports.", chartPeriods),
			"years":    param("integer", "Years of history, from 1 to 10."),
			"panels": {
				Type:        "array",
				Description: ai.Str("The panels, at most 4."),
				MaxItems:    &maxPanels,
				Items: ai.JSONSchema{
					Properties: map[string]ai.Parameter{
						"title":  param("string", "Panel title, at most 60 characters. Without one, the metric name is shown."),
						"kind":   enumParam("Chart style.", chartKinds),
						"metric": enumParam("The metric to plot.", curatedChartMetrics),
						"symbols": {
							Type:        "array",
							Description: ai.Str("Tickers, for example AAPL. At most 4 distinct across the whole chart."),
							MaxItems:    &maxSymbols,
							Items:       param("string"),
						},
					},
					Required: []string{"title", "kind", "metric", "symbols"},
				},
			},
		},
		"title", "period", "years", "panels")
}

// chartSpec is build_chart's arguments, validated and normalised.
type chartSpec struct {
	title    string
	subtitle *string
	period   string
	years    int
	panels   []chartPanelSpec
	// manySymbols is whether the panels together ask for more than one
	// company, whatever is left of them later.
	manySymbols bool
}

type chartPanelSpec struct {
	title   string
	kind    string
	metric  string
	symbols []string
}

// name is how a footnote or the tool result refers to the panel.
func (p chartPanelSpec) name() string {
	if p.title != "" {
		return p.title
	}
	return p.metric
}

// parseChartArgs validates the model's arguments. The schema's enums and
// limits are hints a model can ignore, so each is checked again here. A
// non-empty message is the reason to reject, in words the model can act on.
func parseChartArgs(args actionArgs) (chartSpec, string) {
	var spec chartSpec
	title, ok := args.trimmedString("title")
	if !ok {
		return spec, "title is required"
	}
	if utf8.RuneCountInString(title) > chartTitleRunes {
		return spec, fmt.Sprintf("title must be at most %d characters", chartTitleRunes)
	}
	spec.title = title
	if sub, ok := args.trimmedString("subtitle"); ok {
		if utf8.RuneCountInString(sub) > chartSubtitleRunes {
			return spec, fmt.Sprintf("subtitle must be at most %d characters", chartSubtitleRunes)
		}
		spec.subtitle = &sub
	}
	period, _ := args.trimmedString("period")
	spec.period = strings.ToLower(period)
	if spec.period != "annual" && spec.period != "quarterly" {
		return spec, "period must be annual or quarterly"
	}
	years, ok := args.readInt("years")
	if !ok || years < 1 || years > chartMaxYears {
		return spec, fmt.Sprintf("years must be between 1 and %d", chartMaxYears)
	}
	spec.years = years

	raw, _ := args["panels"].([]any)
	if len(raw) == 0 || len(raw) > chartMaxPanels {
		return spec, fmt.Sprintf("panels must list 1 to %d panels", chartMaxPanels)
	}
	distinct := map[string]bool{}
	for i, item := range raw {
		obj, ok := item.(map[string]any)
		if !ok {
			return spec, fmt.Sprintf("panel %d must be an object", i+1)
		}
		p, msg := parseChartPanel(actionArgs(obj), i+1)
		if msg != "" {
			return spec, msg
		}
		for _, s := range p.symbols {
			distinct[s] = true
		}
		spec.panels = append(spec.panels, p)
	}
	if len(distinct) > chartMaxSymbols {
		return spec, fmt.Sprintf("a chart can show at most %d distinct symbols across all panels; this one asks for %d", chartMaxSymbols, len(distinct))
	}
	spec.manySymbols = len(distinct) > 1
	return spec, ""
}

func parseChartPanel(a actionArgs, n int) (chartPanelSpec, string) {
	var p chartPanelSpec
	if t, ok := a.trimmedString("title"); ok {
		if utf8.RuneCountInString(t) > chartPanelTitleRunes {
			return p, fmt.Sprintf("panel %d: title must be at most %d characters", n, chartPanelTitleRunes)
		}
		p.title = t
	}
	kind, _ := a.trimmedString("kind")
	p.kind = strings.ToLower(kind)
	if p.kind != "line" && p.kind != "area" && p.kind != "bar" {
		return p, fmt.Sprintf("panel %d: kind must be line, area or bar", n)
	}
	p.metric, _ = a.trimmedString("metric")
	if !curatedChartMetricSet[p.metric] {
		return p, fmt.Sprintf("panel %d: metric must be one of the metrics the tool lists", n)
	}
	list, ok := a["symbols"].([]any)
	if !ok {
		return p, fmt.Sprintf("panel %d: symbols must be a list of tickers", n)
	}
	seen := map[string]bool{}
	for _, v := range list {
		s, _ := v.(string)
		sym := market.NormalizeChartSymbol(s)
		if sym == "" || seen[sym] {
			continue
		}
		if !chartTickerShape.MatchString(sym) {
			return p, fmt.Sprintf("panel %d: each symbol must be a ticker of up to 12 letters, digits, dots or dashes, for example AAPL or BRK.B", n)
		}
		seen[sym] = true
		p.symbols = append(p.symbols, sym)
	}
	if len(p.symbols) == 0 {
		return p, fmt.Sprintf("panel %d: symbols must list at least one ticker", n)
	}
	return p, ""
}

// chartPoint is one value and the period it belongs to.
type chartPoint struct {
	Period string  `json:"period"`
	Value  float64 `json:"value"`
}

type chartSeriesSummary struct {
	Symbol string      `json:"symbol"`
	First  *chartPoint `json:"first,omitempty"`
	Latest *chartPoint `json:"latest,omitempty"`
	// Cagr is the server's, from the chart builder; never computed here.
	Cagr *float64 `json:"cagr,omitempty"`
}

type chartPanelSummary struct {
	Title    string               `json:"title"`
	Metric   string               `json:"metric"`
	Format   string               `json:"format"`
	Currency *string              `json:"currency,omitempty"`
	Periods  string               `json:"periods"`
	Series   []chartSeriesSummary `json:"series"`
}

type chartDroppedPanel struct {
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

// chartResult is what the model reads back: enough to write a text answer
// that stands alone, without the value arrays.
type chartResult struct {
	Status         string              `json:"status"`
	Note           string              `json:"note"`
	Title          string              `json:"title"`
	PeriodLabel    string              `json:"periodLabel"`
	Panels         []chartPanelSummary `json:"panels"`
	DroppedPanels  []chartDroppedPanel `json:"droppedPanels,omitempty"`
	MissingSymbols []chartNote         `json:"missingSymbols,omitempty"`
	Footnote       *string             `json:"footnote,omitempty"`
}

type chartNoData struct {
	Error          string              `json:"error"`
	DroppedPanels  []chartDroppedPanel `json:"droppedPanels,omitempty"`
	MissingSymbols []chartNote         `json:"missingSymbols"`
}

func summarizePanel(spec chartPanelSpec, panel AssistantChartPanel, resp market.ChartBuilderResponse) chartPanelSummary {
	growth := map[string]*market.ChartBuilderGrowthStats{}
	for _, s := range resp.Series {
		if s.MetricKey == spec.metric {
			growth[s.Symbol] = s.Growth
		}
	}
	out := chartPanelSummary{
		Title: panel.Title, Metric: spec.metric, Format: panel.Format, Currency: panel.Currency,
		Periods: periodRange(panel.Periods),
	}
	for _, s := range panel.Series {
		sum := chartSeriesSummary{Symbol: s.Symbol}
		if v, i := firstValue(s.Values); i >= 0 {
			sum.First = &chartPoint{Period: periodAt(panel.Periods, i), Value: v}
		}
		if v, i := lastValue(s.Values); i >= 0 {
			sum.Latest = &chartPoint{Period: periodAt(panel.Periods, i), Value: v}
		}
		if g := growth[s.Symbol]; g != nil && g.Cagr != nil && isFinite(*g.Cagr) {
			sum.Cagr = g.Cagr
		}
		out.Series = append(out.Series, sum)
	}
	return out
}

func isUpgradeRequired(err error) bool {
	var up *entitlements.UpgradeRequiredError
	return errors.As(err, &up)
}

// buildChart runs build_chart: one ChartData call per panel, then the chart
// goes into slot and a summary goes back to the model. The slot is written
// only when the call succeeds, so a failed later call keeps an earlier chart.
func (r *readTools) buildChart(ctx context.Context, args actionArgs, userID uuid.UUID, slot *chartSlot) (string, error) {
	if r.src.ChartData == nil {
		return "", errSourceUnwired
	}
	spec, msg := parseChartArgs(args)
	if msg != "" {
		return errorPayload(msg), nil
	}

	var (
		panels    []AssistantChartPanel
		summaries []chartPanelSummary
		dropped   []chartDroppedPanel
		missing   []chartNote // per panel; qualified or merged below
		currency  []string
	)
	for _, ps := range spec.panels {
		resp, gone, err := r.src.ChartData(ctx, userID, market.ChartQuery{
			Symbols: ps.symbols, MetricKeys: []string{ps.metric}, Period: spec.period, Years: spec.years,
		})
		for _, m := range gone {
			missing = append(missing, chartNote{Symbol: m.Symbol, Reason: m.Reason, Panel: ps.name()})
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			switch {
			case errors.Is(err, market.ErrChartQueryInvalid):
				return errorPayload(err.Error()), nil
			case len(gone) > 0:
				dropped = append(dropped, chartDroppedPanel{Title: ps.name(), Reason: "no data for any of its symbols"})
				continue
			case isUpgradeRequired(err):
				return chartNeedsProPayload, nil
			default:
				return chartUnavailablePayload, nil
			}
		}
		ap := assemblePanel(ps, resp, spec.manySymbols)
		for _, s := range ap.noData {
			missing = append(missing, chartNote{Symbol: s.Symbol, Reason: "no_data", Metric: s.Label})
		}
		if len(ap.panel.Series) == 0 {
			dropped = append(dropped, chartDroppedPanel{Title: ps.name(), Reason: "no reported values for any of its symbols"})
			continue
		}
		if len(ap.mixedCurrencies) > 0 {
			currency = append(currency, ap.panel.Title+": each company in its reporting currency ("+strings.Join(ap.mixedCurrencies, ", ")+")")
		}
		panels = append(panels, ap.panel)
		summaries = append(summaries, summarizePanel(ps, ap.panel, resp))
	}

	notes := mergeChartNotes(missing, panels)
	if len(panels) == 0 {
		return encodeSwift(chartNoData{Error: chartNoDataMessage, DroppedPanels: dropped, MissingSymbols: notes})
	}
	footnotes := make([]string, 0, len(notes)+len(currency))
	for _, n := range notes {
		footnotes = append(footnotes, n.text())
	}
	footnotes = append(footnotes, currency...)
	chart := newAssistantChart(spec, panels, footnotes)
	return attachChart(slot, chart, chartResult{
		Status: "chart_attached", Note: chartAttachedNote, Title: chart.Title, PeriodLabel: chart.PeriodLabel,
		Panels: summaries, DroppedPanels: dropped, MissingSymbols: notes, Footnote: chart.Footnote,
	})
}

// attachChart encodes the tool result, then writes the slot: a call that
// returns an error never replaces an earlier chart.
func attachChart(slot *chartSlot, chart *AssistantChart, result chartResult) (string, error) {
	out, err := encodeSwift(result)
	if err != nil {
		return "", err
	}
	if slot != nil {
		slot.chart = chart
	}
	return out, nil
}

// mergeChartNotes dedupes the per-panel notes. A symbol missing from a panel
// but shown in another one names the panel; a symbol absent from the whole
// chart is reported once.
func mergeChartNotes(raw []chartNote, panels []AssistantChartPanel) []chartNote {
	shown := map[string]bool{}
	for _, p := range panels {
		for _, s := range p.Series {
			shown[s.Symbol] = true
		}
	}
	var notes chartNotes
	for _, n := range raw {
		if n.Metric != "" || !shown[n.Symbol] {
			n.Panel = ""
		}
		notes.add(n)
	}
	return notes.list
}
