package marketdata

import (
	"context"
	"sort"
	"strings"
	"time"
)

// analystEstimateYears is how many years of estimates are asked for, whatever
// the caller wants to see: the answers of one symbol share one cache entry.
const analystEstimateYears = 10

// isNextYearEnd reports whether b ends the fiscal year after the one a ends.
// Fiscal years end on a weekday near the same date, so they are 52 or 53
// weeks long; a changed year end is no year to compare with.
func isNextYearEnd(a, b time.Time) bool {
	days := b.Sub(a).Hours() / 24
	return days > 330 && days < 400
}

func fiscalYearEnd(date string) (time.Time, bool) {
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(date))
	return t, err == nil
}

// expectedYears are the estimates of the fiscal years after the last reported
// one, in order, up to the first year that is missing. The first is the
// current year, the second the next.
func expectedYears(rows []AnalystEstimatesResponse, lastReported string) []AnalystEstimatesResponse {
	last, ok := fiscalYearEnd(lastReported)
	if !ok {
		return nil
	}
	sorted := append([]AnalystEstimatesResponse(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Date < sorted[j].Date })
	var out []AnalystEstimatesResponse
	for i := range sorted {
		end, ok := fiscalYearEnd(sorted[i].Date)
		if !ok || !isNextYearEnd(last, end) {
			continue
		}
		out = append(out, sorted[i])
		last = end
	}
	return out
}

// growthFrom is the growth from one amount to the next, or nil when there is
// nothing to grow from: a loss has no growth rate.
func growthFrom(before, after *float64) *float64 {
	if before == nil || after == nil || *before <= 0 {
		return nil
	}
	return ptr(*after / *before - 1)
}

// expectedGrowth is what analysts expect of the years after the current one.
type expectedGrowth struct{ revenue, netIncome float64 }

// growthAhead is the growth of each expected year over the one before it, up
// to the first year without a revenue.
func growthAhead(years []AnalystEstimatesResponse) []expectedGrowth {
	var out []expectedGrowth
	for i := 1; i < len(years); i++ {
		revenue := growthFrom(years[i-1].RevenueAvg, years[i].RevenueAvg)
		if revenue == nil || *revenue <= -1 {
			break
		}
		g := expectedGrowth{revenue: *revenue, netIncome: *revenue}
		if eps := growthFrom(years[i-1].EpsAvg, years[i].EpsAvg); eps != nil && *eps > -0.9 {
			g.netIncome = *eps
		}
		out = append(out, g)
	}
	return out
}

// latestAnnual is the newest yearly statement of a symbol, or nil. Analysis
// asks for it on every call, so it is kept as long as the other FMP answers.
func latestAnnual[T any](
	ctx context.Context, s *Service, statement, symbol string,
	fetch func(ctx context.Context, symbol string, limit *int, period *string) ([]T, error),
) *T {
	key := "market:latest-annual:" + statement + ":fmp:" + symbol
	var hot T
	if s.Cache.Get(ctx, key, &hot) {
		return &hot
	}
	rows, err := fetch(ctx, symbol, ptr(1), ptr("FY"))
	if err != nil || len(rows) == 0 {
		return nil
	}
	s.Cache.Set(ctx, key, rows[0], s.Config.FMPTTL)
	return &rows[0]
}
