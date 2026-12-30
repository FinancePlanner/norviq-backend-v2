package ownership

import (
	"context"
	"math"
	"slices"

	"norviq-api/internal/platform/edgar/thirteenf"
)

// When a company moves under a new parent, its new code has another
// issuer, so only its holders tell that it is the same stock. In the filings
// for June and September 2026, where at least half of each code's holders held
// the other, true successors have 28% or more of these managers near the median
// ratio of new to old shares, and other pairs 17% or less, but for one with 23%.
const (
	minSuccessorFilers = 50   // fewer agree by chance
	minHoldersShared   = 0.5  // of either code's holders
	minNearMedian      = 0.25 // of the shared holders
	nearMedian         = 0.05 // how far from the median ratio is near

	// How far the ratio of a manager that did not trade can be from the others'
	// when its holding is small, and when it is not.
	aboutRatio = 0.005
	sameRatio  = 0.0005
)

// codeAtPeriod is a code in one period.
type codeAtPeriod struct{ period, code int }

// stockAtPeriod is a stock in the quarter that ends a period.
type stockAtPeriod struct {
	period int
	stock  int32
}

// joinSuccessors gives a stock back the code it had under another issuer. It is
// for what joinRetired left. ratios has an entry for each code joined: how many
// new shares an old one became, by the stock and the period it did so in.
//
// The old code is one OpenFIGI does not know. Its filers went, between two
// periods, to the one code of a stock that has nearly the same holders with
// nearly the same shares, or all the same multiple of them.
func (d *dataset) joinSuccessors(ctx context.Context, found map[string]Security, of []int32) (ratios map[stockAtPeriod]float64, err error) {
	held, err := d.movedHoldings(ctx, found, of)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	ratios = map[stockAtPeriod]float64{}
	for p := range len(d.counts) - 1 { // the newest change counts
		older, newer := d.counts[p+1], d.counts[p]
		var before, after []int
		past := map[int32]uint32{} // each stock's filers in the older period
		for i := range d.codes {
			switch {
			case of[i] >= 0:
				past[of[i]] += older[i].filers
				if left(newer[i], older[i], minSuccessorFilers) {
					after = append(after, i)
				}
			case d.unknown(i, found) && left(older[i], newer[i], minSuccessorFilers):
				before = append(before, i)
			}
		}
		type fit struct {
			code  int
			ratio float64
		}
		next, previous := map[int][]fit{}, map[int]int{} // what fits an old code, and how many fit a new one
		for _, b := range before {
			for _, a := range after {
				shared := d.sharedHolders(p, held[codeAtPeriod{p + 1, b}], held[codeAtPeriod{p, a}])
				if len(shared) > 0 {
					next[b] = append(next[b], fit{a, commonRatio(shared)})
					previous[a]++
				}
			}
		}
		for _, b := range before {
			if len(next[b]) != 1 || previous[next[b][0].code] != 1 {
				continue
			}
			// A stock that has a past already must not get a second one, also when
			// it has two new codes.
			a := next[b][0]
			at := stockAtPeriod{p, of[a.code]}
			if _, joined := ratios[at]; !joined && few(past[at.stock], newer[a.code].filers) {
				of[b] = at.stock
				ratios[at] = a.ratio
			}
		}
	}
	return ratios, nil
}

// movedHoldings reads, once, the shares each key held of every code that could
// be a stock's old or new one, in the periods before and after.
func (d *dataset) movedHoldings(ctx context.Context, found map[string]Security, of []int32) (map[codeAtPeriod]map[uint32]int64, error) {
	held := map[codeAtPeriod]map[uint32]int64{}
	for p := range len(d.counts) - 1 {
		older, newer := d.counts[p+1], d.counts[p]
		for i := range d.codes {
			unknown := d.unknown(i, found)
			if unknown && left(older[i], newer[i], minSuccessorFilers) {
				held[codeAtPeriod{p + 1, i}] = map[uint32]int64{}
			}
			// An unknown one may turn out to be a stock's in a newer period.
			if (unknown || of[i] >= 0) && left(newer[i], older[i], minSuccessorFilers) {
				held[codeAtPeriod{p, i}] = map[uint32]int64{}
			}
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	for file := range d.files {
		err := d.rows(ctx, file, func(filing) bool { return true }, func(f filing, r *thirteenf.Row) {
			if shares, ok := held[codeAtPeriod{f.period, int(d.codeAt[r.CUSIP])}]; ok {
				shares[d.managers[f.manager]] += r.Shares
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return held, nil
}

// sharedHolders is, sorted, new to old shares of the managers that held one code
// before period p and another in it. It is empty unless these are most of both
// codes' holders, with shares that moved alike. Only managers that filed for
// both periods count.
func (d *dataset) sharedHolders(p int, before, after map[uint32]int64) []float64 {
	filedBoth := func(key uint32) bool { return d.filed[p][key] && d.filed[p+1][key] }
	var held, holds int
	var ratios []float64
	for key, shares := range before {
		if !filedBoth(key) {
			continue
		}
		held++
		if now := after[key]; now > 0 {
			ratios = append(ratios, float64(now)/float64(shares))
		}
	}
	for key := range after {
		if filedBoth(key) {
			holds++
		}
	}
	shared := float64(len(ratios))
	if shared == 0 || shared < minHoldersShared*float64(held) || shared < minHoldersShared*float64(holds) {
		return nil
	}
	slices.Sort(ratios)
	median, near := medianOf(ratios), 0
	for _, r := range ratios {
		if math.Abs(r/median-1) <= nearMedian {
			near++
		}
	}
	if float64(near) < minNearMedian*shared {
		return nil
	}
	return ratios
}

// commonRatio is the ratio most managers moved by, from sorted ones: those that
// did not trade. Unlike a split's it can be any number, as a new parent's shares
// are worth what the companies agree on. It is made 1, or a split's, only when
// so close that a manager without a trade is within what Compare allows for cash
// at a split. At 1 Compare allows nothing: there only the very same number of
// shares counts as no trade.
func commonRatio(sorted []float64) float64 {
	// First where they are, then the ones that agree: others there traded a
	// little. Small holdings are rounded to whole shares, so no single one is
	// taken for all.
	ratio := medianOf(densest(densest(sorted, aboutRatio), sameRatio))
	if math.Abs(ratio-1) <= cashTolerance {
		return 1
	}
	for _, known := range splitRatios {
		for _, k := range [...]float64{known, 1 / known} {
			if math.Abs(ratio/k-1) <= cashTolerance {
				return k
			}
		}
	}
	return ratio
}

// densest is the most values that lie around one of them, up to width of it to
// either side. Of several such, it is the one nearest 1.
func densest(sorted []float64, width float64) []float64 {
	var most []float64
	nearest := math.Inf(1)
	first, end := 0, 0
	for _, r := range sorted {
		for sorted[first] < r*(1-width) {
			first++
		}
		for end < len(sorted) && sorted[end] <= r*(1+width) {
			end++
		}
		off := math.Abs(math.Log(r))
		if n := end - first; n > len(most) || (n == len(most) && off < nearest) {
			most, nearest = sorted[first:end], off
		}
	}
	return most
}
