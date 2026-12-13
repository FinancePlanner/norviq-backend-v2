package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/features/market"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/entitlements"

	"github.com/google/uuid"
)

// chartStub stands in for Sources.ChartData. Every symbol has values per
// metric; a symbol in missing is reported as missing instead; err (or
// errFor[metric]) fails the call.
type chartStub struct {
	calls     []market.ChartQuery
	periods   []string
	periodsBy map[string][]string // metric -> period labels, overriding periods
	values    map[string]map[string][]*float64
	currency  map[string]string // symbol -> reporting currency, default USD
	cagr      map[string]*float64
	missing   map[string]string            // symbol -> reason
	missingBy map[string]map[string]string // metric -> symbol -> reason
	err       error
	errFor    map[string]error
}

var stubLabels = map[string]string{
	"revenue":                     "Revenue",
	"netIncome":                   "Net Income",
	"grossProfitMargin":           "Gross Profit Margin",
	"sellingAndMarketingExpenses": "Selling and Marketing Expenses",
}

func (s *chartStub) fn(_ context.Context, _ uuid.UUID, q market.ChartQuery) (market.ChartBuilderResponse, []market.MissingSymbol, error) {
	s.calls = append(s.calls, q)
	metric := q.MetricKeys[0]
	if err := s.errFor[metric]; err != nil {
		return market.ChartBuilderResponse{}, nil, err
	}
	if s.err != nil {
		return market.ChartBuilderResponse{}, nil, s.err
	}
	labels := s.periods
	if p, ok := s.periodsBy[metric]; ok {
		labels = p
	}
	resp := market.ChartBuilderResponse{Period: "annual"}
	for _, l := range labels {
		resp.Periods = append(resp.Periods, market.ChartBuilderPeriod{Label: l, EndDate: "2024-12-31"})
	}
	var missing []market.MissingSymbol
	for _, sym := range q.Symbols {
		reason, ok := s.missing[sym]
		if r, byMetric := s.missingBy[metric][sym]; byMetric {
			reason, ok = r, true
		}
		if ok {
			missing = append(missing, market.MissingSymbol{Symbol: sym, Reason: reason})
			continue
		}
		cur := "USD"
		if c, ok := s.currency[sym]; ok {
			cur = c
		}
		resp.Series = append(resp.Series, market.ChartBuilderSeries{
			Symbol: sym, MetricKey: metric, Label: stubLabels[metric], Format: "currency", Currency: &cur,
			Values: s.values[metric][sym], Growth: &market.ChartBuilderGrowthStats{Cagr: s.cagr[sym]},
		})
	}
	if len(resp.Series) == 0 {
		return market.ChartBuilderResponse{}, missing, errors.New("no requested symbol has data available")
	}
	return resp, missing, nil
}

func newChartStub() *chartStub {
	return &chartStub{
		periods: []string{"FY2022", "FY2023", "FY2024"},
		values: map[string]map[string][]*float64{
			"revenue":           {"AAPL": {fp(1), fp(2), fp(3)}, "MSFT": {fp(4), fp(5), fp(6)}, "NVDA": {fp(7), fp(8), fp(9)}},
			"netIncome":         {"AAPL": {fp(10), fp(20), fp(30)}, "MSFT": {fp(40), nil, fp(60)}},
			"grossProfitMargin": {"AAPL": {fp(0.4), fp(0.42), fp(0.45)}, "MSFT": {fp(0.6), fp(0.65), fp(0.7)}},
		},
		cagr: map[string]*float64{"AAPL": fp(0.25)},
	}
}

func chartTools(s *chartStub) *readTools {
	return &readTools{src: &Sources{ChartData: s.fn}}
}

func runChart(t *testing.T, r *readTools, slot *chartSlot, raw string) map[string]any {
	t.Helper()
	out, err := r.buildChart(context.Background(), parseArgs(raw), uuid.New(), slot)
	if err != nil {
		t.Fatalf("buildChart error: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("tool result is not JSON: %v: %s", err, out)
	}
	return m
}

const twoPanelArgs = `{"title":"AAPL vs MSFT","period":"annual","years":3,"panels":[
	{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["aapl"," MSFT "]},
	{"title":"Net income","kind":"line","metric":"netIncome","symbols":["AAPL"]}]}`

func TestCuratedChartMetricsExistInCatalog(t *testing.T) {
	if len(curatedChartMetrics) < 25 {
		t.Fatalf("only %d curated metrics", len(curatedChartMetrics))
	}
	seen := map[string]bool{}
	for _, k := range curatedChartMetrics {
		if !market.ChartCatalogHas(k) {
			t.Errorf("%s is not a chart catalog key", k)
		}
		if seen[k] {
			t.Errorf("%s listed twice", k)
		}
		seen[k] = true
	}
}

func TestBuildChartToolSchema(t *testing.T) {
	tool := buildChartToolDefinition()
	if tool.Function.Name != "build_chart" {
		t.Fatalf("name %q", tool.Function.Name)
	}
	raw, err := json.Marshal(tool.Function.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Enum     []string `json:"enum"`
			MaxItems *int     `json:"maxItems"`
			Items    struct {
				Properties map[string]struct {
					Enum     []string `json:"enum"`
					MaxItems *int     `json:"maxItems"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"items"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	panels := schema.Properties["panels"]
	if panels.MaxItems == nil || *panels.MaxItems != 4 {
		t.Fatalf("panels maxItems: %v", panels.MaxItems)
	}
	item := panels.Items.Properties
	if !reflect.DeepEqual(item["metric"].Enum, curatedChartMetrics) {
		t.Fatalf("metric enum %v", item["metric"].Enum)
	}
	if !reflect.DeepEqual(item["kind"].Enum, []string{"line", "area", "bar"}) {
		t.Fatalf("kind enum %v", item["kind"].Enum)
	}
	if m := item["symbols"].MaxItems; m == nil || *m != 4 {
		t.Fatalf("symbols maxItems: %v", m)
	}
	if !reflect.DeepEqual(schema.Properties["period"].Enum, []string{"annual", "quarterly"}) {
		t.Fatalf("period enum %v", schema.Properties["period"].Enum)
	}
	for _, k := range []string{"title", "period", "years", "panels"} {
		if !slices.Contains(schema.Required, k) {
			t.Errorf("%s not required", k)
		}
	}
	for _, k := range []string{"title", "kind", "metric", "symbols"} {
		if !slices.Contains(panels.Items.Required, k) {
			t.Errorf("panel %s not required", k)
		}
	}
	desc := strings.ToLower(tool.Function.Description)
	for _, want := range []string{"chart", "trend", "stand", "etf"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q: %s", want, tool.Function.Description)
		}
	}
}

func TestBuildChartFillsSlotFromServerData(t *testing.T) {
	s := newChartStub()
	slot := &chartSlot{}
	res := runChart(t, chartTools(s), slot, twoPanelArgs)
	if _, isErr := res["error"]; isErr {
		t.Fatalf("error result: %v", res)
	}
	c := slot.chart
	if c == nil {
		t.Fatal("slot empty")
	}
	if c.Version != 1 || c.Source != "FMP" || c.ID == "" || c.Title != "AAPL vs MSFT" || c.Subtitle != nil {
		t.Fatalf("chart header: %+v", c)
	}
	if c.PeriodLabel != "FY2022 – FY2024" {
		t.Fatalf("period label %q", c.PeriodLabel)
	}
	if len(c.Panels) != 2 {
		t.Fatalf("panels: %d", len(c.Panels))
	}
	p0, p1 := c.Panels[0], c.Panels[1]
	if p0.Title != "Revenue" || p0.Kind != "bar" || p0.Format != "currency" || p0.Currency == nil || *p0.Currency != "USD" {
		t.Fatalf("panel 0: %+v", p0)
	}
	if !reflect.DeepEqual(p0.Periods, []string{"FY2022", "FY2023", "FY2024"}) {
		t.Fatalf("periods %v", p0.Periods)
	}
	if len(p0.Series) != 2 || p0.Series[0].Symbol != "AAPL" || p0.Series[1].Symbol != "MSFT" {
		t.Fatalf("panel 0 series: %+v", p0.Series)
	}
	if !reflect.DeepEqual(p0.Series[0].Values, s.values["revenue"]["AAPL"]) || !reflect.DeepEqual(p0.Series[1].Values, s.values["revenue"]["MSFT"]) {
		t.Fatal("panel 0 values differ from the server's")
	}
	if p1.Kind != "line" || !reflect.DeepEqual(p1.Series[0].Values, s.values["netIncome"]["AAPL"]) {
		t.Fatalf("panel 1: %+v", p1)
	}
	if c.Footnote != nil {
		t.Fatalf("unexpected footnote %q", *c.Footnote)
	}
	// One call per panel, each with only its own metric and symbols,
	// normalised.
	want := []market.ChartQuery{
		{Symbols: []string{"AAPL", "MSFT"}, MetricKeys: []string{"revenue"}, Period: "annual", Years: 3},
		{Symbols: []string{"AAPL"}, MetricKeys: []string{"netIncome"}, Period: "annual", Years: 3},
	}
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %+v", s.calls)
	}
}

func TestBuildChartHeadlineOnlySingleSymbol(t *testing.T) {
	s := newChartStub()
	s.values["netIncome"]["AAPL"] = []*float64{fp(10), fp(20), nil}
	slot := &chartSlot{}
	runChart(t, chartTools(s), slot, twoPanelArgs)
	multi, single := slot.chart.Panels[0], slot.chart.Panels[1]
	if multi.Headline != nil {
		t.Fatalf("multi-symbol panel has a headline: %+v", multi.Headline)
	}
	for _, se := range multi.Series {
		if se.Latest == nil || *se.Latest != *s.values["revenue"][se.Symbol][2] {
			t.Fatalf("%s latest %v", se.Symbol, se.Latest)
		}
	}
	h := single.Headline
	if h == nil || h.Value != 20 {
		t.Fatalf("headline %+v", h)
	}
	// The caption names the period of the value shown, not the last period.
	if !strings.Contains(h.Caption, "FY2023") || strings.Contains(h.Caption, "FY2024") {
		t.Fatalf("caption %q", h.Caption)
	}
}

// With several companies asked for, a panel that shows one of them names it,
// even when the others were dropped. With one company the caption stays short.
func TestBuildChartHeadlineNamesCompany(t *testing.T) {
	panel := func(metric string, symbols ...string) string {
		quoted, _ := json.Marshal(symbols)
		return `{"title":"P","kind":"line","metric":"` + metric + `","symbols":` + string(quoted) + `}`
	}
	for _, c := range []struct {
		name   string
		panels []string
		want   []string // the headline caption per panel, "" for none
	}{
		{"one company", []string{panel("grossProfitMargin", "AAPL")}, []string{"Gross Profit Margin · FY2024"}},
		{"one company in two panels", []string{panel("revenue", "AAPL"), panel("netIncome", "aapl", "AAPL")}, []string{"Revenue · FY2024", "Net Income · FY2024"}},
		{"two companies in one panel", []string{panel("revenue", "AAPL", "MSFT")}, []string{""}},
		{"one company per panel", []string{panel("revenue", "AAPL"), panel("revenue", "MSFT")}, []string{"AAPL · Revenue · FY2024", "MSFT · Revenue · FY2024"}},
		{"company unavailable", []string{panel("revenue", "AAPL", "BAD")}, []string{"AAPL · Revenue · FY2024"}},
		{"company without values", []string{panel("revenue", "AAPL", "JPM")}, []string{"AAPL · Revenue · FY2024"}},
		{"panel of the other company dropped", []string{panel("revenue", "AAPL"), panel("revenue", "BAD")}, []string{"AAPL · Revenue · FY2024"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newChartStub()
			s.missing = map[string]string{"BAD": "unavailable"}
			s.values["revenue"]["JPM"] = []*float64{nil, nil, nil}
			slot := &chartSlot{}
			runChart(t, chartTools(s), slot, `{"title":"T","period":"annual","years":3,"panels":[`+strings.Join(c.panels, ",")+`]}`)
			if slot.chart == nil {
				t.Fatal("no chart")
			}
			var got []string
			for _, p := range slot.chart.Panels {
				caption := ""
				if p.Headline != nil {
					caption = p.Headline.Caption
				}
				got = append(got, caption)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("captions = %q, want %q", got, c.want)
			}
		})
	}
}

func TestBuildChartDropsAllNilSeries(t *testing.T) {
	s := newChartStub()
	s.values["sellingAndMarketingExpenses"] = map[string][]*float64{
		"AAPL": {fp(1), fp(2), fp(3)},
		"JPM":  {nil, nil, nil},
	}
	s.values["revenue"]["JPM"] = []*float64{nil, nil, nil}
	slot := &chartSlot{}
	res := runChart(t, chartTools(s), slot, `{"title":"S&M","period":"annual","years":3,"panels":[
		{"title":"S&M","kind":"bar","metric":"sellingAndMarketingExpenses","symbols":["AAPL","JPM"]},
		{"title":"JPM revenue","kind":"line","metric":"revenue","symbols":["JPM"]}]}`)
	c := slot.chart
	if c == nil || len(c.Panels) != 1 {
		t.Fatalf("want one panel left: %+v", c)
	}
	if len(c.Panels[0].Series) != 1 || c.Panels[0].Series[0].Symbol != "AAPL" {
		t.Fatalf("series: %+v", c.Panels[0].Series)
	}
	// A single series left: the panel now has a headline.
	if c.Panels[0].Headline == nil {
		t.Fatal("single-series panel without headline")
	}
	if c.Footnote == nil || !strings.Contains(*c.Footnote, "JPM") || !strings.Contains(*c.Footnote, "Selling and Marketing Expenses") {
		t.Fatalf("footnote %v", c.Footnote)
	}
	raw, _ := json.Marshal(res)
	for _, want := range []string{"JPM revenue", "droppedPanels", "no_data", "Selling and Marketing Expenses"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("tool result lacks %q: %s", want, raw)
		}
	}
}

func TestBuildChartMissingSymbolFootnote(t *testing.T) {
	s := newChartStub()
	s.missing = map[string]string{"BAD": "unavailable", "NEWCO": "no_data"}
	slot := &chartSlot{}
	res := runChart(t, chartTools(s), slot, `{"title":"Mixed","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["AAPL","BAD","NEWCO"]},
		{"title":"Margin","kind":"line","metric":"grossProfitMargin","symbols":["AAPL","BAD"]}]}`)
	c := slot.chart
	if c == nil || len(c.Panels) != 2 {
		t.Fatalf("chart %+v", c)
	}
	f := *c.Footnote
	for _, want := range []string{"BAD: data unavailable on our plan", "NEWCO: no reported data for this period"} {
		if !strings.Contains(f, want) {
			t.Errorf("footnote %q lacks %q", f, want)
		}
	}
	if strings.Count(f, "BAD") != 1 {
		t.Errorf("BAD reported more than once: %q", f)
	}
	missing, ok := res["missingSymbols"].([]any)
	if !ok || len(missing) != 2 {
		t.Fatalf("missingSymbols: %v", res["missingSymbols"])
	}
}

func TestBuildChartAllPanelsMissingIsNoData(t *testing.T) {
	s := newChartStub()
	s.missing = map[string]string{"BAD": "unavailable", "NEWCO": "no_data"}
	earlier := &AssistantChart{Title: "earlier"}
	slot := &chartSlot{chart: earlier}
	res := runChart(t, chartTools(s), slot, `{"title":"Nothing","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["BAD","NEWCO"]}]}`)
	if slot.chart != earlier {
		t.Fatal("slot changed")
	}
	raw, _ := json.Marshal(res)
	for _, want := range []string{`"error"`, "BAD", "unavailable", "NEWCO", "no_data"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("result lacks %q: %s", want, raw)
		}
	}
}

func TestBuildChartRejectsFiveDistinctSymbols(t *testing.T) {
	s := newChartStub()
	earlier := &AssistantChart{Title: "earlier"}
	slot := &chartSlot{chart: earlier}
	res := runChart(t, chartTools(s), slot, `{"title":"Too many","period":"annual","years":3,"panels":[
		{"title":"A","kind":"bar","metric":"revenue","symbols":["AAPL","MSFT","nvda"]},
		{"title":"B","kind":"bar","metric":"netIncome","symbols":["aapl","GOOG","AMZN"]}]}`)
	if _, ok := res["error"]; !ok {
		t.Fatalf("want error, got %v", res)
	}
	if slot.chart != earlier || len(s.calls) != 0 {
		t.Fatalf("slot changed or %d calls made", len(s.calls))
	}
	// Four distinct across panels, after normalising, is fine.
	res = runChart(t, chartTools(s), slot, `{"title":"Four","period":"annual","years":3,"panels":[
		{"title":"A","kind":"bar","metric":"revenue","symbols":["AAPL","MSFT"," aapl"]},
		{"title":"B","kind":"bar","metric":"revenue","symbols":["NVDA","msft"]}]}`)
	if _, ok := res["error"]; ok {
		t.Fatalf("four distinct rejected: %v", res)
	}
}

func TestBuildChartRejectsInvalidArguments(t *testing.T) {
	panel := `{"title":"P","kind":"bar","metric":"revenue","symbols":["AAPL"]}`
	chart := func(top, panels string) string {
		return `{` + top + `"panels":[` + panels + `]}`
	}
	ok := `"title":"T","period":"annual","years":3,`
	long := func(n int) string { return strings.Repeat("é", n) }
	cases := map[string]string{
		"no panels":            chart(ok, ``),
		"panels missing":       `{"title":"T","period":"annual","years":3}`,
		"five panels":          chart(ok, strings.Join([]string{panel, panel, panel, panel, panel}, ",")),
		"bad kind":             chart(ok, `{"title":"P","kind":"pie","metric":"revenue","symbols":["AAPL"]}`),
		"missing kind":         chart(ok, `{"title":"P","metric":"revenue","symbols":["AAPL"]}`),
		"unknown metric":       chart(ok, `{"title":"P","kind":"bar","metric":"returnOnEquity","symbols":["AAPL"]}`),
		"uncurated metric":     chart(ok, `{"title":"P","kind":"bar","metric":"goodwill","symbols":["AAPL"]}`),
		"empty symbols":        chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":[]}`),
		"blank symbols":        chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":[" ",""]}`),
		"symbols not a list":   chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":"AAPL"}`),
		"symbol with a claim":  chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":["AAPL","NVDA UP 500%"]}`),
		"symbol too long":      chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":["ABCDEFGHIJKLM"]}`),
		"symbol leading dot":   chart(ok, `{"title":"P","kind":"bar","metric":"revenue","symbols":[".AAPL"]}`),
		"bad period":           chart(`"title":"T","period":"ttm","years":3,`, panel),
		"missing period":       chart(`"title":"T","years":3,`, panel),
		"years zero":           chart(`"title":"T","period":"annual","years":0,`, panel),
		"years eleven":         chart(`"title":"T","period":"annual","years":11,`, panel),
		"missing title":        chart(`"period":"annual","years":3,`, panel),
		"title too long":       chart(`"title":"`+long(81)+`","period":"annual","years":3,`, panel),
		"subtitle too long":    chart(`"title":"T","subtitle":"`+long(121)+`","period":"annual","years":3,`, panel),
		"panel title too long": chart(ok, `{"title":"`+long(61)+`","kind":"bar","metric":"revenue","symbols":["AAPL"]}`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			s := newChartStub()
			earlier := &AssistantChart{Title: "earlier"}
			slot := &chartSlot{chart: earlier}
			res := runChart(t, chartTools(s), slot, raw)
			msg, ok := res["error"].(string)
			if !ok || msg == "" {
				t.Fatalf("want an error message, got %v", res)
			}
			if slot.chart != earlier {
				t.Fatal("slot changed")
			}
			if len(s.calls) != 0 {
				t.Fatalf("%d data calls on invalid arguments", len(s.calls))
			}
		})
	}
	// The limits are inclusive.
	s := newChartStub()
	slot := &chartSlot{}
	res := runChart(t, chartTools(s), slot, chart(`"title":"`+long(80)+`","subtitle":"`+long(120)+`","period":"quarterly","years":10,`,
		`{"title":"`+long(60)+`","kind":"area","metric":"revenue","symbols":["AAPL"]}`))
	if _, isErr := res["error"]; isErr || slot.chart == nil || slot.chart.Subtitle == nil {
		t.Fatalf("limits rejected: %v", res)
	}
}

func TestBuildChartToolResultIsSummary(t *testing.T) {
	s := newChartStub()
	s.values["revenue"]["AAPL"] = []*float64{nil, fp(2.5), fp(3.5)}
	slot := &chartSlot{}
	out, err := chartTools(s).buildChart(context.Background(), parseArgs(twoPanelArgs), uuid.New(), slot)
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		PeriodLabel string `json:"periodLabel"`
		Panels      []struct {
			Title  string `json:"title"`
			Series []struct {
				Symbol string `json:"symbol"`
				First  *struct {
					Period string  `json:"period"`
					Value  float64 `json:"value"`
				} `json:"first"`
				Latest *struct {
					Period string  `json:"period"`
					Value  float64 `json:"value"`
				} `json:"latest"`
				Cagr *float64 `json:"cagr"`
			} `json:"series"`
		} `json:"panels"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Panels) != 2 || res.PeriodLabel != "FY2022 – FY2024" {
		t.Fatalf("summary %s", out)
	}
	aapl := res.Panels[0].Series[0]
	if aapl.Symbol != "AAPL" || aapl.First == nil || aapl.First.Period != "FY2023" || aapl.First.Value != 2.5 ||
		aapl.Latest == nil || aapl.Latest.Period != "FY2024" || aapl.Latest.Value != 3.5 {
		t.Fatalf("AAPL summary %+v", aapl)
	}
	if aapl.Cagr == nil || *aapl.Cagr != 0.25 {
		t.Fatalf("cagr must be the server's: %v", aapl.Cagr)
	}
	if msft := res.Panels[0].Series[1]; msft.Cagr != nil {
		t.Fatalf("MSFT has no server cagr, got %v", *msft.Cagr)
	}
	if strings.Contains(out, `"values"`) || strings.Contains(out, "[4,5,6]") {
		t.Fatalf("summary carries the values arrays: %s", out)
	}
}

func TestBuildChartQueryInvalidErrorPassesOurMessage(t *testing.T) {
	s := newChartStub()
	s.err = fmt.Errorf("%w: years must be between 1 and 10", market.ErrChartQueryInvalid)
	earlier := &AssistantChart{Title: "earlier"}
	slot := &chartSlot{chart: earlier}
	res := runChart(t, chartTools(s), slot, twoPanelArgs)
	if msg, _ := res["error"].(string); !strings.Contains(msg, "years must be between 1 and 10") {
		t.Fatalf("result %v", res)
	}
	if slot.chart != earlier {
		t.Fatal("slot changed")
	}
}

func TestBuildChartUpstreamErrorIsGeneric(t *testing.T) {
	for name, err := range map[string]error{
		"wrapped url": fmt.Errorf("fmp: GET https://financialmodelingprep.com/stable/ratios?symbol=AAPL&apikey=SECRET: %w", errors.New("503")),
		"fmp 403":     httpx.Abort(403, "apikey=SECRET forbidden"),
		"fmp 402":     httpx.Abort(402, "apikey=SECRET plan"),
	} {
		t.Run(name, func(t *testing.T) {
			s := newChartStub()
			s.errFor = map[string]error{"netIncome": err}
			earlier := &AssistantChart{Title: "earlier"}
			slot := &chartSlot{chart: earlier}
			out, callErr := chartTools(s).buildChart(context.Background(), parseArgs(twoPanelArgs), uuid.New(), slot)
			if callErr != nil {
				t.Fatal(callErr)
			}
			if out != chartUnavailablePayload {
				t.Fatalf("want the fixed generic payload, got %s", out)
			}
			if strings.Contains(out, "SECRET") || strings.Contains(out, "Pro") {
				t.Fatalf("leaked or misreported: %s", out)
			}
			if slot.chart != earlier {
				t.Fatal("slot changed after a failed panel")
			}
		})
	}
}

func TestBuildChartPremiumDenied(t *testing.T) {
	s := newChartStub()
	s.err = fmt.Errorf("gate: %w", entitlements.UpgradeRequired(entitlements.FeatureMarketFundamentals, "free"))
	slot := &chartSlot{}
	out, err := chartTools(s).buildChart(context.Background(), parseArgs(twoPanelArgs), uuid.New(), slot)
	if err != nil {
		t.Fatal(err)
	}
	if out != chartNeedsProPayload || slot.chart != nil {
		t.Fatalf("got %s, slot %v", out, slot.chart)
	}
	if len(s.calls) != 1 {
		t.Fatalf("kept calling after a denial: %d", len(s.calls))
	}
}

func TestBuildChartCanceledContextIsAnError(t *testing.T) {
	s := newChartStub()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.err = ctx.Err()
	slot := &chartSlot{}
	if _, err := chartTools(s).buildChart(ctx, parseArgs(twoPanelArgs), uuid.New(), slot); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if slot.chart != nil {
		t.Fatal("slot filled")
	}
}

func TestBuildChartUnwiredSource(t *testing.T) {
	r := &readTools{src: &Sources{}}
	if _, err := r.buildChart(context.Background(), parseArgs(twoPanelArgs), uuid.New(), &chartSlot{}); !errors.Is(err, errSourceUnwired) {
		t.Fatalf("want errSourceUnwired, got %v", err)
	}
}

func TestBuildChartLastSuccessWins(t *testing.T) {
	s := newChartStub()
	slot := &chartSlot{}
	r := chartTools(s)
	runChart(t, r, slot, twoPanelArgs)
	first := slot.chart
	runChart(t, r, slot, `{"title":"Second","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"area","metric":"revenue","symbols":["NVDA"]}]}`)
	if slot.chart == first || slot.chart.Title != "Second" {
		t.Fatalf("second chart did not replace the first: %+v", slot.chart)
	}
}

func TestBuildChartPeriodLabelFallsBackToFirstPanel(t *testing.T) {
	s := newChartStub()
	s.periodsBy = map[string][]string{"netIncome": {"FY2023", "FY2024"}}
	s.values["netIncome"]["AAPL"] = []*float64{fp(20), fp(30)}
	slot := &chartSlot{}
	runChart(t, chartTools(s), slot, twoPanelArgs)
	if got := slot.chart.PeriodLabel; got != "FY2022 – FY2024" {
		t.Fatalf("period label %q", got)
	}
	if !reflect.DeepEqual(slot.chart.Panels[1].Periods, []string{"FY2023", "FY2024"}) {
		t.Fatalf("panel 1 lost its own periods: %v", slot.chart.Panels[1].Periods)
	}
}

func TestBuildChartMixedCurrencyPanel(t *testing.T) {
	s := newChartStub()
	s.values["revenue"]["SAP"] = []*float64{fp(1), fp(2), fp(3)}
	s.currency = map[string]string{"SAP": "EUR"}
	slot := &chartSlot{}
	runChart(t, chartTools(s), slot, `{"title":"Revenue","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["AAPL","SAP"]}]}`)
	p := slot.chart.Panels[0]
	if p.Currency != nil {
		t.Fatalf("mixed panel has currency %q", *p.Currency)
	}
	if f := slot.chart.Footnote; f == nil || !strings.Contains(*f, "EUR") || !strings.Contains(*f, "USD") {
		t.Fatalf("footnote %v", f)
	}
}

// A symbol missing from one panel but shown in another is footnoted with the
// panel it is missing from.
func TestBuildChartMissingFromOnePanelNamesThePanel(t *testing.T) {
	s := newChartStub()
	s.missingBy = map[string]map[string]string{"grossProfitMargin": {"MSFT": "unavailable"}}
	slot := &chartSlot{}
	runChart(t, chartTools(s), slot, `{"title":"Mixed","period":"annual","years":3,"panels":[
		{"title":"Revenue","kind":"bar","metric":"revenue","symbols":["AAPL","MSFT"]},
		{"title":"Margin","kind":"line","metric":"grossProfitMargin","symbols":["AAPL","MSFT"]}]}`)
	if f := slot.chart.Footnote; f == nil || *f != "MSFT (Margin): data unavailable on our plan" {
		t.Fatalf("footnote %v", f)
	}
}

// Ticker-shaped symbols pass, including class shares and FX-style suffixes,
// and are normalised first. A leading ^ (an index) does not: indices have no
// fundamentals.
func TestBuildChartAcceptsTickerShapes(t *testing.T) {
	syms := []string{"BRK.B", "brk-b", "BRK^A", "EURUSD=X", " sofi ", "ABCDEFGHIJKL"}
	s := newChartStub()
	for _, sym := range syms {
		s.values["revenue"][market.NormalizeChartSymbol(sym)] = []*float64{fp(1), fp(2), fp(3)}
	}
	for _, sym := range syms {
		slot := &chartSlot{}
		raw, _ := json.Marshal(sym)
		res := runChart(t, chartTools(s), slot, `{"title":"T","period":"annual","years":3,"panels":[
			{"title":"P","kind":"bar","metric":"revenue","symbols":[`+string(raw)+`]}]}`)
		if _, isErr := res["error"]; isErr || slot.chart == nil {
			t.Errorf("%q rejected: %v", sym, res)
		}
	}
}

func TestBuildChartNonFiniteValuesAreGaps(t *testing.T) {
	stub := newChartStub()
	// The last value is not finite either: latest and headline step back.
	source := []*float64{fp(math.NaN()), fp(2), fp(math.Inf(1)), fp(4), fp(math.Inf(-1))}
	stub.periods = []string{"FY2020", "FY2021", "FY2022", "FY2023", "FY2024"}
	stub.values["revenue"]["AAPL"] = source
	stub.cagr["AAPL"] = fp(math.Inf(1))
	slot := &chartSlot{}
	m := runChart(t, chartTools(stub), slot, chartArgs("T", "revenue", "AAPL"))
	if slot.chart == nil || m["status"] != "chart_attached" {
		t.Fatalf("result = %v", m)
	}
	panel := slot.chart.Panels[0]
	if got := panel.Series[0]; !reflect.DeepEqual(got.Values, []*float64{nil, fp(2), nil, fp(4), nil}) || got.Latest == nil || *got.Latest != 4 {
		t.Fatalf("series = %+v", got)
	}
	if panel.Headline == nil || panel.Headline.Value != 4 || panel.Headline.Caption != "Revenue · FY2023" {
		t.Fatalf("headline = %+v", panel.Headline)
	}
	series := m["panels"].([]any)[0].(map[string]any)["series"].([]any)[0].(map[string]any)
	want := map[string]any{
		"symbol": "AAPL",
		"first":  map[string]any{"period": "FY2021", "value": 2.0},
		"latest": map[string]any{"period": "FY2023", "value": 4.0},
	}
	if !reflect.DeepEqual(series, want) {
		t.Fatalf("summary = %v, want %v (no cagr)", series, want)
	}
	// The response may be shared with a cache.
	if !math.IsNaN(*source[0]) || !math.IsInf(*source[2], 1) {
		t.Fatal("the market response was changed")
	}
}

func TestBuildChartAllNonFiniteSeriesIsNoData(t *testing.T) {
	stub := newChartStub()
	stub.values["revenue"]["MSFT"] = []*float64{fp(math.NaN()), fp(math.Inf(1)), nil}
	slot := &chartSlot{}
	runChart(t, chartTools(stub), slot, chartArgs("T", "revenue", "AAPL", "MSFT"))
	if slot.chart == nil || len(slot.chart.Panels[0].Series) != 1 || slot.chart.Panels[0].Series[0].Symbol != "AAPL" {
		t.Fatalf("chart = %+v", slot.chart)
	}
	if f := slot.chart.Footnote; f == nil || *f != "MSFT: no reported Revenue for this period" {
		t.Fatalf("footnote = %v", f)
	}
}

func TestAttachChartWritesSlotOnlyAfterEncoding(t *testing.T) {
	good, next := &AssistantChart{Title: "good"}, &AssistantChart{Title: "next"}
	slot := &chartSlot{chart: good}
	unencodable := chartResult{Panels: []chartPanelSummary{{Series: []chartSeriesSummary{{Cagr: fp(math.NaN())}}}}}
	if _, err := attachChart(slot, next, unencodable); err == nil || slot.chart != good {
		t.Fatalf("err = %v, slot = %+v", err, slot.chart)
	}
	if _, err := attachChart(slot, next, chartResult{}); err != nil || slot.chart != next {
		t.Fatalf("err = %v, slot = %+v", err, slot.chart)
	}
}
