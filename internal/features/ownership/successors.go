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
)

// codeAtPeriod is a code in one period.
type codeAtPeriod struct{ period, code int }

// joinSuccessors gives a stock back the code it had under another issuer, and
// counts the codes joined. It is for what joinRetired left.
//
// The old code is one OpenFIGI does not know. Its filers went, between two
// periods, to the one code of a stock that has nearly the same holders with
// nearly the same shares, or all the same multiple of them.
func (d *dataset) joinSuccessors(ctx context.Context, found map[string]Security, of []int32) (int, error) {
	held, err := d.movedHoldings(ctx, found, of)
	if err != nil || len(held) == 0 {
		return 0, err
	}
	joined := 0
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
		next, previous := map[int][]int{}, map[int][]int{} // the codes that fit each one
		for _, b := range before {
			for _, a := range after {
				if d.sameHolders(p, held[codeAtPeriod{p + 1, b}], held[codeAtPeriod{p, a}]) {
					next[b], previous[a] = append(next[b], a), append(previous[a], b)
				}
			}
		}
		for _, b := range before {
			if len(next[b]) != 1 || len(previous[next[b][0]]) != 1 {
				continue
			}
			// A stock that has a past already must not get a second one.
			a := next[b][0]
			if few(past[of[a]], newer[a].filers) {
				of[b] = of[a]
				joined++
			}
		}
	}
	return joined, nil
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

// sameHolders reports whether a code's holders before period p and another's in
// it are the same managers, with shares that moved alike. Only managers that
// filed for both periods count.
func (d *dataset) sameHolders(p int, before, after map[uint32]int64) bool {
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
		return false
	}
	slices.Sort(ratios)
	median, near := medianOf(ratios), 0
	for _, r := range ratios {
		if math.Abs(r/median-1) <= nearMedian {
			near++
		}
	}
	return float64(near) >= minNearMedian*shared
}
