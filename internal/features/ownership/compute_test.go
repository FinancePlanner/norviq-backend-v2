package ownership

import (
	"math"
	"slices"
	"strconv"
	"testing"
)

func TestMedianPriceIgnoresWrongUnit(t *testing.T) {
	var rows []PricePoint
	for range 10 {
		rows = append(rows, PricePoint{Value: 22_100, Shares: 1000})
	}
	// Value in thousands of dollars instead of dollars.
	rows = append(rows, PricePoint{Value: 22, Shares: 1000}, PricePoint{Value: 221, Shares: 10_000})
	if got := MedianPrice(rows); got != 22.10 {
		t.Errorf("MedianPrice = %v, want 22.10", got)
	}
}

func TestMedianPrice(t *testing.T) {
	for name, tc := range map[string]struct {
		rows []PricePoint
		want float64
	}{
		"no rows":        {nil, 0},
		"none usable":    {[]PricePoint{{Value: 10}, {Shares: 10}, {Value: -10, Shares: 1}, {Value: 10, Shares: -1}}, 0},
		"even count":     {[]PricePoint{{Value: 40, Shares: 1}, {Value: 10, Shares: 1}, {Value: 30, Shares: 1}, {Value: 20, Shares: 1}}, 25},
		"skips unusable": {[]PricePoint{{Shares: 5}, {Value: 30, Shares: 1}, {Value: 5}}, 30},
	} {
		if got := MedianPrice(tc.rows); got != tc.want {
			t.Errorf("%s: MedianPrice = %v, want %v", name, got, tc.want)
		}
	}
}

// before is what each manager holds first: a whole number of shares after a
// split of any size used here.
const before = 1200

// quarters builds n managers. The first hits of them hold factor times as many
// shares in the second quarter, the rest are unchanged.
func quarters(n, hits int, factor float64) (prev, cur map[string]int64) {
	prev, cur = map[string]int64{}, map[string]int64{}
	for i := range n {
		m := strconv.Itoa(i)
		prev[m], cur[m] = before, before
		if i < hits {
			cur[m] = int64(math.Round(before * factor))
		}
	}
	return prev, cur
}

func TestSplitFactor(t *testing.T) {
	for name, tc := range map[string]struct {
		holders, hits       int
		moved               float64 // cur/prev of the hits
		prevPrice, curPrice float64
		want                float64
	}{
		"4:1, CrowdStrike Q3 2026":      {100, 31, 4, 100, 34.7, 4},
		"3:2, StoneX":                   {100, 26, 1.5, 100, 54.5, 1.5},
		"1:4 reverse":                   {100, 30, 0.25, 10, 40, 0.25},
		"9 common holders":              {9, 9, 4, 100, 25, 1},
		"10 common holders":             {10, 10, 4, 100, 25, 4},
		"20% on 3:1":                    {100, 20, 3, 100, 33, 3},
		"19% on 3:1":                    {100, 19, 3, 100, 33, 1},
		"15% on 3:1":                    {100, 15, 3, 100, 33, 1},
		"1:3, price fell by half":       {10, 6, 1.0 / 3, 0.82, 1.27, 1},
		"3:1, price up by 70%":          {100, 30, 3, 100, 57, 1},
		"within 2% of the factor":       {100, 30, 4.07, 100, 25, 4},
		"outside 2% of the factor":      {100, 30, 4.1, 100, 25, 1},
		"within 2% of a reverse factor": {100, 30, 0.2525, 10, 40, 0.25},

		// Large factors have wider limits.
		"1:15, MicroVision, price fell":  {46, 12, 1.0 / 15, 0.327, 1.5, 1.0 / 15},
		"1:80, Gossamer Bio":             {66, 14, 1.0 / 80, 0.165, 11.85, 1.0 / 80},
		"1:20 with 17%, Alight":          {99, 17, 1.0 / 20, 0.56, 8.92, 1.0 / 20},
		"20:1, price fell by half, KORU": {18, 4, 20, 781.35, 20.02, 20},
		"1:4 with 9%":                    {100, 9, 0.25, 10, 40, 1},
		"4:1 with one in eight":          {80, 10, 4, 100, 25, 4},
		"4:1 with fewer":                 {80, 9, 4, 100, 25, 1},
		"1:4 with one in eight":          {80, 10, 0.25, 10, 40, 0.25},
		"2 managers of 10":               {10, 2, 0.1, 1, 10, 1},
		"3 managers of 10":               {10, 3, 0.1, 1, 10, 0.1},
		"20:1, price down to a fifth":    {100, 24, 20, 100, 1.05, 20},
		"20:1, price below a fifth":      {100, 24, 20, 100, 0.95, 1},
		"20:1, price up to threefold":    {100, 24, 20, 100, 14.9, 20},
		"20:1, price above threefold":    {100, 24, 20, 100, 15.1, 1},

		"no previous price":       {100, 30, 4, 0, 25, 1},
		"negative previous price": {100, 30, 4, -100, 25, 1},
		"no current price":        {100, 30, 4, 100, 0, 1},
	} {
		prev, cur := quarters(tc.holders, tc.hits, tc.moved)
		if got := SplitFactor(prev, cur, tc.prevPrice, tc.curPrice); got != tc.want {
			t.Errorf("%s: SplitFactor = %v, want %v", name, got, tc.want)
		}
	}
}

func TestSplitFactorCountsOnlyCommonHolders(t *testing.T) {
	prev, cur := quarters(10, 3, 4)
	for i := range 100 {
		prev["sold"+strconv.Itoa(i)] = before
		cur["new"+strconv.Itoa(i)] = before
		prev["zero"+strconv.Itoa(i)], cur["zero"+strconv.Itoa(i)] = before, 0
	}
	if got := SplitFactor(prev, cur, 100, 25); got != 4 {
		t.Errorf("SplitFactor = %v, want 4", got)
	}
}

func TestSplitFactorTakesTheMostCommon(t *testing.T) {
	prev, cur := quarters(100, 25, 2)
	for i := 25; i < 65; i++ {
		cur[strconv.Itoa(i)] = 3 * before
	}
	// The price allows both 2 and 3.
	if got := SplitFactor(prev, cur, 100, 40); got != 3 {
		t.Errorf("SplitFactor = %v, want 3", got)
	}
}

// As many managers moved by 4 as by 5, so the price decides.
func TestSplitFactorTie(t *testing.T) {
	prev, cur := quarters(60, 20, 4)
	for i := 20; i < 40; i++ {
		cur[strconv.Itoa(i)] = 5 * before
	}
	for price, want := range map[float64]float64{24: 4, 21: 5} {
		if got := SplitFactor(prev, cur, 100, price); got != want {
			t.Errorf("price %v: SplitFactor = %v, want %v", price, got, want)
		}
	}
	cur["20"] = before // no tie anymore
	if got := SplitFactor(prev, cur, 100, 21); got != 4 {
		t.Errorf("SplitFactor = %v, want 4", got)
	}
}

func TestSplitRatios(t *testing.T) {
	for _, ratio := range []float64{35, 60, 70, 75, 80, 90, 100, 120, 150, 200, 250} {
		prev, cur := map[string]int64{}, map[string]int64{}
		for i := range 10 {
			prev[strconv.Itoa(i)], cur[strconv.Itoa(i)] = 1_000_000, int64(1_000_000/ratio)
		}
		if got := SplitFactor(prev, cur, 1, ratio); got != 1/ratio {
			t.Errorf("1:%v: SplitFactor = %v", ratio, got)
		}
	}
}

// except reports that every manager filed apart from the ones named.
func except(missing ...string) func(string) bool {
	return func(m string) bool { return !slices.Contains(missing, m) }
}

func checkChange(t *testing.T, got, want Change) {
	t.Helper()
	switch {
	case (got.Percent == nil) != (want.Percent == nil):
		t.Errorf("Percent = %v, want %v", got.Percent, want.Percent)
	case got.Percent != nil && math.Abs(*got.Percent-*want.Percent) > 1e-9:
		t.Errorf("Percent = %v, want %v", *got.Percent, *want.Percent)
	}
	got.Percent, want.Percent = nil, nil
	if got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
}

func pct(v float64) *float64 { return &v }

func TestCompareCountsOnlyBothQuarters(t *testing.T) {
	prev := map[string]int64{"stays": 200, "silent": 500, "left": 100}
	cur := map[string]int64{"stays": 350, "first": 900, "opened": 25}
	got := Compare(prev, cur, except("first"), except("silent"), 1)
	// 300 shares before, 375 after, among the managers that filed both times.
	checkChange(t, got, Change{Percent: pct(25), Added: 1, Opened: 1, Exited: 1, DidNotReport: 1})
}

func TestCompareHolding(t *testing.T) {
	prev := map[string]int64{"less": 100, "one more": 100, "same": 100, "sold": 100, "zero before": 0}
	cur := map[string]int64{"less": 99, "one more": 101, "same": 100, "sold": 0, "zero before": 100, "zero both": 0}
	got := Compare(prev, cur, except(), except(), 1)
	checkChange(t, got, Change{Percent: pct(0), Added: 1, Reduced: 1, Opened: 1, Exited: 1})
}

func TestCompareWithoutPreviousFiling(t *testing.T) {
	// A manager with no filing last quarter is in no count, whatever it holds.
	prev := map[string]int64{"x": 100, "y": 100}
	got := Compare(prev, map[string]int64{"x": 200}, except("x", "y"), except("y"), 1)
	checkChange(t, got, Change{})
}

func TestCompareAppliesSplit(t *testing.T) {
	got := Compare(map[string]int64{"a": 100}, map[string]int64{"a": 400}, except(), except(), 4)
	checkChange(t, got, Change{Percent: pct(0)})
}

func TestCompareSplitAllowsCashForFractions(t *testing.T) {
	// 3:2. 101 shares become 151.5, paid as 151 and cash; 100000 become 150000,
	// where 0.1% is 150 shares.
	prev := map[string]int64{"odd": 101, "within": 100_000, "above": 100_000, "below": 100_000, "new": 0, "gone": 1}
	cur := map[string]int64{"odd": 151, "within": 150_150, "above": 150_151, "below": 149_849, "new": 1}
	got := Compare(prev, cur, except(), except(), 1.5)
	if got.Added != 1 || got.Reduced != 1 || got.Opened != 1 || got.Exited != 1 {
		t.Errorf("counts = %+v, want one each of added, reduced, opened, exited", got)
	}
}

func TestCompareReverseSplit(t *testing.T) {
	prev := map[string]int64{"a": 400, "b": 400}
	cur := map[string]int64{"a": 100, "b": 150}
	got := Compare(prev, cur, except(), except(), 0.25)
	checkChange(t, got, Change{Percent: pct(25), Added: 1})
}

func TestCompareNoBase(t *testing.T) {
	prev := map[string]int64{"silent": 100}
	cur := map[string]int64{"first": 100, "opened": 100}
	got := Compare(prev, cur, except("first"), except("silent"), 1)
	checkChange(t, got, Change{Opened: 1, DidNotReport: 1})
}
