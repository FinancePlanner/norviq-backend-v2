package marketdata

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/store/marketdatadb"
)

// dipBars puts one close on each weekday, the last on end.
func dipBars(end time.Time, closes ...float64) []marketdatadb.MarketPriceBarClosesRow {
	out := make([]marketdatadb.MarketPriceBarClosesRow, len(closes))
	for i, d := len(closes)-1, end; i >= 0; d = d.AddDate(0, 0, -1) {
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		out[i] = marketdatadb.MarketPriceBarClosesRow{Date: d, AdjustedClose: closes[i]}
		i--
	}
	return out
}

// dipAnchor is the anchor the history job leaves on the newest bar.
func dipAnchor(bars []marketdatadb.MarketPriceBarClosesRow) *marketdatadb.MarketHistoryAnchorRow {
	last := bars[len(bars)-1]
	return &marketdatadb.MarketHistoryAnchorRow{AnchorDate: last.Date, AnchorClose: last.AdjustedClose}
}

// 18 December 2026 is a Friday.
var dipEnd = rday(2026, 12, 18)

func computeDipAt(bars []marketdatadb.MarketPriceBarClosesRow) DipReading {
	return ComputeDip(bars, dipAnchor(bars), dipEnd)
}

func wantWaiting(t *testing.T, got DipReading) {
	t.Helper()
	if !reflect.DeepEqual(got, DipReading{Status: DipWaiting}) {
		t.Errorf("got %+v, want waiting and nothing else", got)
	}
}

func TestComputeDipAverages(t *testing.T) {
	closes := append(slices.Repeat([]float64{100}, 199), 90)
	r := computeDipAt(dipBars(dipEnd, closes...))
	if r.Status != DipReady || r.Close != 90 || r.Sessions != 200 || !r.AsOf.Equal(dipEnd) {
		t.Fatalf("status %s close %v sessions %d asOf %s", r.Status, r.Close, r.Sessions, r.AsOf)
	}
	d := r.Distances
	// The means of the last 200 and 10 closes are 99.95 and 99.
	if !pctIs(d.SMA200, 90/99.95-1) || !pctIs(d.SMA10, 90/99.0-1) || !pctIs(d.D1, -0.1) {
		t.Errorf("SMA200 %v SMA10 %v D1 %v", pctOf(d.SMA200), pctOf(d.SMA10), pctOf(d.D1))
	}
}

func TestComputeDipShortHistory(t *testing.T) {
	r := computeDipAt(dipBars(dipEnd, slices.Repeat([]float64{100}, 64)...))
	d := r.Distances
	if r.Status != DipReady || r.Sessions != 64 {
		t.Fatalf("status %s sessions %d", r.Status, r.Sessions)
	}
	if d.SMA200 != nil || d.SMA100 != nil || d.M6 != nil || d.Y1 != nil || d.High52W != nil {
		t.Errorf("figures without their history: %+v", d)
	}
	if d.SMA50 == nil || d.SMA10 == nil || d.D1 == nil || d.W1 == nil || d.M1 == nil {
		t.Errorf("figures missing: %+v", d)
	}
}

// W1 and M1 are measured from the close on that calendar day, or the session
// before it.
func TestComputeDipWeekAndMonth(t *testing.T) {
	bars := weekdayBars(rday(2026, 10, 1), dipEnd, func(d time.Time) float64 {
		switch {
		case d.Equal(dipEnd):
			return 120
		case d.After(rday(2026, 12, 11)):
			return 110
		case d.After(rday(2026, 11, 18)):
			return 100
		}
		return 80
	})
	d := computeDipAt(bars).Distances
	if !pctIs(d.W1, 0.2) || !pctIs(d.M1, 0.5) { // from 11 December and 18 November
		t.Errorf("W1 %v M1 %v", pctOf(d.W1), pctOf(d.M1))
	}
}

func TestComputeDipIgnoresBarsAfterTheAnchor(t *testing.T) {
	thursday := rday(2026, 12, 17)
	bars := dipBars(thursday, append(slices.Repeat([]float64{100}, 199), 90)...)
	anchor := dipAnchor(bars)
	want := ComputeDip(bars, anchor, dipEnd)
	for _, after := range []float64{1, 0} {
		more := append(slices.Clone(bars), marketdatadb.MarketPriceBarClosesRow{Date: dipEnd, AdjustedClose: after})
		if got := ComputeDip(more, anchor, dipEnd); !reflect.DeepEqual(got, want) {
			t.Errorf("with a close of %v after the anchor: %+v, want %+v", after, got, want)
		}
	}
}

func TestComputeDipSplitHalfWritten(t *testing.T) {
	bars := dipBars(dipEnd, 100, 100, 50)
	anchor := &marketdatadb.MarketHistoryAnchorRow{AnchorDate: dipEnd, AnchorClose: 100}
	wantWaiting(t, ComputeDip(bars, anchor, dipEnd))
}

func TestComputeDipNoAnchor(t *testing.T) {
	wantWaiting(t, ComputeDip(dipBars(dipEnd, 100, 90), nil, dipEnd))
}

func TestComputeDipNoBarOnAnchorDay(t *testing.T) {
	anchor := &marketdatadb.MarketHistoryAnchorRow{AnchorDate: rday(2026, 12, 19), AnchorClose: 90}
	wantWaiting(t, ComputeDip(dipBars(dipEnd, 100, 90), anchor, rday(2026, 12, 21)))
}

func TestComputeDipStale(t *testing.T) {
	bars := dipBars(dipEnd, slices.Repeat([]float64{100}, 200)...)
	r := ComputeDip(bars, dipAnchor(bars), dipEnd.AddDate(0, 0, 8))
	if r.Status != DipStale || r.Close != 100 || !r.AsOf.Equal(dipEnd) || r.Sessions != 200 {
		t.Errorf("8 days: status %s close %v asOf %s sessions %d", r.Status, r.Close, r.AsOf, r.Sessions)
	}
	if r.Distances != (DipDistances{}) || len(r.Trend) != 0 {
		t.Errorf("8 days: distances %+v trend %v", r.Distances, r.Trend)
	}
	if r := ComputeDip(bars, dipAnchor(bars), dipEnd.AddDate(0, 0, 7)); r.Status != DipReady {
		t.Errorf("7 days: status %s", r.Status)
	}
}

func TestComputeDipHighIsACloseWithinTheYear(t *testing.T) {
	bars := dipBars(dipEnd, append(slices.Repeat([]float64{100}, 320), 150)...)
	set := func(day time.Time, v float64) {
		for i := range bars {
			if bars[i].Date.Equal(day) {
				bars[i].AdjustedClose = v
				return
			}
		}
		t.Fatalf("no bar on %s", day)
	}
	set(rday(2025, 10, 17), 500) // fourteen months ago
	set(rday(2026, 7, 17), 200)  // five months ago
	if got := computeDipAt(bars).Distances.High52W; !pctIs(got, -0.25) {
		t.Errorf("high %v, want -0.25", pctOf(got))
	}
}

func TestComputeDipBadClose(t *testing.T) {
	for _, bad := range []float64{0, -1, math.Inf(1), math.NaN()} {
		wantWaiting(t, computeDipAt(dipBars(dipEnd, 100, bad, 100)))
	}
}

func TestComputeDipTrend(t *testing.T) {
	closes := make([]float64, 300)
	for i := range closes {
		closes[i] = float64(i + 1)
	}
	r := computeDipAt(dipBars(dipEnd, closes...))
	var want []float64
	for v := 177.0; v <= 300; v += 3 {
		want = append(want, v)
	}
	if len(want) != 42 || !slices.Equal(r.Trend, want) {
		t.Errorf("trend %v, want %v", r.Trend, want)
	}
	if got := computeDipAt(dipBars(dipEnd, 1, 2, 3, 4, 5)).Trend; !slices.Equal(got, []float64{2, 5}) {
		t.Errorf("short trend %v, want [2 5]", got)
	}
}

func TestComputeDipMatchesBarReturns(t *testing.T) {
	bars := weekdayBars(rday(2025, 11, 3), dipEnd, stepClose)
	r, ok := ComputeBarReturns(bars, dipEnd)
	if !ok {
		t.Fatal("no returns")
	}
	d := computeDipAt(bars).Distances
	for name, w := range map[string]struct{ dip, returns *float64 }{
		"3M": {d.M3, r.ThreeMonth}, "6M": {d.M6, r.SixMonth}, "1Y": {d.Y1, r.OneYear},
	} {
		if w.dip == nil || w.returns == nil || !pctIs(ptr(*w.dip*100), *w.returns) {
			t.Errorf("%s: dip %v, returns %v", name, pctOf(w.dip), pctOf(w.returns))
		}
	}
}
