package assistant

import (
	"encoding/json"
	"math"
	"strings"

	"norviq-api/internal/features/market"

	"github.com/google/uuid"
)

// AssistantChart is the chart a Q turn attaches beside its text. Every number
// in it comes from the server's market data, never from the model.
type AssistantChart struct {
	Version     int                   `json:"version"`
	ID          string                `json:"id"`
	Title       string                `json:"title"`
	Subtitle    *string               `json:"subtitle,omitempty"`
	PeriodLabel string                `json:"periodLabel"`
	Source      string                `json:"source"`
	Footnote    *string               `json:"footnote,omitempty"`
	Panels      []AssistantChartPanel `json:"panels"`
}

// AssistantChartPanel is one metric for one or more symbols.
type AssistantChartPanel struct {
	Title    string                  `json:"title"`
	Kind     string                  `json:"kind"`
	Format   string                  `json:"format"`
	Currency *string                 `json:"currency,omitempty"`
	Headline *AssistantChartHeadline `json:"headline,omitempty"`
	Periods  []string                `json:"periods"`
	Series   []AssistantChartSeries  `json:"series"`
}

// AssistantChartHeadline is the big number on a single-series panel.
type AssistantChartHeadline struct {
	Value   float64 `json:"value"`
	Caption string  `json:"caption"`
}

// AssistantChartSeries is one symbol's values, aligned to the panel periods.
type AssistantChartSeries struct {
	Symbol string     `json:"symbol"`
	Label  string     `json:"label"`
	Latest *float64   `json:"latest,omitempty"`
	Values []*float64 `json:"values"`
}

// chartSlot collects the chart of one turn. Only a successful build_chart
// call writes it, so the last successful call wins.
type chartSlot struct{ chart *AssistantChart }

const (
	assistantChartVersion = 1
	assistantChartSource  = "FMP"
)

func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// finiteValues is values with NaN and infinities, which JSON cannot hold, as
// gaps. It copies: the market response may be shared.
func finiteValues(values []*float64) []*float64 {
	out := make([]*float64, len(values))
	for i, v := range values {
		if v != nil && isFinite(*v) {
			out[i] = v
		}
	}
	return out
}

// lastValue is the last non-nil value and its index, or -1.
func lastValue(values []*float64) (float64, int) {
	for i := len(values) - 1; i >= 0; i-- {
		if values[i] != nil {
			return *values[i], i
		}
	}
	return 0, -1
}

// firstValue is the first non-nil value and its index, or -1.
func firstValue(values []*float64) (float64, int) {
	for i, v := range values {
		if v != nil {
			return *v, i
		}
	}
	return 0, -1
}

func periodAt(periods []string, i int) string {
	if i >= 0 && i < len(periods) {
		return periods[i]
	}
	return ""
}

// periodRange is "first – last", or the single label.
func periodRange(periods []string) string {
	switch len(periods) {
	case 0:
		return ""
	case 1:
		return periods[0]
	}
	if periods[0] == periods[len(periods)-1] {
		return periods[0]
	}
	return periods[0] + " – " + periods[len(periods)-1]
}

// chartPeriodLabel is the range the panels share when they share one, and
// otherwise the first panel's: either way, the first panel's range. Each panel
// keeps its own periods.
func chartPeriodLabel(panels []AssistantChartPanel) string {
	if len(panels) == 0 {
		return ""
	}
	return periodRange(panels[0].Periods)
}

// assembledPanel is one panel built from a chart-builder response, plus what
// was left out of it.
type assembledPanel struct {
	panel AssistantChartPanel
	// noData are the series dropped because every value was nil.
	noData []market.ChartBuilderSeries
	// mixedCurrencies is set when the series report in different currencies.
	mixedCurrencies []string
}

// assemblePanel turns one ChartData response into a panel. A value that is not
// finite counts as nil. Series that are all nil are dropped; a panel with no
// series left has none. nameSymbol puts the symbol in the headline caption:
// clients show the headline instead of the legend, so in a chart of several
// companies nothing else on a one-series panel says whose number it is.
func assemblePanel(spec chartPanelSpec, resp market.ChartBuilderResponse, nameSymbol bool) assembledPanel {
	periods := make([]string, len(resp.Periods))
	for i, p := range resp.Periods {
		periods[i] = p.Label
	}
	out := assembledPanel{panel: AssistantChartPanel{Title: spec.title, Kind: spec.kind, Periods: periods, Series: []AssistantChartSeries{}}}
	var kept []market.ChartBuilderSeries
	for _, s := range resp.Series {
		if s.MetricKey != spec.metric {
			continue
		}
		s.Values = finiteValues(s.Values)
		if _, i := lastValue(s.Values); i < 0 {
			out.noData = append(out.noData, s)
			continue
		}
		kept = append(kept, s)
	}
	if len(kept) == 0 {
		return out
	}
	if out.panel.Title == "" {
		out.panel.Title = kept[0].Label
	}
	out.panel.Format = kept[0].Format
	currencies := map[string]bool{}
	for _, s := range kept {
		v, _ := lastValue(s.Values)
		out.panel.Series = append(out.panel.Series, AssistantChartSeries{
			Symbol: s.Symbol, Label: s.Label, Latest: &v, Values: s.Values,
		})
		if s.Currency != nil {
			currencies[*s.Currency] = true
		}
	}
	switch len(currencies) {
	case 0:
	case 1:
		for c := range currencies {
			out.panel.Currency = &c
		}
	default:
		for _, s := range kept {
			if s.Currency != nil {
				out.mixedCurrencies = append(out.mixedCurrencies, s.Symbol+" "+*s.Currency)
			}
		}
	}
	if len(kept) == 1 {
		v, i := lastValue(kept[0].Values)
		caption := kept[0].Label + " · " + periodAt(periods, i)
		if nameSymbol {
			caption = kept[0].Symbol + " · " + caption
		}
		out.panel.Headline = &AssistantChartHeadline{Value: v, Caption: caption}
	}
	return out
}

// chartNote is one footnote entry: a symbol missing from the chart, or from
// one metric of it.
type chartNote struct {
	Symbol string `json:"symbol"`
	Reason string `json:"reason"`
	// Metric is the metric label of a series dropped for having no values.
	Metric string `json:"metric,omitempty"`
	// Panel names the panel a symbol is missing from while another panel
	// shows it.
	Panel string `json:"panel,omitempty"`
}

func (n chartNote) text() string {
	who := n.Symbol
	if n.Panel != "" {
		who += " (" + n.Panel + ")"
	}
	switch {
	case n.Reason == "unavailable":
		return who + ": data unavailable on our plan"
	case n.Metric != "":
		return who + ": no reported " + n.Metric + " for this period"
	default:
		return who + ": no reported data for this period"
	}
}

// chartNotes keeps notes once each, in first-seen order.
type chartNotes struct {
	list []chartNote
	seen map[chartNote]bool
}

func (c *chartNotes) add(n chartNote) {
	if c.seen == nil {
		c.seen = map[chartNote]bool{}
	}
	if c.seen[n] {
		return
	}
	c.seen[n] = true
	c.list = append(c.list, n)
}

// newAssistantChart assembles the chart from the kept panels.
func newAssistantChart(spec chartSpec, panels []AssistantChartPanel, footnotes []string) *AssistantChart {
	c := &AssistantChart{
		Version:     assistantChartVersion,
		ID:          uuid.NewString(),
		Title:       spec.title,
		Subtitle:    spec.subtitle,
		PeriodLabel: chartPeriodLabel(panels),
		Source:      assistantChartSource,
		Panels:      panels,
	}
	if len(footnotes) > 0 {
		f := strings.Join(footnotes, "; ")
		c.Footnote = &f
	}
	return c
}

// sealChart encrypts a chart for ai_messages.chart_encrypted; nil stays NULL.
func (h *handlers) sealChart(chart *AssistantChart) ([]byte, error) {
	if chart == nil {
		return nil, nil
	}
	raw, err := json.Marshal(chart)
	if err != nil {
		return nil, err
	}
	return h.pii.EncryptString(string(raw))
}

// openChart reads a stored chart back. One that cannot be read, is of another
// version or has no panels is left out so the conversation still loads. The log names
// the message and the reason only: a decode error can quote the chart.
func (h *handlers) openChart(messageID uuid.UUID, sealed []byte) *AssistantChart {
	if sealed == nil {
		return nil
	}
	omit := func(reason string) *AssistantChart {
		h.d.Logger.Warn("ai_chart_omitted", "message_id", messageID, "reason", reason)
		return nil
	}
	plain, err := h.pii.DecryptString(sealed)
	if err != nil {
		return omit("decrypt")
	}
	var chart AssistantChart
	if json.Unmarshal([]byte(plain), &chart) != nil {
		return omit("decode")
	}
	if chart.Version != assistantChartVersion {
		return omit("version")
	}
	if len(chart.Panels) == 0 {
		return omit("empty")
	}
	return &chart
}
