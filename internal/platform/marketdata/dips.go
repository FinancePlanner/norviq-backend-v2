package marketdata

import (
	"slices"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

// DipStatus says whether a reading's distances can be shown.
type DipStatus string

const (
	DipReady DipStatus = "ready"
	// DipStale is a verified history that ends too long ago to be ranked.
	DipStale DipStatus = "stale"
	// DipWaiting is a history the job has not verified, or one that cannot be
	// trusted.
	DipWaiting DipStatus = "waiting"
)

// DipDistances are close/reference - 1 against each reference, as fractions:
// -0.156 is 15.6% below. A figure is nil when the history is not long enough.
type DipDistances struct {
	SMA200, SMA100, SMA50, SMA10, High52W, D1, W1, M1, M3, M6, Y1 *float64
}

// DipReading is where a stock stands against its own stored closes.
type DipReading struct {
	Status   DipStatus
	AsOf     time.Time // zero when waiting
	Close    float64
	Sessions int // closes up to AsOf within the window read
	// Distances and Trend are set only when ready.
	Distances DipDistances
	Trend     []float64 // oldest first, ending on Close
}

// DipLookbackDays is how many days before today the caller must read.
const DipLookbackDays = barReturnsLookbackDays

const (
	// dipTrendSessions is how many closes the small line covers, and
	// dipTrendStep how far apart the ones it keeps are.
	dipTrendSessions = 126
	dipTrendStep     = 3
)

// ComputeDip measures the close on the anchor day against earlier closes.
// bars are ascending by date; those after the anchor day are ignored, as the
// newest one can be unfinished.
func ComputeDip(bars []marketdatadb.MarketPriceBarClosesRow, anchor *marketdatadb.MarketHistoryAnchorRow, today time.Time) DipReading {
	waiting := DipReading{Status: DipWaiting}
	if anchor == nil || !anchorAgrees(*anchor, bars) {
		return waiting
	}
	end := StartOfDay(anchor.AnchorDate)
	for len(bars) > 0 && StartOfDay(bars[len(bars)-1].Date).After(end) {
		bars = bars[:len(bars)-1]
	}
	closes := make([]float64, len(bars))
	for i, b := range bars {
		if !usableClose(b.AdjustedClose) {
			return waiting
		}
		closes[i] = b.AdjustedClose
	}

	last := len(closes) - 1
	r := DipReading{Status: DipReady, AsOf: end, Close: closes[last], Sessions: len(closes)}
	if end.Before(StartOfDay(today).AddDate(0, 0, -barReturnsStaleDays)) {
		r.Status = DipStale
		return r
	}

	from := func(reference float64) *float64 { return ptr(r.Close/reference - 1) }
	average := func(sessions int) *float64 {
		mean := MovingAverageSeries(closes, sessions)[last]
		if mean == nil {
			return nil
		}
		return from(*mean)
	}
	since := func(start time.Time) *float64 {
		i, ok := barAt(bars, start)
		if !ok {
			return nil
		}
		return from(closes[i])
	}
	yearAgo := end.AddDate(-1, 0, 0)
	r.Distances = DipDistances{
		SMA200: average(200),
		SMA100: average(100),
		SMA50:  average(50),
		SMA10:  average(10),
		W1:     since(end.AddDate(0, 0, -7)),
		M1:     since(end.AddDate(0, -1, 0)),
		M3:     since(end.AddDate(0, -3, 0)),
		M6:     since(end.AddDate(0, -6, 0)),
		Y1:     since(yearAgo),
	}
	if last > 0 {
		r.Distances.D1 = from(closes[last-1])
	}
	// The high is of closes, not intraday highs, and only once the history
	// reaches back a year.
	if i, ok := barAt(bars, yearAgo); ok {
		r.Distances.High52W = from(slices.Max(closes[i:]))
	}
	for i := last; i >= 0 && i > last-dipTrendSessions; i -= dipTrendStep {
		r.Trend = append(r.Trend, closes[i])
	}
	slices.Reverse(r.Trend)
	return r
}
