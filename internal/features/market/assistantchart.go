package market

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/marketdata"
)

// Assistant charts: the Q assistant picks symbols and metrics, the server
// fills the chart. Unlike the HTTP builder, a symbol FMP cannot serve is
// dropped and reported instead of failing the whole chart.

const assistantChartMaxSymbols = 4

// ChartQuery is what the assistant asks for.
type ChartQuery struct {
	Symbols    []string // at most 4 distinct after normalisation
	MetricKeys []string // catalog keys
	Period     string   // "annual" | "quarterly"
	Years      int      // 1-10
}

// ErrChartQueryInvalid wraps every validation failure of a ChartQuery. Its
// message is ours, never the provider's, so a caller may show it to the model.
var ErrChartQueryInvalid = errors.New("invalid chart query")

// MissingSymbol is a requested symbol that is not in the chart.
// Reason is "unavailable" (the provider has no data plan or no such symbol)
// or "no_data" (served, but no statement rows).
type MissingSymbol struct{ Symbol, Reason string }

// NormalizeChartSymbol matches marketdata's symbol normalisation.
func NormalizeChartSymbol(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// ChartCatalogHas reports whether key is a chart metric key.
func ChartCatalogHas(key string) bool {
	_, ok := chartCatalogByKey[key]
	return ok
}

// isSymbolUnavailable is true for a provider answer that means "this symbol
// cannot be served": 402 (plan) or 404. Everything else (cancellation,
// deadline, 5xx, unknown) is a real failure.
func isSymbolUnavailable(err error) bool {
	var he *httpx.Error
	return errors.As(err, &he) && (he.Status == 402 || he.Status == 404)
}

// BuildChartPartial builds a chart for q, dropping symbols the provider
// cannot serve. It fails if the query is invalid, any symbol fails for another
// reason, or no symbol survives.
func BuildChartPartial(ctx context.Context, svc *marketdata.Service, q ChartQuery) (ChartBuilderResponse, []MissingSymbol, error) {
	var symbols []string
	seen := map[string]bool{}
	for _, s := range q.Symbols {
		n := NormalizeChartSymbol(s)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		symbols = append(symbols, n)
	}
	if len(symbols) == 0 {
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: at least one symbol is required", ErrChartQueryInvalid)
	}
	if len(symbols) > assistantChartMaxSymbols {
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: at most %d symbols are supported", ErrChartQueryInvalid, assistantChartMaxSymbols)
	}
	if len(q.MetricKeys) == 0 {
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: at least one metric is required", ErrChartQueryInvalid)
	}
	if len(q.MetricKeys) > chartMaxMetrics {
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: at most %d metrics are supported", ErrChartQueryInvalid, chartMaxMetrics)
	}
	for _, k := range q.MetricKeys {
		if !ChartCatalogHas(k) {
			return ChartBuilderResponse{}, nil, fmt.Errorf("%w: unknown metric key: %s", ErrChartQueryInvalid, k)
		}
	}
	if q.Years < 1 || q.Years > 10 {
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: years must be between 1 and 10", ErrChartQueryInvalid)
	}
	var period string
	limit := q.Years
	switch q.Period {
	case "annual":
		period = chartPeriodAnnual
	case "quarterly":
		period = chartPeriodQuarter
		limit = min(q.Years*4, chartMaxLimit)
	default:
		return ChartBuilderResponse{}, nil, fmt.Errorf("%w: period must be annual or quarterly", ErrChartQueryInvalid)
	}

	r := chartRequest{symbol: symbols[0], metricKeys: q.MetricKeys, period: period, limit: limit, compare: symbols[1:]}
	sources := requiredChartSources(r.metricKeys, r.period)
	statementPeriod, statementLimit := chartStatementParams(r)

	type result struct {
		bundle  chartBundle
		company ChartBuilderCompany
		err     error
	}
	results := make([]result, len(symbols))
	var wg sync.WaitGroup
	for i, sym := range symbols {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, company, err := fetchSymbol(ctx, svc, sym, sources, statementPeriod, statementLimit)
			results[i] = result{bundle: b, company: company, err: err}
		}()
	}
	wg.Wait()

	var kept []string
	var missing []MissingSymbol
	bundles := map[string]chartBundle{}
	companies := map[string]ChartBuilderCompany{}
	for i, sym := range symbols {
		switch err := results[i].err; {
		case err == nil:
			b := results[i].bundle
			if len(chartPeriodEntries(&b, period != chartPeriodAnnual)) == 0 {
				missing = append(missing, MissingSymbol{Symbol: sym, Reason: "no_data"})
				continue
			}
			kept = append(kept, sym)
			bundles[sym] = results[i].bundle
			companies[sym] = results[i].company
		case isSymbolUnavailable(err):
			missing = append(missing, MissingSymbol{Symbol: sym, Reason: "unavailable"})
		default:
			return ChartBuilderResponse{}, nil, err
		}
	}
	if len(kept) == 0 {
		return ChartBuilderResponse{}, missing, errors.New("no requested symbol has data available")
	}
	r.symbol, r.compare = kept[0], kept[1:]
	return assembleChart(r, bundles, companies), missing, nil
}
