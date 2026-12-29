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
var splitRatios = []float64{1.5, 2, 3, 4, 5, 6, 7, 8, 10, 12, 15, 20, 25, 30, 40, 50}

const (
	// minCommon is how many managers must hold the stock in both quarters
	// before a split can be read from their shares.
	minCommon = 10
	// A factor needs at least one in splitShare of those managers to have moved
	// by it, within splitTolerance.
	splitShare     = 5
	splitTolerance = 0.02
	// The price must have moved the opposite way: price ratio times factor
	// stays within these bounds.
	minSplitValue = 0.6
	maxSplitValue = 1.67
)

// SplitFactor is how many shares one share of the previous quarter became by the
// current one, or 1 when there was no split. It needs both a jump in the shares
// many managers hold and a price that moved to match.
func SplitFactor(prev, cur map[string]int64, prevPrice, curPrice float64) float64 {
	if prevPrice <= 0 || curPrice <= 0 {
		return 1
	}
	var factors []float64 // those the price allows
	for _, ratio := range splitRatios {
		for _, k := range [...]float64{ratio, 1 / ratio} {
			if v := curPrice / prevPrice * k; v >= minSplitValue && v <= maxSplitValue {
				factors = append(factors, k)
			}
		}
	}
	if len(factors) == 0 {
		return 1
	}

	common := 0
	hits := make([]int, len(factors))
	for manager, before := range prev {
		after := cur[manager]
		if before <= 0 || after <= 0 {
			continue
		}
		common++
		moved := float64(after) / float64(before)
		for i, k := range factors {
			if math.Abs(moved-k) <= splitTolerance*k {
				hits[i]++
			}
		}
	}
	if common < minCommon {
		return 1
	}

	factor, most := 1.0, 0
	for i, k := range factors {
		if hits[i]*splitShare >= common && hits[i] > most {
			factor, most = k, hits[i]
		}
	}
	return factor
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
