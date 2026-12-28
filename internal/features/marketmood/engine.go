// Package marketmood scores how fearful or greedy the US stock market is, from
// 0 to 100, once per session, and tells opted-in users when it settles into a
// new band.
//
// The method is ours: five public price inputs, each ranked against its own
// last three years, averaged. It describes the market and predicts nothing.
// It has no link to Cadence, whose zones it never changes.
package marketmood

import (
	"math"
	"slices"
	"time"
)

// RuleVersion changes when the method does; stored readings of an older
// version are then recomputed.
const RuleVersion = 1

const (
	trendDays      = 125
	volatilityDays = 50
	breadthDays    = 50
	returnDays     = 20
	// rankWindow is how many sessions an input is ranked against, the current
	// one included: about three years.
	rankWindow = 756
	// minCaps is how many large caps the breadth input needs on a session.
	minCaps = 120
)

// Band is what a score means.
type Band string

// Bands, from most fearful to most greedy.
const (
	BandExtremeFear  Band = "extreme_fear"
	BandFear         Band = "fear"
	BandNeutral      Band = "neutral"
	BandGreed        Band = "greed"
	BandExtremeGreed Band = "extreme_greed"
)

// BandFor is the band of a rounded score, so the number and the word shown
// next to it never disagree.
func BandFor(score int) Band {
	switch {
	case score < 25:
		return BandExtremeFear
	case score < 45:
		return BandFear
	case score <= 55:
		return BandNeutral
	case score <= 75:
		return BandGreed
	}
	return BandExtremeGreed
}

// Input keys, in display order.
const (
	KeyTrend      = "trend"
	KeyVolatility = "volatility"
	KeyBreadth    = "breadth"
	KeyTreasuries = "treasuries"
	KeyJunk       = "junk"
)

var componentKeys = [...]string{KeyTrend, KeyVolatility, KeyBreadth, KeyTreasuries, KeyJunk}

// Inputs are daily closes keyed by session date (yyyy-MM-dd).
type Inputs struct {
	SP500, VIX, Treasuries, Junk map[string]float64
	// Caps holds one series per large cap.
	Caps []map[string]float64
}

// Component is one input of a reading: its rank from 0 (fear) to 100 (greed),
// and the raw value behind it as a fraction.
type Component struct {
	Key   string  `json:"key"`
	Score int     `json:"score"`
	Value float64 `json:"value"`
}

// Reading is the market's mood at one session's close.
type Reading struct {
	Date       string
	Score      int
	Band       Band
	Components []Component
}

// Compute scores every session that has all five inputs and a full rank
// window behind it, oldest first. Bars after through are ignored: the
// provider sends one for the session in progress.
func Compute(in Inputs, through string) []Reading {
	days := commonDays(in, through)
	breadth := breadthByDay(in.Caps, through)
	sp, vix := pick(in.SP500, days), pick(in.VIX, days)
	bonds, junk := pick(in.Treasuries, days), pick(in.Junk, days)

	var dates []string
	raw := make([][]float64, len(componentKeys))
	for i := trendDays - 1; i < len(days); i++ {
		up, ok := breadth[days[i]]
		if !ok {
			continue
		}
		dates = append(dates, days[i])
		bondReturn := bonds[i]/bonds[i-returnDays] - 1
		for k, v := range [...]float64{
			sp[i]/mean(sp[i-trendDays+1:i+1]) - 1,
			1 - vix[i]/mean(vix[i-volatilityDays+1:i+1]),
			up,
			sp[i]/sp[i-returnDays] - 1 - bondReturn,
			junk[i]/junk[i-returnDays] - 1 - bondReturn,
		} {
			raw[k] = append(raw[k], v)
		}
	}

	var out []Reading
	for i := rankWindow - 1; i < len(dates); i++ {
		r := Reading{Date: dates[i], Components: make([]Component, len(componentKeys))}
		sum := 0.0
		for k, key := range componentKeys {
			rank := rankOfLast(raw[k][i-rankWindow+1 : i+1])
			sum += rank
			r.Components[k] = Component{Key: key, Score: round(rank), Value: raw[k][i]}
		}
		r.Score = round(sum / float64(len(componentKeys)))
		r.Band = BandFor(r.Score)
		out = append(out, r)
	}
	return out
}

// commonDays lists the sessions up to through that all four series have.
func commonDays(in Inputs, through string) []string {
	var days []string
	for d := range in.SP500 {
		if d > through {
			continue
		}
		_, a := in.VIX[d]
		_, b := in.Treasuries[d]
		_, c := in.Junk[d]
		if a && b && c {
			days = append(days, d)
		}
	}
	slices.Sort(days)
	return days
}

// breadthByDay is, per session, the share of large caps that closed above
// their own breadthDays average. Sessions with fewer than minCaps are absent.
func breadthByDay(caps []map[string]float64, through string) map[string]float64 {
	type count struct{ above, total int }
	counts := map[string]*count{}
	for _, c := range caps {
		days := make([]string, 0, len(c))
		for d := range c {
			if d <= through {
				days = append(days, d)
			}
		}
		slices.Sort(days)
		closes := pick(c, days)
		for i := breadthDays - 1; i < len(days); i++ {
			n := counts[days[i]]
			if n == nil {
				n = &count{}
				counts[days[i]] = n
			}
			n.total++
			if closes[i] > mean(closes[i-breadthDays+1:i+1]) {
				n.above++
			}
		}
	}
	out := make(map[string]float64, len(counts))
	for d, n := range counts {
		if n.total >= minCaps {
			out[d] = float64(n.above) / float64(n.total)
		}
	}
	return out
}

func pick(m map[string]float64, days []string) []float64 {
	out := make([]float64, len(days))
	for i, d := range days {
		out[i] = m[d]
	}
	return out
}

func mean(xs []float64) float64 {
	sum := 0.0
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

// rankOfLast is where the last value sits among all of xs, 0 to 100. Equal
// values count half.
func rankOfLast(xs []float64) float64 {
	last := xs[len(xs)-1]
	below, equal := 0, 0
	for _, x := range xs {
		switch {
		case x < last:
			below++
		case x == last:
			equal++
		}
	}
	return 100 * (float64(below) + 0.5*float64(equal)) / float64(len(xs))
}

func round(x float64) int { return int(math.Round(x)) }

// Comparison periods.
const (
	periodPreviousClose = "previous_close"
	periodWeek          = "week"
	periodMonth         = "month"
	periodYear          = "year"
)

// Comparison is an earlier reading shown beside the newest one.
type Comparison struct {
	Period string
	Reading
}

// comparisonSlack is how many days before the date asked for a reading may
// be: enough for a long weekend, not enough to pass off an older one.
const comparisonSlack = 7

// Comparisons returns the previous close and the readings a week, a month and
// a year before the newest of rs (oldest first), each on that calendar date or
// the closest session before it. One without a reading is left out.
func Comparisons(rs []Reading) []Comparison {
	out := []Comparison{}
	if len(rs) < 2 {
		return out
	}
	out = append(out, Comparison{periodPreviousClose, rs[len(rs)-2]})
	newest, err := time.Parse(time.DateOnly, rs[len(rs)-1].Date)
	if err != nil {
		return out
	}
	for _, p := range []struct {
		period string
		at     time.Time
	}{
		{periodWeek, newest.AddDate(0, 0, -7)},
		{periodMonth, monthsBefore(newest, 1)},
		{periodYear, monthsBefore(newest, 12)},
	} {
		on, oldest := p.at.Format(time.DateOnly), p.at.AddDate(0, 0, -comparisonSlack).Format(time.DateOnly)
		for i := len(rs) - 1; i >= 0 && rs[i].Date >= oldest; i-- {
			if rs[i].Date <= on {
				out = append(out, Comparison{p.period, rs[i]})
				break
			}
		}
	}
	return out
}

// monthsBefore is the same day n months earlier, or that month's last day when
// it has no such day: AddDate would turn 31 March into 3 March.
func monthsBefore(d time.Time, n int) time.Time {
	first := time.Date(d.Year(), d.Month()-time.Month(n), 1, 0, 0, 0, 0, d.Location())
	return first.AddDate(0, 0, min(d.Day(), first.AddDate(0, 1, -1).Day())-1)
}

// depth is how far a band is from neutral: negative for fear.
func depth(b Band) int {
	switch b {
	case BandExtremeFear:
		return -2
	case BandFear:
		return -1
	case BandGreed:
		return 1
	case BandExtremeGreed:
		return 2
	case BandNeutral:
	}
	return 0
}

// NextAlert decides whether the newest of rs (oldest first) deserves an alert,
// given the band of the last one ("" for none). The two newest must be one
// session apart and share a band other than neutral, and that band must be on the other side
// from the last alert or deeper than it. Daily band changes run to about 80 a
// year; this gives about 12.
func NextAlert(last Band, rs []Reading) (Band, bool) {
	if len(rs) < 2 {
		return "", false
	}
	band := rs[len(rs)-1].Band
	now, before := depth(band), depth(last)
	if previous := rs[len(rs)-2]; now == 0 || previous.Band != band || previous.Date != sessionBefore(rs[len(rs)-1].Date) {
		return "", false
	}
	if now*before > 0 && now*now <= before*before {
		return "", false
	}
	return band, true
}
