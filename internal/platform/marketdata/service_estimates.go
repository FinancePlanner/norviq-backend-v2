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

// halfYear decides which fiscal year is the nearest to today.
const halfYear = 183 * 24 * time.Hour

// expectedYears are the estimates of the fiscal years after the last reported
// one, in order, up to the first year that is missing. The first is the
// current year, which may have ended without a report so far, the second the
// next. A company that has not reported for longer has no current year here:
// what was expected of a past year is no news of the next.
func expectedYears(rows []AnalystEstimatesResponse, lastReported string, now time.Time) []AnalystEstimatesResponse {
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
		if len(out) == 0 && end.Before(now.Add(-halfYear)) {
			return nil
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

// expectedGrowth is what analysts expect of one year over the year before.
type expectedGrowth struct{ revenue, netIncome float64 }

// growthAhead is the growth of each year over the one before it, up to the
// first year without a revenue to compare. Without earnings to compare, net
// income grows with the revenue.
func growthAhead(years []AnalystEstimatesResponse) []expectedGrowth {
	const steepestFall = -0.9 // keeps what is divided by 1 + growth finite
	var out []expectedGrowth
	for i := 1; i < len(years); i++ {
		revenue := growthFrom(years[i-1].RevenueAvg, years[i].RevenueAvg)
		if revenue == nil || *revenue <= steepestFall {
			break
		}
		g := expectedGrowth{revenue: *revenue, netIncome: *revenue}
		if eps := growthFrom(years[i-1].EpsAvg, years[i].EpsAvg); eps != nil {
			g.netIncome = max(*eps, steepestFall)
		}
		out = append(out, g)
	}
	return out
}

// projectionBase is the fiscal year the projections start from: of the last
// reported and the expected years the last that ends within half a year from
// now, so the first projected year ends about a year from now.
type projectionBase struct {
	year    int
	revenue float64
	ahead   []expectedGrowth
}

func newProjectionBase(reported *IncomeStatementResponse, expected []AnalystEstimatesResponse, now time.Time) (projectionBase, bool) {
	if reported == nil || len(expected) < 2 {
		return projectionBase{}, false
	}
	years := append([]AnalystEstimatesResponse{{Date: reported.Date, RevenueAvg: reported.Revenue}}, expected...)
	first := 0
	for i := range years {
		if end, ok := fiscalYearEnd(years[i].Date); ok && end.Before(now.Add(halfYear)) {
			first = i
		}
	}
	end, ok := fiscalYearEnd(years[first].Date)
	ahead := growthAhead(years[first:])
	if !ok || len(ahead) == 0 {
		return projectionBase{}, false
	}
	return projectionBase{year: end.Year(), revenue: *years[first].RevenueAvg, ahead: ahead}, true
}

// latestAnnual is the newest yearly statement of a symbol, or nil. Analysis
// asks for it on every call, so the answer is kept as long as the other FMP
// answers, also when there is no statement.
func latestAnnual[T any](
	ctx context.Context, s *Service, statement, symbol string,
	fetch func(ctx context.Context, symbol string, limit *int, period *string) ([]T, error),
) *T {
	key := "market:latest-annual:" + statement + ":fmp:" + symbol
	var rows []T
	if !s.Cache.Get(ctx, key, &rows) {
		var err error
		if rows, err = fetch(ctx, symbol, ptr(1), ptr("FY")); err != nil {
			return nil
		}
		if rows = rows[:min(len(rows), 1)]; rows == nil {
			rows = []T{}
		}
		s.Cache.Set(ctx, key, rows, s.Config.FMPTTL)
	}
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}
