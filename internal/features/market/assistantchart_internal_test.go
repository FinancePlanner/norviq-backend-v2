package market

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/marketdata"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func isErr(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
}

func eq(t *testing.T, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("want %#v, got %#v", want, got)
	}
}

type seamCall struct {
	sym    string
	period string
	limit  int
}

// stubFetchSymbol replaces fetchSymbol: failures maps symbol to its error,
// every other symbol gets one income row.
func stubFetchSymbol(t *testing.T, failures map[string]error) *[]seamCall {
	t.Helper()
	var mu sync.Mutex
	calls := &[]seamCall{}
	orig := fetchSymbol
	t.Cleanup(func() { fetchSymbol = orig })
	fetchSymbol = func(_ context.Context, _ *marketdata.Service, sym string, _ chartSource, period string, limit int) (chartBundle, ChartBuilderCompany, error) {
		mu.Lock()
		*calls = append(*calls, seamCall{sym, period, limit})
		mu.Unlock()
		if err := failures[sym]; err != nil {
			return chartBundle{}, ChartBuilderCompany{}, err
		}
		if strings.HasPrefix(sym, "EMPTY") {
			return chartBundle{}, ChartBuilderCompany{Symbol: sym}, nil
		}
		b := chartBundle{income: []marketdata.IncomeStatementResponse{income(t, sym, "2024-12-31", "2024", "FY", map[string]any{"revenue": 100.0})}}
		return b, ChartBuilderCompany{Symbol: sym}, nil
	}
	return calls
}

func baseQuery(symbols ...string) ChartQuery {
	return ChartQuery{Symbols: symbols, MetricKeys: []string{"revenue"}, Period: "annual", Years: 5}
}

func TestBuildChartPartialDropsFailedSymbol(t *testing.T) {
	stubFetchSymbol(t, map[string]error{"BAD": httpx.Abort(402, "plan")})
	resp, missing, err := BuildChartPartial(context.Background(), nil, baseQuery("AAPL", "BAD"))
	noErr(t, err)
	eq(t, 1, len(resp.Companies))
	eq(t, "AAPL", resp.Companies[0].Symbol)
	eq(t, []MissingSymbol{{Symbol: "BAD", Reason: "unavailable"}}, missing)
}

func TestBuildChartPartialFailedFirstSymbolPromotesNext(t *testing.T) {
	stubFetchSymbol(t, map[string]error{"BAD": httpx.Abort(404, "")})
	resp, missing, err := BuildChartPartial(context.Background(), nil, baseQuery("bad", "aapl", "msft"))
	noErr(t, err)
	eq(t, 2, len(resp.Companies))
	eq(t, "AAPL", resp.Companies[0].Symbol)
	eq(t, []MissingSymbol{{Symbol: "BAD", Reason: "unavailable"}}, missing)
}

func TestBuildChartPartialAllFail(t *testing.T) {
	stubFetchSymbol(t, map[string]error{"BAD": httpx.Abort(402, "plan")})
	_, _, err := BuildChartPartial(context.Background(), nil, baseQuery("BAD"))
	isErr(t, err)
}

func TestBuildChartPartialPropagatesNonUnavailableErrors(t *testing.T) {
	for name, failure := range map[string]error{
		"deadline": context.DeadlineExceeded,
		"503":      httpx.Abort(503, "down"),
		"500":      httpx.Abort(500, "boom"),
	} {
		t.Run(name, func(t *testing.T) {
			stubFetchSymbol(t, map[string]error{"BAD": failure})
			_, _, err := BuildChartPartial(context.Background(), nil, baseQuery("AAPL", "BAD"))
			isErr(t, err)
		})
	}
}

func TestBuildChartPartialQuarterlyClamp(t *testing.T) {
	calls := stubFetchSymbol(t, nil)
	q := baseQuery("AAPL")
	q.Period, q.Years = "quarterly", 10
	_, _, err := BuildChartPartial(context.Background(), nil, q)
	noErr(t, err)
	eq(t, []seamCall{{"AAPL", "quarter", chartMaxLimit}}, *calls)
}

func TestBuildChartPartialAnnualLimit(t *testing.T) {
	calls := stubFetchSymbol(t, nil)
	_, _, err := BuildChartPartial(context.Background(), nil, baseQuery("AAPL"))
	noErr(t, err)
	eq(t, []seamCall{{"AAPL", "annual", 5}}, *calls)
}

func TestBuildChartPartialRejectsUnknownMetric(t *testing.T) {
	stubFetchSymbol(t, nil)
	q := baseQuery("AAPL")
	q.MetricKeys = []string{"nope"}
	_, _, err := BuildChartPartial(context.Background(), nil, q)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("want error naming nope, got %v", err)
	}
}

func TestBuildChartPartialRejectsFiveSymbols(t *testing.T) {
	stubFetchSymbol(t, nil)
	_, _, err := BuildChartPartial(context.Background(), nil, baseQuery("A", "B", "C", "D", "E"))
	isErr(t, err)
	// duplicates collapse, so five spellings of four symbols are fine
	_, _, err = BuildChartPartial(context.Background(), nil, baseQuery("A", "a", "B", "C", "D"))
	noErr(t, err)
}

func TestBuildChartPartialRejectsBadYearsAndPeriod(t *testing.T) {
	stubFetchSymbol(t, nil)
	for _, years := range []int{0, 11} {
		q := baseQuery("AAPL")
		q.Years = years
		_, _, err := BuildChartPartial(context.Background(), nil, q)
		isErr(t, err)
	}
	q := baseQuery("AAPL")
	q.Period = "ttm"
	_, _, err := BuildChartPartial(context.Background(), nil, q)
	isErr(t, err)
}

func TestNormalizeChartSymbol(t *testing.T) {
	for _, c := range [][2]string{{"sofi", "SOFI"}, {" BRK.B ", "BRK.B"}, {"brk-b", "BRK-B"}} {
		eq(t, c[1], NormalizeChartSymbol(c[0]))
	}
	if !ChartCatalogHas("revenue") || ChartCatalogHas("nope") {
		t.Fatal("ChartCatalogHas wrong")
	}
}

func TestBuildChartPartialEmptyBundleNotPrimary(t *testing.T) {
	stubFetchSymbol(t, nil)
	resp, missing, err := BuildChartPartial(context.Background(), nil, baseQuery("EMPTY", "AAPL"))
	noErr(t, err)
	eq(t, 1, len(resp.Companies))
	eq(t, "AAPL", resp.Companies[0].Symbol)
	eq(t, []MissingSymbol{{Symbol: "EMPTY", Reason: "no_data"}}, missing)
}

func TestBuildChartPartialAllEmpty(t *testing.T) {
	stubFetchSymbol(t, nil)
	_, missing, err := BuildChartPartial(context.Background(), nil, baseQuery("EMPTY"))
	isErr(t, err)
	eq(t, []MissingSymbol{{Symbol: "EMPTY", Reason: "no_data"}}, missing)
}

// Every validation failure is ErrChartQueryInvalid, so the assistant can show
// our message to the model; a provider failure or "no data" is not.
func TestBuildChartPartialValidationErrorsAreTyped(t *testing.T) {
	stubFetchSymbol(t, map[string]error{"BAD": httpx.Abort(402, "plan"), "DOWN": httpx.Abort(503, "down")})
	invalid := []ChartQuery{
		{MetricKeys: []string{"revenue"}, Period: "annual", Years: 5},
		baseQuery("A", "B", "C", "D", "E"),
		{Symbols: []string{"AAPL"}, Period: "annual", Years: 5},
		{Symbols: []string{"AAPL"}, MetricKeys: make([]string, chartMaxMetrics+1), Period: "annual", Years: 5},
		{Symbols: []string{"AAPL"}, MetricKeys: []string{"nope"}, Period: "annual", Years: 5},
		{Symbols: []string{"AAPL"}, MetricKeys: []string{"revenue"}, Period: "annual", Years: 0},
		{Symbols: []string{"AAPL"}, MetricKeys: []string{"revenue"}, Period: "ttm", Years: 5},
	}
	for i, q := range invalid {
		_, _, err := BuildChartPartial(context.Background(), nil, q)
		if !errors.Is(err, ErrChartQueryInvalid) {
			t.Fatalf("case %d: want ErrChartQueryInvalid, got %v", i, err)
		}
	}
	for _, sym := range []string{"BAD", "DOWN"} {
		_, _, err := BuildChartPartial(context.Background(), nil, baseQuery(sym))
		if err == nil || errors.Is(err, ErrChartQueryInvalid) {
			t.Fatalf("%s: want an untyped error, got %v", sym, err)
		}
	}
}
