package marketdata

import (
	"context"
	"strings"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

// chartLookbackSlackDays is read beyond five years, so the history's anchor day
// is in the set even for the longest range.
const chartLookbackSlackDays = 30

// chartMaxGapDays is the most calendar days between neighboring stored bars.
// Bars can be written without moving the anchor, so a symbol the history job
// dropped can have an old anchor, a hole and then fresh bars, which would draw
// as a gap, or as a cliff after a split inside the hole.
const chartMaxGapDays = 14

// cachedChart is a daily chart as cached: the series, or the reason FMP does
// not cover the symbol.
type cachedChart struct {
	Series     PriceChartSeries `json:"series"`
	NotCovered bool             `json:"notCovered,omitempty"`
	Reason     string           `json:"reason,omitempty"`
}

// storedChart is the daily chart from the stored closes, starting on from. ok
// is false when they cannot be used: no verified history (the rule of
// storedBarReturns), a newest close that is too old, a hole, an unusable
// close, no currency, or a source the chart may not show. Yahoo's closes need ChartYahooCloses. A London
// symbol needs Yahoo on every close, because Yahoo's are in pounds and another
// provider may send pence.
func (s *Service) storedChart(ctx context.Context, symbol, rng string, from, now time.Time) (PriceChartSeries, bool) {
	if s.Q == nil {
		return PriceChartSeries{}, false
	}
	today := StartOfDay(now)
	bars, err := s.Q.MarketPriceBarChart(ctx, marketdatadb.MarketPriceBarChartParams{
		InstrumentKey: symbol, FromDate: addYears(today, -5).AddDate(0, 0, -chartLookbackSlackDays), ToDate: today,
	})
	if err != nil {
		s.logger().Warn("market.price-chart stored bars failed", "symbol", symbol, "error", err)
		return PriceChartSeries{}, false
	}
	if len(bars) == 0 {
		return PriceChartSeries{}, false
	}
	newest := bars[len(bars)-1]
	if newest.Currency == "" || StartOfDay(newest.Date).Before(today.AddDate(0, 0, -barReturnsStaleDays)) {
		return PriceChartSeries{}, false
	}
	anchors, err := s.Q.MarketHistoryAnchor(ctx, symbol)
	if err != nil {
		s.logger().Warn("market.price-chart anchor failed", "symbol", symbol, "error", err)
		return PriceChartSeries{}, false
	}
	if len(anchors) == 0 {
		return PriceChartSeries{}, false
	}
	closes := make([]marketdatadb.MarketPriceBarClosesRow, len(bars))
	for i, b := range bars {
		closes[i] = marketdatadb.MarketPriceBarClosesRow{Date: b.Date, AdjustedClose: b.Close}
	}
	if !anchorAgrees(anchors[0], closes) {
		s.logger().Warn("market.price-chart stored history inconsistent", "symbol", symbol)
		return PriceChartSeries{}, false
	}

	// Every close read is checked, not only those of the range asked for, so
	// that all the ranges of a symbol come from the same source.
	london := strings.HasSuffix(symbol, ".L")
	for i, b := range bars {
		if !usableClose(b.Close) {
			return PriceChartSeries{}, false
		}
		if i > 0 && StartOfDay(b.Date).After(StartOfDay(bars[i-1].Date).AddDate(0, 0, chartMaxGapDays)) {
			return PriceChartSeries{}, false
		}
		yahoo := b.Provider == ProviderYahoo
		if (yahoo && !s.Config.ChartYahooCloses) || (london && !yahoo) {
			return PriceChartSeries{}, false
		}
	}

	first := StartOfDay(from)
	points := make([]PriceChartPoint, 0, len(bars))
	for _, b := range bars {
		if StartOfDay(b.Date).Before(first) {
			continue
		}
		// The other price columns repeat the close, so no point has a range.
		points = append(points, PriceChartPoint{Date: FormatDateOnly(b.Date), Close: b.Close, Volume: floatToIntPtr(b.Volume)})
	}
	return PriceChartSeries{Symbol: symbol, Currency: newest.Currency, Range: rng, Points: points}, true
}
