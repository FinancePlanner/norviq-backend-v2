package marketdata

import (
	"context"
	"math"
	"sort"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

const (
	// barReturnsLookbackDays covers the one-year window and its slack.
	barReturnsLookbackDays = 400
	// barReturnsStaleDays is how old the newest stored bar may be. Older than
	// that, the history job has stopped covering the symbol and a return
	// "to date" would be a return to some earlier day.
	barReturnsStaleDays = 7
	// barReturnsSlackDays is how far before a window's start its first bar
	// may lie: a start on a weekend or holiday uses the session before it.
	barReturnsSlackDays = 7
	// anchorTolerance is the history job's: a stored close further than
	// this from its anchor means a split is half written.
	anchorTolerance = 0.005
)

// BarReturns holds period returns computed from stored daily closes, in
// percent points (12.5 means +12.5%). A window is nil when no bar lies at its
// start, or within barReturnsSlackDays before it: a symbol listed five months
// ago has no six-month return, and one is never measured from its first bar.
type BarReturns struct {
	ThreeMonth, SixMonth, YearToDate, OneYear *float64
	// AsOf is the date of the newest bar, the end of every window.
	AsOf time.Time
}

// ComputeBarReturns measures the windows that end at the newest bar. bars are
// ascending by date. ok is false without a usable newest bar, or when it is
// more than barReturnsStaleDays before today.
func ComputeBarReturns(bars []marketdatadb.MarketPriceBarClosesRow, today time.Time) (r BarReturns, ok bool) {
	if len(bars) == 0 {
		return r, false
	}
	last := bars[len(bars)-1]
	end := StartOfDay(last.Date)
	if !usableClose(last.AdjustedClose) || end.Before(StartOfDay(today).AddDate(0, 0, -barReturnsStaleDays)) {
		return r, false
	}
	since := func(start time.Time) *float64 {
		i, ok := barAt(bars, start)
		if !ok {
			return nil
		}
		return ptr((last.AdjustedClose/bars[i].AdjustedClose - 1) * 100)
	}
	r = BarReturns{
		ThreeMonth: since(end.AddDate(0, -3, 0)),
		SixMonth:   since(end.AddDate(0, -6, 0)),
		YearToDate: since(time.Date(end.Year()-1, time.December, 31, 0, 0, 0, 0, time.UTC)),
		OneYear:    since(end.AddDate(-1, 0, 0)),
		AsOf:       end,
	}
	return r, true
}

func usableClose(v float64) bool { return v > 0 && !math.IsInf(v, 0) }

// barAt is the index of the bar a window starting on start is measured from:
// the newest one on that day or up to barReturnsSlackDays before it. ok is
// false without such a bar, or when its close is unusable. bars are ascending
// by date.
func barAt(bars []marketdatadb.MarketPriceBarClosesRow, start time.Time) (int, bool) {
	i := sort.Search(len(bars), func(i int) bool { return StartOfDay(bars[i].Date).After(start) }) - 1
	if i < 0 || StartOfDay(bars[i].Date).Before(start.AddDate(0, 0, -barReturnsSlackDays)) || !usableClose(bars[i].AdjustedClose) {
		return 0, false
	}
	return i, true
}

// storedBarReturns computes returns from the daily bars the history job
// stores. Only a history the job has verified is used, by the rule of the
// Cadence zones job: the job's anchor must exist and match the stored close
// on its day. Bars with no anchor were stored by a one-off request and may be
// partial; a mismatch is a split half written.
func (s *Service) storedBarReturns(ctx context.Context, symbol string) (BarReturns, bool) {
	if s.Q == nil {
		return BarReturns{}, false
	}
	today := StartOfDay(s.now())
	bars, err := s.Q.MarketPriceBarCloses(ctx, marketdatadb.MarketPriceBarClosesParams{
		InstrumentKey: symbol, FromDate: today.AddDate(0, 0, -barReturnsLookbackDays), ToDate: today,
	})
	if err != nil {
		s.logger().Warn("market.returns stored bars failed", "symbol", symbol, "error", err)
		return BarReturns{}, false
	}
	if len(bars) == 0 {
		return BarReturns{}, false
	}
	anchors, err := s.Q.MarketHistoryAnchor(ctx, symbol)
	if err != nil {
		s.logger().Warn("market.returns anchor failed", "symbol", symbol, "error", err)
		return BarReturns{}, false
	}
	if len(anchors) == 0 {
		return BarReturns{}, false
	}
	if !anchorAgrees(anchors[0], bars) {
		s.logger().Warn("market.returns stored history inconsistent", "symbol", symbol)
		return BarReturns{}, false
	}
	return ComputeBarReturns(bars, today)
}

// anchorAgrees reports whether the stored close on the anchor day matches the
// anchor. No bar on that day is a mismatch.
func anchorAgrees(anchor marketdatadb.MarketHistoryAnchorRow, bars []marketdatadb.MarketPriceBarClosesRow) bool {
	key := FormatDateOnly(anchor.AnchorDate)
	for _, b := range bars {
		if FormatDateOnly(b.Date) != key {
			continue
		}
		if anchor.AnchorClose == 0 {
			return true
		}
		return math.Abs(b.AdjustedClose/anchor.AnchorClose-1) <= anchorTolerance
	}
	return false
}
