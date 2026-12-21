package cadence

import (
	"math"
	"sort"
	"strings"
	"time"
)

// Lens is what leads a zone: the price against its own trend, or against the
// company's own multiples.
type Lens string

const (
	LensTrend     Lens = "trend"
	LensValuation Lens = "valuation"
)

// ParseLens reads CADENCE_ZONE_LENS. Blank means trend; an unknown value is
// trend too, with ok false.
func ParseLens(raw string) (l Lens, ok bool) {
	switch Lens(strings.ToLower(strings.TrimSpace(raw))) {
	case "", LensTrend:
		return LensTrend, true
	case LensValuation:
		return LensValuation, true
	}
	return LensTrend, false
}

// Metric is one valuation multiple.
type Metric string

const (
	MetricPE       Metric = "pe"
	MetricPS       Metric = "ps"
	MetricPFCF     Metric = "pfcf"
	MetricEVEBITDA Metric = "evEbitda"
)

// AllMetrics lists the multiples in display order.
func AllMetrics() []Metric {
	return []Metric{MetricPE, MetricPS, MetricPFCF, MetricEVEBITDA}
}

// Ratio is one reported quarterly multiple. A value of zero or less means the
// multiple is undefined that quarter (a loss, negative free cash flow).
type Ratio struct {
	QuarterEnd time.Time
	Value      float64
}

// MultipleStatus says what a multiple contributes to the blend.
type MultipleStatus string

const (
	// MultipleValid has a rank.
	MultipleValid MultipleStatus = "valid"
	// MultipleUndefined used to exist; it counts as most expensive.
	MultipleUndefined MultipleStatus = "undefined"
	// MultipleUnavailable never existed, or has too little history to rank.
	MultipleUnavailable MultipleStatus = "unavailable"
)

// Multiple is one multiple at a month end, ranked in its own history.
type Multiple struct {
	Metric     Metric
	Status     MultipleStatus
	Value      *float64 // close / driver
	Median     *float64 // of the ranking window
	Percentile *float64 // 0..1; 1 when undefined
	QuarterEnd *time.Time

	driver float64
	window []float64
}

// Valuation is the blend of a month's multiples.
type Valuation struct {
	PeriodEnd  time.Time
	AsOf       time.Time
	Percentile *float64 // nil with fewer than two valid multiples
	Zone       Zone     // ZoneInsufficient when Percentile is nil
	Disagree   bool
	Multiples  []Multiple // AllMetrics order
}

const (
	quarterKnownDays   = 60
	quarterExpiresDays = 270
	quarterCloseDays   = 7 // how far before the quarter end its close may lie
	valuationYears     = 10
	valuationSamples   = 60
	minValidMultiples  = 2
	disagreeSpread     = 0.5
)

// quarter is a reported multiple turned into a per-share driver: the close at
// the quarter end divided by the ratio. driver is 0 when the ratio is
// undefined.
type quarter struct {
	end    time.Time
	driver float64
}

// quartersOf derives drivers, ascending. They come from the stored closes on
// every run, because a split rewrites those. A quarter with a valid ratio but
// no close near its end says nothing and is left out.
func quartersOf(bars []Bar, ratios []Ratio) []quarter {
	rs := append([]Ratio(nil), ratios...)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].QuarterEnd.Before(rs[j].QuarterEnd) })
	var out []quarter
	for _, r := range rs {
		q := quarter{end: utcDay(r.QuarterEnd)}
		if math.IsNaN(r.Value) || math.IsInf(r.Value, 0) {
			continue
		}
		if r.Value > 0 {
			i := sort.Search(len(bars), func(i int) bool { return bars[i].Date.After(q.end) }) - 1
			if i < 0 || bars[i].Date.Before(q.end.AddDate(0, 0, -quarterCloseDays)) {
				continue
			}
			q.driver = bars[i].Close / r.Value
		}
		if n := len(out); n > 0 && out[n-1].end.Equal(q.end) {
			out[n-1] = q
			continue
		}
		out = append(out, q)
	}
	return out
}

// quarterAt returns the newest quarter known at t, and whether it still
// counts. Nothing is known until 60 days after a quarter ends.
func quarterAt(qs []quarter, t time.Time) (q *quarter, fresh bool) {
	known := t.AddDate(0, 0, -quarterKnownDays)
	i := sort.Search(len(qs), func(i int) bool { return qs[i].end.After(known) }) - 1
	if i < 0 {
		return nil, false
	}
	return &qs[i], !qs[i].end.Before(t.AddDate(0, 0, -quarterExpiresDays))
}

// multipleAt is price / driver, rounded to ten significant digits so that a
// split, which rescales both, cannot turn a tie into a difference.
func multipleAt(price, driver float64) float64 {
	v := price / driver
	if v == 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return v
	}
	scale := math.Pow(10, 9-math.Floor(math.Log10(math.Abs(v))))
	return math.Round(v*scale) / scale
}

// ComputeValuation returns one Valuation per month-end sample, ascending.
// Every value is point-in-time: a month uses only quarters known by then, and
// is ranked only against earlier months of the last 10 years.
func ComputeValuation(daily []Bar, ratios map[Metric][]Ratio, r RuleSet, now time.Time) []Valuation {
	sp, _ := specFor(TimeframeMonth)
	today := utcDay(now)
	bars := cleanBars(daily, today)
	samples := buildSamples(bars, sp, today)
	out := make([]Valuation, len(samples))
	for i, s := range samples {
		_, end := monthPeriod(s.date)
		out[i] = Valuation{PeriodEnd: end, AsOf: s.date, Zone: ZoneInsufficient}
	}
	for _, m := range AllMetrics() {
		qs := quartersOf(bars, ratios[m])
		values := make([]*float64, len(samples))
		for i, s := range samples {
			x := Multiple{Metric: m, Status: MultipleUnavailable}
			q, fresh := quarterAt(qs, s.date)
			if q != nil {
				end := q.end
				x.QuarterEnd = &end
				if fresh && q.driver > 0 {
					x.driver = q.driver
					x.Value = ptr(multipleAt(s.close, q.driver))
					values[i] = x.Value
				}
			}
			x.window = valuationWindow(samples, values, i)
			if len(x.window) > 0 {
				x.Median = ptr(median(x.window))
			}
			switch {
			case x.Value != nil && len(x.window) >= valuationSamples:
				x.Status = MultipleValid
				x.Percentile = ptr(percentileRank(x.window, *x.Value))
			case x.Value == nil && len(x.window) > 0:
				x.Status = MultipleUndefined
				x.Percentile = ptr(1.0)
			}
			out[i].Multiples = append(out[i].Multiples, x)
		}
	}
	for i := range out {
		v := &out[i]
		ranks, ok := v.ranks()
		if !ok {
			continue
		}
		v.Percentile = ptr(median(ranks))
		v.Zone = ZoneFor(*v.Percentile, r)
		sort.Float64s(ranks)
		v.Disagree = ranks[len(ranks)-1]-ranks[0] >= disagreeSpread-1e-9
	}
	return out
}

// ranks returns the ranks that enter the blend; ok is false with fewer than
// two valid multiples.
func (v Valuation) ranks() (ranks []float64, ok bool) {
	valid := 0
	for _, m := range v.Multiples {
		if m.Percentile == nil {
			continue
		}
		if m.Status == MultipleValid {
			valid++
		}
		ranks = append(ranks, *m.Percentile)
	}
	return ranks, valid >= minValidMultiples
}

// hasMultiples reports whether any multiple has a value or used to have one.
func (v Valuation) hasMultiples() bool {
	for _, m := range v.Multiples {
		if m.Value != nil || m.Percentile != nil {
			return true
		}
	}
	return false
}

// sampleCount is the smallest window among the valid multiples.
func (v Valuation) sampleCount() int {
	n := 0
	for _, m := range v.Multiples {
		if m.Status == MultipleValid && (n == 0 || len(m.window) < n) {
			n = len(m.window)
		}
	}
	return n
}

// valuationWindow returns the defined multiples before month i that fall
// within the 10 years up to it.
func valuationWindow(samples []sample, values []*float64, i int) []float64 {
	cutoff := samples[i].date.AddDate(-valuationYears, 0, 0)
	var w []float64
	for j := 0; j < i; j++ {
		if values[j] != nil && !samples[j].date.Before(cutoff) {
			w = append(w, *values[j])
		}
	}
	return w
}

// median of a non-empty slice; the mean of the middle two when even.
func median(vals []float64) float64 {
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// PriceLevels are the prices where zones start: the highest price still in
// 4x, 3x or 2x, and the lowest price in Extended or Very extended. A level is
// nil when no price reaches that zone.
type PriceLevels struct {
	X4, X3, X2, Extended, VeryExtended *float64
}

// blendAt is the blend if the close were price. Undefined multiples keep
// their rank at any price.
func (v Valuation) blendAt(price float64) float64 {
	var ranks []float64
	for _, m := range v.Multiples {
		switch {
		case m.Status == MultipleValid:
			ranks = append(ranks, percentileRank(m.window, multipleAt(price, m.driver)))
		case m.Percentile != nil:
			ranks = append(ranks, *m.Percentile)
		}
	}
	return median(ranks)
}

// PriceLevels solves the blend for each cut-off around price, the current
// close.
func (v Valuation) PriceLevels(r RuleSet, price float64) PriceLevels {
	if v.Percentile == nil {
		return PriceLevels{}
	}
	return solvePriceLevels(r, price, v.blendAt)
}

// solvePriceLevels finds each cut-off of r around price. rankAt is the rank a
// price would get; it must never fall as the price rises, so each level is a
// binary search over whole ticks (cents, or hundredths of a cent under 1), up
// to 100 times the price.
func solvePriceLevels(r RuleSet, price float64, rankAt func(price float64) float64) PriceLevels {
	if !(price > 0) || math.IsInf(price, 0) {
		return PriceLevels{}
	}
	perUnit := 100.0
	if price < 1 {
		perUnit = 10000
	}
	ticks := int(math.Ceil(100 * price * perUnit))
	at := func(n int) float64 { return float64(n) / perUnit }
	// first is the lowest tick for which cond holds, or ticks+1.
	first := func(cond func(rank float64) bool) int {
		return 1 + sort.Search(ticks, func(i int) bool { return cond(rankAt(at(i + 1))) })
	}
	upTo := func(limit float64) *float64 {
		n := first(func(b float64) bool { return b > limit })
		if n == 1 || n > ticks {
			return nil
		}
		return ptr(at(n - 1))
	}
	from := func(limit float64) *float64 {
		n := first(func(b float64) bool { return b >= limit })
		if n == 1 || n > ticks {
			return nil
		}
		return ptr(at(n))
	}
	return PriceLevels{
		X4: upTo(r.X4), X3: upTo(r.X3), X2: upTo(r.X2),
		Extended: from(r.Extended), VeryExtended: from(r.VeryExtended),
	}
}
