package marketdata

import (
	"context"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

// chartMaxGapDays is the most calendar days between neighboring stored bars. A
// provider that answers only recent days leaves the older bars in place, and
// the history job then anchors after the hole, which would draw as a gap, or as
// a cliff after a split inside it.
const chartMaxGapDays = 14

// cachedChart is a daily chart as cached: the series, or the reason FMP does
// not cover the symbol.
type cachedChart struct {
	Series     PriceChartSeries `json:"series"`
	NotCovered bool             `json:"notCovered,omitempty"`
	Reason     string           `json:"reason,omitempty"`
}

// storedChart is the daily chart from the stored closes, from the day from to
// the anchor day: a later bar can hold a price from the middle of a session. ok
// is false when they cannot be used: no verified history (the rule of
// storedBarReturns), an anchor that is too old, a hole, an unusable close, no
// currency, or a source that is switched off. Yahoo's closes need
// ChartYahooCloses. A London symbol needs Yahoo on every close, because Yahoo's
// are in pounds and another provider may send pence.
func (s *Service) storedChart(ctx context.Context, symbol, rng string, from, now time.Time) (PriceChartSeries, bool) {
	if s.Q == nil {
		return PriceChartSeries{}, false
	}
	// The line says why the symbol costs a provider call.
	refused := func(reason string) (PriceChartSeries, bool) {
		s.logger().Info("market.price-chart stored closes not used", "symbol", symbol, "reason", reason)
		return PriceChartSeries{}, false
	}
	today := StartOfDay(now)
	bars, err := s.Q.MarketPriceBarChart(ctx, marketdatadb.MarketPriceBarChartParams{
		InstrumentKey: symbol, FromDate: addYears(today, -5), ToDate: today,
	})
	if err != nil {
		s.logger().Warn("market.price-chart stored bars failed", "symbol", symbol, "error", err)
		return PriceChartSeries{}, false
	}
	if len(bars) == 0 {
		return refused("no stored closes")
	}
	anchors, err := s.Q.MarketHistoryAnchor(ctx, symbol)
	if err != nil {
		s.logger().Warn("market.price-chart anchor failed", "symbol", symbol, "error", err)
		return PriceChartSeries{}, false
	}
	if len(anchors) == 0 {
		return refused("history not verified")
	}
	end := StartOfDay(anchors[0].AnchorDate)
	if end.Before(today.AddDate(0, 0, -barReturnsStaleDays)) {
		return refused("history is too old")
	}
	if i := slices.IndexFunc(bars, func(b marketdatadb.MarketPriceBarChartRow) bool { return StartOfDay(b.Date).After(end) }); i >= 0 {
		bars = bars[:i]
	}
	closes := make([]marketdatadb.MarketPriceBarClosesRow, len(bars))
	for i, b := range bars {
		closes[i] = marketdatadb.MarketPriceBarClosesRow{Date: b.Date, AdjustedClose: b.Close}
	}
	// This also fails without a bar on the anchor day, so bars is not empty below.
	if !anchorAgrees(anchors[0], closes) {
		return refused("history does not match its anchor")
	}
	currency := bars[len(bars)-1].Currency
	if currency == "" {
		return refused("no currency")
	}

	// Every close read is checked, not only those of the range asked for, so
	// that all the ranges of a symbol come from the same source.
	london := strings.HasSuffix(symbol, ".L")
	for i, b := range bars {
		if !usableClose(b.Close) {
			return refused("an unusable close")
		}
		if i > 0 && StartOfDay(b.Date).After(StartOfDay(bars[i-1].Date).AddDate(0, 0, chartMaxGapDays)) {
			return refused("a hole in the history")
		}
		yahoo := b.Provider == ProviderYahoo
		if yahoo && !s.Config.ChartYahooCloses {
			return refused("a source that is switched off")
		}
		if london && !yahoo {
			return refused("a London close that may be in pence")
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
	return PriceChartSeries{Symbol: symbol, Currency: currency, Range: rng, Points: points}, true
}
