package cadence

import (
	"math"
	"time"
)

// BacktestOptions is one variant of the backtest. None of it changes the
// live engine: the live Extended multiplier stays 0.
type BacktestOptions struct {
	// Lens leads the monthly zone. The valuation lens falls back to trend
	// in a month without a valuation percentile, as the job does.
	Lens Lens
	// ExtendedMultiplier sizes an Extended or Very extended month.
	ExtendedMultiplier float64
	// PSSiblingUndefined counts a multiple as undefined in a quarter where
	// P/S reports and it does not (after its own first report).
	PSSiblingUndefined bool
	// IsETF keeps a fund on trend.
	IsETF bool
}

// MonthZone is the monthly zone confirmed at a month-end close.
type MonthZone struct {
	PeriodEnd time.Time
	Close     float64
	Zone      Zone
	Basis     Lens
}

// MonthlyZones returns the confirmed monthly zones, oldest first, picked the
// way the zones job picks them. Each is point-in-time.
func MonthlyZones(daily []Bar, ratios map[Metric][]Ratio, o BacktestOptions, now time.Time) []MonthZone {
	r := RulesFor(o.Lens)
	valuations := map[time.Time]Valuation{}
	if o.Lens == LensValuation && !o.IsETF && len(ratios) > 0 {
		if o.PSSiblingUndefined {
			ratios = withPSSiblings(ratios)
		}
		for _, v := range ComputeValuation(daily, ratios, r, now) {
			valuations[v.PeriodEnd] = v
		}
	}
	var out []MonthZone
	readings := Compute(daily, TimeframeMonth, r, now)
	for i := range readings {
		rd := &readings[i]
		if !rd.Confirmed {
			continue
		}
		m := MonthZone{PeriodEnd: rd.PeriodEnd, Close: rd.Close, Zone: rd.Zone, Basis: LensTrend}
		if v, ok := valuations[rd.PeriodEnd]; ok && v.Percentile != nil {
			m.Zone, m.Basis = v.Zone, LensValuation
		}
		out = append(out, m)
	}
	return out
}

// withPSSiblings returns a copy of ratios where every metric gets an undefined
// value for each P/S quarter it does not report, after its own first report.
func withPSSiblings(ratios map[Metric][]Ratio) map[Metric][]Ratio {
	out := make(map[Metric][]Ratio, len(ratios))
	for m, rs := range ratios {
		if m == MetricPS || len(rs) == 0 {
			out[m] = rs
			continue
		}
		have := make(map[time.Time]bool, len(rs))
		first := utcDay(rs[0].QuarterEnd)
		for _, x := range rs {
			day := utcDay(x.QuarterEnd)
			have[day] = true
			if day.Before(first) {
				first = day
			}
		}
		filled := append([]Ratio(nil), rs...)
		for _, ps := range ratios[MetricPS] {
			day := utcDay(ps.QuarterEnd)
			if !have[day] && day.After(first) {
				filled = append(filled, Ratio{QuarterEnd: day, Value: 0})
			}
		}
		out[m] = filled
	}
	return out
}

// SideResult is one side of a window, in units of the monthly contribution.
type SideResult struct {
	Contributed, Spent, Shares, EndValue, AvgCost float64
	// MaxIdle is the largest cash left unspent after a purchase.
	MaxIdle float64
}

// WindowResult compares Cadence with plain DCA over one window.
type WindowResult struct {
	Start, End time.Time
	Months     int
	Cadence    SideResult
	Plain      SideResult
}

// Simulate contributes 1 to each side at every month in months[from+1..to].
// Plain DCA buys 1 at that month's close. Cadence wants the multiplier of the
// previous month's zone and spends what it can from its bank, which earns
// nothing. The end value is the shares at months[to]'s close plus the bank.
func Simulate(months []MonthZone, from, to int, o BacktestOptions) WindowResult {
	res := WindowResult{Start: months[from].PeriodEnd, End: months[to].PeriodEnd, Months: to - from}
	var cBank, cShares, pShares float64
	for i := from + 1; i <= to; i++ {
		price := months[i].Close
		res.Plain.Contributed++
		res.Plain.Spent++
		pShares += 1 / price

		res.Cadence.Contributed++
		cBank++
		spend := math.Min(backtestMultiplier(months[i-1].Zone, o), cBank)
		cBank -= spend
		res.Cadence.Spent += spend
		cShares += spend / price
		res.Cadence.MaxIdle = math.Max(res.Cadence.MaxIdle, cBank)
	}
	last := months[to].Close
	res.Plain.Shares, res.Plain.EndValue = pShares, pShares*last
	res.Cadence.Shares, res.Cadence.EndValue = cShares, cShares*last+cBank
	res.Plain.AvgCost = avgCost(res.Plain)
	res.Cadence.AvgCost = avgCost(res.Cadence)
	return res
}

// backtestMultiplier is Zone.Multiplier with the variant's Extended value,
// and 1 where BuildPlan uses 1 (insufficient or pending).
func backtestMultiplier(z Zone, o BacktestOptions) float64 {
	switch z {
	case ZoneExtended, ZoneVeryExtended:
		return o.ExtendedMultiplier
	case ZoneX4, ZoneX3, ZoneX2, ZoneSteady:
		return z.Multiplier()
	}
	return 1
}

func avgCost(s SideResult) float64 {
	if s.Shares == 0 {
		return 0
	}
	return s.Spent / s.Shares
}
