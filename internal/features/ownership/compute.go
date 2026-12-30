// Package ownership describes who holds a US stock and how that changed from
// one quarter to the next, from the SEC's 13F filings.
//
// In the maps here a key is a manager id, a CIK without leading zeros or a
// group key from GroupOf, and the value is the shares it holds. A manager that
// is missing or has no shares does not hold the stock.
package ownership

import (
	"math"
	"slices"
)

// PricePoint is one manager's reported position: its value in dollars and its
// number of shares.
type PricePoint struct {
	Value, Shares int64
}

// MedianPrice is the price per share the filings agree on, or 0 when no row has
// both a value and shares. The median ignores filers that report in the wrong
// unit.
func MedianPrice(rows []PricePoint) float64 {
	prices := make([]float64, 0, len(rows))
	for _, r := range rows {
		if r.Value > 0 && r.Shares > 0 {
			prices = append(prices, float64(r.Value)/float64(r.Shares))
		}
	}
	if len(prices) == 0 {
		return 0
	}
	slices.Sort(prices)
	return medianOf(prices)
}

// medianOf is the median of sorted values, at least one.
func medianOf(sorted []float64) float64 {
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// splitRatios are the split sizes looked for, each also reversed (1:k).
var splitRatios = []float64{
	1.5, 2, 3, 4, 5, 6, 7, 8, 10, 12, 15, 20, 25, 30, 35, 40, 50, 60, 70, 75, 80, 90, 100, 120, 150, 200, 250,
}

const (
	// minCommon is how many managers must hold the stock in both quarters
	// before a split can be read from their shares.
	minCommon = 10
	// splitTolerance is how far from a factor a manager's shares may be.
	splitTolerance = 0.02
	// largeSplit is the smallest factor, also reversed, that largeEvidence is
	// for.
	largeSplit = 4
)

// splitEvidence is what it takes to believe a split factor.
type splitEvidence struct {
	oneIn, least int // of the common managers one in oneIn, and at least so many, moved by it
	// The price must have moved the opposite way: price ratio times factor
	// stays within these bounds.
	minValue, maxValue float64
}

// A small factor is easier to reach by trading, so it needs more than a large
// one. Measured on every stock over two pairs of quarters, a real split of 4 or
// more, either way, has at least 14% of the common managers on the factor, and
// price ratio times factor between 0.23 and 1.55, as shares often fall after a
// reverse split. False ones have 9% of the managers at most.
var (
	smallEvidence = splitEvidence{oneIn: 5, least: 1, minValue: 0.6, maxValue: 1.67}
	largeEvidence = splitEvidence{oneIn: 8, least: 3, minValue: 0.2, maxValue: 3}
)

func evidenceFor(factor float64) splitEvidence {
	if factor >= largeSplit || factor <= 1.0/largeSplit {
		return largeEvidence
	}
	return smallEvidence
}

// SplitFactor is how many shares one share of the previous quarter became by the
// current one, or 1 when there was no split. It needs both a jump in the shares
// many managers hold and a price that moved to match. Of several factors the one
// most managers moved by wins, and then the one that fits the price best.
func SplitFactor(prev, cur map[string]int64, prevPrice, curPrice float64) float64 {
	if prevPrice <= 0 || curPrice <= 0 {
		return 1
	}
	type candidate struct {
		factor, off float64 // off is how far the price is from a perfect match
		splitEvidence
		hits int
	}
	var candidates []candidate // those the price allows
	for _, ratio := range splitRatios {
		for _, k := range [...]float64{ratio, 1 / ratio} {
			e := evidenceFor(k)
			if v := curPrice / prevPrice * k; v >= e.minValue && v <= e.maxValue {
				candidates = append(candidates, candidate{factor: k, off: math.Abs(math.Log(v)), splitEvidence: e})
			}
		}
	}
	if len(candidates) == 0 {
		return 1
	}

	common := 0
	for manager, before := range prev {
		after := cur[manager]
		if before <= 0 || after <= 0 {
			continue
		}
		common++
		moved := float64(after) / float64(before)
		for i := range candidates {
			if c := &candidates[i]; math.Abs(moved-c.factor) <= splitTolerance*c.factor {
				c.hits++
			}
		}
	}
	if common < minCommon {
		return 1
	}

	best := candidate{factor: 1}
	for _, c := range candidates {
		if c.hits < c.least || c.hits*c.oneIn < common {
			continue
		}
		if c.hits > best.hits || (c.hits == best.hits && c.off < best.off) {
			best = c
		}
	}
	return best.factor
}

// Change is how the holdings of one stock moved between two quarters.
type Change struct {
	// Percent is the change in shares held, in percentage points (25.6 is
	// +25.6%), or nil when there were none to compare against.
	Percent *float64
	// Managers that hold more, fewer, newly or no longer.
	Added, Reduced, Opened, Exited int
	// DidNotReport counts previous holders with no filing this quarter.
	DidNotReport int
}

// cashTolerance is the share of a split position that may differ without the
// manager having traded: fractional shares are paid in cash.
const cashTolerance = 0.001

// Compare counts the change from prev to cur among the managers that filed in
// both quarters. prevFiled and curFiled report whether a manager filed at all,
// and split is SplitFactor's result.
func Compare(prev, cur map[string]int64, prevFiled, curFiled func(manager string) bool, split float64) Change {
	var c Change
	var prevTotal, curTotal int64
	for manager, before := range prev {
		if before <= 0 || !prevFiled(manager) {
			continue
		}
		if !curFiled(manager) {
			c.DidNotReport++
			continue
		}
		after := max(cur[manager], 0)
		prevTotal += before
		curTotal += after
		if after == 0 {
			c.Exited++
			continue
		}
		adjusted := float64(before) * split
		tolerance := 0.0
		if split != 1 {
			tolerance = max(1, cashTolerance*adjusted)
		}
		switch diff := float64(after) - adjusted; {
		case diff > tolerance:
			c.Added++
		case diff < -tolerance:
			c.Reduced++
		}
	}
	for manager, after := range cur {
		if after <= 0 || prev[manager] > 0 || !prevFiled(manager) || !curFiled(manager) {
			continue
		}
		c.Opened++
		curTotal += after
	}
	if base := float64(prevTotal) * split; base > 0 {
		percent := (float64(curTotal) - base) / base * 100
		c.Percent = &percent
	}
	return c
}
