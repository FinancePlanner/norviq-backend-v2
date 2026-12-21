package cadence

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// The fixtures use quarters ending on the 15th of March, June, September and
// December: each is then the newest known quarter for exactly three month-end
// samples. With the first one on 2020-03-15 the sample of May 2025 ranks
// against 60 earlier ones.
var (
	firstQuarter = d(2020, 3, 15)
	valuationNow = d(2025, 5, 31)
)

func quarterly(first time.Time, values ...float64) []Ratio {
	out := make([]Ratio, len(values))
	for i, v := range values {
		out[i] = Ratio{QuarterEnd: first.AddDate(0, 3*i, 0), Value: v}
	}
	return out
}

// ranked is 21 quarters whose newest value ranks above `below` of the 20
// before it. At a constant price a multiple equals its reported ratio.
func ranked(below int) []Ratio {
	vals := make([]float64, 21)
	for i := range 20 {
		vals[i] = 30
		if i < below {
			vals[i] = 10
		}
	}
	vals[20] = 20
	return quarterly(firstQuarter, vals...)
}

// turnsNegative is positive for 20 quarters and negative in the newest one.
func turnsNegative() []Ratio {
	r := ranked(4)
	r[20].Value = -5
	return r
}

func constantPrice() []Bar { return series(d(2020, 3, 1), 365*6, flat(100)) }

func newestValuation(t *testing.T, bars []Bar, ratios map[Metric][]Ratio, now time.Time) Valuation {
	t.Helper()
	vs := ComputeValuation(bars, ratios, DefaultRules, now)
	if len(vs) == 0 {
		t.Fatal("no valuations")
	}
	return vs[len(vs)-1]
}

func multipleOf(t *testing.T, v Valuation, m Metric) Multiple {
	t.Helper()
	for _, x := range v.Multiples {
		if x.Metric == m {
			return x
		}
	}
	t.Fatalf("no %s multiple", m)
	return Multiple{}
}

func near(a *float64, want float64) bool { return a != nil && math.Abs(*a-want) < 1e-9 }

func show(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestValuationDriverUsesQuarterEndClose(t *testing.T) {
	quarterEnd := d(2025, 3, 15) // a Saturday: the close of Friday the 14th counts
	bars := series(d(2025, 1, 1), 151, func(i int) float64 {
		if d(2025, 1, 1).AddDate(0, 0, i).After(quarterEnd) {
			return 150
		}
		return 100
	})
	v := newestValuation(t, bars, map[Metric][]Ratio{MetricPE: {{QuarterEnd: quarterEnd, Value: 20}}}, valuationNow)
	if pe := multipleOf(t, v, MetricPE); !near(pe.Value, 30) {
		t.Errorf("value = %v, want 30", show(pe.Value))
	}
}

func TestValuationQuarterKnownAfter60Days(t *testing.T) {
	older, newer := d(2024, 12, 15), d(2025, 3, 15)
	qs := []quarter{{end: older}, {end: newer}}
	if q, _ := quarterAt(qs, newer.AddDate(0, 0, 59)); q == nil || !q.end.Equal(older) {
		t.Errorf("day 59: got %v, want the older quarter", q)
	}
	if q, _ := quarterAt(qs, newer.AddDate(0, 0, 60)); q == nil || !q.end.Equal(newer) {
		t.Errorf("day 60: got %v, want the newer quarter", q)
	}
	if q, _ := quarterAt(qs, older.AddDate(0, 0, 59)); q != nil {
		t.Errorf("before any quarter is known: got %v", q)
	}
}

func TestValuationQuarterExpiresAfter270Days(t *testing.T) {
	end := d(2025, 3, 15)
	qs := []quarter{{end: end}}
	if _, fresh := quarterAt(qs, end.AddDate(0, 0, 270)); !fresh {
		t.Error("day 270 must still count")
	}
	if _, fresh := quarterAt(qs, end.AddDate(0, 0, 271)); fresh {
		t.Error("day 271 must have expired")
	}
}

func TestValuationNeeds60Samples(t *testing.T) {
	full := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: ranked(4)}, valuationNow)
	if pe := multipleOf(t, full, MetricPE); pe.Status != MultipleValid || !near(pe.Percentile, 0.2) {
		t.Errorf("60 samples: %s %v, want valid 0.2", pe.Status, show(pe.Percentile))
	}
	short := ranked(4)
	short[0].QuarterEnd = d(2020, 4, 15) // known from June, one sample fewer
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: short}, valuationNow)
	if pe := multipleOf(t, v, MetricPE); pe.Status != MultipleUnavailable || pe.Percentile != nil {
		t.Errorf("59 samples: %s %v, want unavailable", pe.Status, show(pe.Percentile))
	}
}

func TestValuationBlendIsMedianOfRanks(t *testing.T) {
	three := map[Metric][]Ratio{MetricPE: ranked(2), MetricPS: ranked(4), MetricPFCF: ranked(18)}
	if v := newestValuation(t, constantPrice(), three, valuationNow); !near(v.Percentile, 0.2) || v.Zone != ZoneX2 {
		t.Errorf("three ranks: %v %s, want 0.2 x2", show(v.Percentile), v.Zone)
	}
	four := map[Metric][]Ratio{MetricPE: ranked(2), MetricPS: ranked(4), MetricPFCF: ranked(18), MetricEVEBITDA: ranked(8)}
	if v := newestValuation(t, constantPrice(), four, valuationNow); !near(v.Percentile, 0.3) || v.Zone != ZoneSteady {
		t.Errorf("four ranks: %v %s, want 0.3 steady", show(v.Percentile), v.Zone)
	}
}

func TestValuationNeedsTwoValidMultiples(t *testing.T) {
	for name, ratios := range map[string]map[Metric][]Ratio{
		"one valid":                  {MetricPE: ranked(2)},
		"one valid and one negative": {MetricPE: ranked(2), MetricPFCF: turnsNegative()},
		"none":                       {},
	} {
		if v := newestValuation(t, constantPrice(), ratios, valuationNow); v.Percentile != nil || v.Zone != ZoneInsufficient {
			t.Errorf("%s: %v %s, want none", name, show(v.Percentile), v.Zone)
		}
	}
}

func TestValuationUndefinedCountsAsMostExpensive(t *testing.T) {
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{
		MetricPE: ranked(2), MetricPS: ranked(4), MetricPFCF: turnsNegative(),
	}, valuationNow)
	if !near(v.Percentile, 0.2) {
		t.Errorf("blend = %v, want 0.2", show(v.Percentile))
	}
	fcf := multipleOf(t, v, MetricPFCF)
	if fcf.Status != MultipleUndefined || !near(fcf.Percentile, 1) || fcf.Value != nil {
		t.Errorf("pfcf = %s %v %v, want undefined, rank 1, no value", fcf.Status, show(fcf.Percentile), show(fcf.Value))
	}
}

func TestValuationNeverDefinedIsIgnored(t *testing.T) {
	losses := make([]float64, 21)
	for i := range losses {
		losses[i] = -5
	}
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{
		MetricPE: quarterly(firstQuarter, losses...), MetricPS: ranked(2), MetricPFCF: ranked(4),
	}, valuationNow)
	if !near(v.Percentile, 0.15) {
		t.Errorf("blend = %v, want 0.15", show(v.Percentile))
	}
	if pe := multipleOf(t, v, MetricPE); pe.Status != MultipleUnavailable {
		t.Errorf("pe = %s, want unavailable", pe.Status)
	}
}

func TestValuationDisagree(t *testing.T) {
	for _, c := range []struct {
		below int
		want  bool
	}{{14, true}, {13, false}} {
		v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: ranked(4), MetricPS: ranked(c.below)}, valuationNow)
		if v.Disagree != c.want {
			t.Errorf("ranks 0.2 and %.2f: disagree = %v", float64(c.below)/20, v.Disagree)
		}
	}
}

func TestValuationMedianIsOfTheWindow(t *testing.T) {
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: ranked(4)}, valuationNow)
	if pe := multipleOf(t, v, MetricPE); !near(pe.Median, 30) {
		t.Errorf("median = %v, want 30", show(pe.Median))
	}
}

// randomCase is 12 years of prices and four quarterly multiples with a few
// undefined quarters.
func randomCase(seed int64) ([]Bar, map[Metric][]Ratio) {
	rng := rand.New(rand.NewSource(seed))
	price := 100.0
	bars := series(d(2013, 1, 1), 365*12, func(int) float64 {
		price *= 1 + (rng.Float64()-0.495)*0.03
		return price
	})
	ratios := map[Metric][]Ratio{}
	for _, m := range AllMetrics() {
		for q := d(2013, 3, 31); q.Before(d(2024, 12, 31)); q = q.AddDate(0, 3, 0) {
			v := 10 + 20*rng.Float64()
			if rng.Intn(15) == 0 {
				v = -v
			}
			ratios[m] = append(ratios[m], Ratio{QuarterEnd: q, Value: v})
		}
	}
	return bars, ratios
}

func sameValuation(a, b Valuation) bool {
	if a.Zone != b.Zone || a.Disagree != b.Disagree || !a.PeriodEnd.Equal(b.PeriodEnd) || (a.Percentile == nil) != (b.Percentile == nil) {
		return false
	}
	if a.Percentile != nil && math.Abs(*a.Percentile-*b.Percentile) > 1e-9 {
		return false
	}
	for i := range a.Multiples {
		x, y := a.Multiples[i], b.Multiples[i]
		if x.Status != y.Status || (x.Value == nil) != (y.Value == nil) {
			return false
		}
		if x.Value != nil && math.Abs(*x.Value-*y.Value) > 1e-6 {
			return false
		}
	}
	return true
}

func TestValuationNoLookAhead(t *testing.T) {
	bars, ratios := randomCase(1)
	now := d(2024, 12, 20)
	before := ComputeValuation(bars, ratios, DefaultRules, now)
	cut := d(2021, 6, 30)
	changed := append([]Bar(nil), bars...)
	for i := range changed {
		if changed[i].Date.After(cut) {
			changed[i].Close *= 3
		}
	}
	later := map[Metric][]Ratio{}
	for m, rs := range ratios {
		for _, r := range rs {
			if r.QuarterEnd.After(cut.AddDate(0, 0, -60)) {
				r.Value *= 7
			}
			later[m] = append(later[m], r)
		}
	}
	after := ComputeValuation(changed, later, DefaultRules, now)
	checked := 0
	for i := range before {
		if before[i].PeriodEnd.After(cut) {
			break
		}
		if !sameValuation(before[i], after[i]) {
			t.Fatalf("%s changed with later data", before[i].PeriodEnd.Format(dateLayout))
		}
		if before[i].Percentile != nil {
			checked++
		}
	}
	if checked < 12 {
		t.Fatalf("only %d ranked months were compared", checked)
	}
}

func TestValuationUnchangedBySplitRewrite(t *testing.T) {
	bars, ratios := randomCase(2)
	now := d(2024, 12, 20)
	split := append([]Bar(nil), bars...)
	for i := range split {
		split[i].Close /= 10
	}
	a, b := ComputeValuation(bars, ratios, DefaultRules, now), ComputeValuation(split, ratios, DefaultRules, now)
	if len(a) != len(b) || len(a) == 0 {
		t.Fatalf("%d and %d readings", len(a), len(b))
	}
	for i := range a {
		if !sameValuation(a[i], b[i]) {
			t.Fatalf("%s changed with a 10:1 split", a[i].PeriodEnd.Format(dateLayout))
		}
	}
}

// Flat prices and ratios are all ties; float noise must not break them.
func TestValuationTiesSurviveASplit(t *testing.T) {
	vals := make([]float64, 21)
	for i := range vals {
		vals[i] = 17.3
	}
	ratios := map[Metric][]Ratio{MetricPE: quarterly(firstQuarter, vals...), MetricPS: quarterly(firstQuarter, vals...)}
	for _, div := range []float64{1, 3, 7, 10} {
		bars := series(d(2020, 3, 1), 365*6, flat(100/div))
		if v := newestValuation(t, bars, ratios, valuationNow); !near(v.Percentile, 0.5) {
			t.Errorf("split %v: %v, want 0.5", div, show(v.Percentile))
		}
	}
}

// spread is 21 quarters of rising ratios, so each multiple has many steps.
func spread(base float64) []Ratio {
	vals := make([]float64, 21)
	for i := range vals {
		vals[i] = base * (1 + float64((i*7)%20)/10)
	}
	return quarterly(firstQuarter, vals...)
}

func levelCases(t *testing.T, price float64) map[string]Valuation {
	t.Helper()
	bars := series(d(2020, 3, 1), 365*6, flat(price))
	return map[string]Valuation{
		"four valid": newestValuation(t, bars, map[Metric][]Ratio{
			MetricPE: spread(15), MetricPS: spread(4), MetricPFCF: spread(21.7), MetricEVEBITDA: spread(11.3),
		}, valuationNow),
		"two valid": newestValuation(t, bars, map[Metric][]Ratio{MetricPE: spread(15), MetricPFCF: spread(21.7)}, valuationNow),
	}
}

func TestPriceLevelsRoundTrip(t *testing.T) {
	r := DefaultRules
	for name, v := range levelCases(t, 100) {
		l := v.PriceLevels(r, 100)
		for zone, c := range map[Zone]struct {
			level *float64
			limit float64
		}{ZoneX4: {l.X4, r.X4}, ZoneX3: {l.X3, r.X3}, ZoneX2: {l.X2, r.X2}} {
			if c.level == nil {
				t.Errorf("%s: no %s level", name, zone)
				continue
			}
			if b := v.blendAt(*c.level); b > c.limit {
				t.Errorf("%s: %s level %v has rank %v", name, zone, *c.level, b)
			}
			if b := v.blendAt(*c.level + 0.01); b <= c.limit {
				t.Errorf("%s: %s continues above its level %v (rank %v)", name, zone, *c.level, b)
			}
		}
		for zone, c := range map[Zone]struct {
			level *float64
			limit float64
		}{ZoneExtended: {l.Extended, r.Extended}, ZoneVeryExtended: {l.VeryExtended, r.VeryExtended}} {
			if c.level == nil {
				t.Errorf("%s: no %s level", name, zone)
				continue
			}
			if b := v.blendAt(*c.level); b < c.limit {
				t.Errorf("%s: %s level %v has rank %v", name, zone, *c.level, b)
			}
			if b := v.blendAt(*c.level - 0.01); b >= c.limit {
				t.Errorf("%s: %s starts below its level %v (rank %v)", name, zone, *c.level, b)
			}
		}
	}
}

// The blend at the current price is the stored percentile.
func TestPriceLevelsUseTheSameBlend(t *testing.T) {
	for name, v := range levelCases(t, 100) {
		if b := v.blendAt(100); !near(v.Percentile, b) {
			t.Errorf("%s: blend %v, percentile %v", name, b, show(v.Percentile))
		}
	}
}

func TestPriceLevelsAscend(t *testing.T) {
	for name, v := range levelCases(t, 100) {
		l := v.PriceLevels(DefaultRules, 100)
		if !(*l.X4 <= *l.X3 && *l.X3 <= *l.X2 && *l.X2 < *l.Extended && *l.Extended <= *l.VeryExtended) {
			t.Errorf("%s: levels out of order: %v %v %v %v %v", name, *l.X4, *l.X3, *l.X2, *l.Extended, *l.VeryExtended)
		}
	}
}

func TestPriceLevelsNilWhenUnreachable(t *testing.T) {
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{
		MetricPE: ranked(2), MetricPS: ranked(4), MetricPFCF: turnsNegative(), MetricEVEBITDA: turnsNegative(),
	}, valuationNow)
	l := v.PriceLevels(DefaultRules, 100)
	if l.X4 != nil || l.X3 != nil || l.X2 != nil {
		t.Errorf("levels %v %v %v, want none: the blend is never under 0.5", show(l.X4), show(l.X3), show(l.X2))
	}
	if l.Extended == nil {
		t.Error("Extended is still reachable")
	}
}

func TestPriceLevelsNilWithoutValuation(t *testing.T) {
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: ranked(2)}, valuationNow)
	if l := v.PriceLevels(DefaultRules, 100); l != (PriceLevels{}) {
		t.Errorf("got %+v, want none", l)
	}
}

func TestPriceLevelsSubDollarTick(t *testing.T) {
	v := levelCases(t, 0.35)["two valid"]
	l := v.PriceLevels(DefaultRules, 0.35)
	if l.X2 == nil {
		t.Fatal("no x2 level")
	}
	if math.Abs(*l.X2*1e4-math.Round(*l.X2*1e4)) > 1e-6 || math.Abs(*l.X2*100-math.Round(*l.X2*100)) < 1e-6 {
		t.Errorf("x2 = %v, want four decimals", *l.X2)
	}
}

// The rules below hold through ComputeValuation, not only in the helpers.
func TestValuationZeroCountsAsUndefined(t *testing.T) {
	zero := ranked(4)
	zero[20].Value = 0
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: ranked(2), MetricPS: ranked(4), MetricPFCF: zero}, valuationNow)
	if fcf := multipleOf(t, v, MetricPFCF); fcf.Status != MultipleUndefined || !near(fcf.Percentile, 1) {
		t.Errorf("pfcf = %s %v, want undefined, rank 1", fcf.Status, show(fcf.Percentile))
	}
}

func TestValuationIgnoresAnExpiredQuarter(t *testing.T) {
	old := ranked(4)[:18] // the newest one ended 2024-06-15, 350 days earlier
	v := newestValuation(t, constantPrice(), map[Metric][]Ratio{MetricPE: old}, valuationNow)
	if pe := multipleOf(t, v, MetricPE); pe.Value != nil || pe.Status == MultipleValid {
		t.Errorf("pe = %s %v, want no value from an expired quarter", pe.Status, show(pe.Value))
	}
}

func TestValuationNeedsACloseNearTheQuarterEnd(t *testing.T) {
	end := d(2025, 3, 15)
	for _, c := range []struct {
		lastClose time.Time
		want      int
	}{{end.AddDate(0, 0, -7), 1}, {end.AddDate(0, 0, -8), 0}} {
		if qs := quartersOf([]Bar{{Date: c.lastClose, Close: 100}}, []Ratio{{QuarterEnd: end, Value: 20}}); len(qs) != c.want {
			t.Errorf("last close %s: %d quarters, want %d", c.lastClose.Format(dateLayout), len(qs), c.want)
		}
	}
}

func TestValuationKeepsTheLastOfDuplicateQuarters(t *testing.T) {
	end := d(2025, 3, 15)
	qs := quartersOf([]Bar{{Date: end, Close: 100}}, []Ratio{{QuarterEnd: end, Value: 20}, {QuarterEnd: end, Value: 25}})
	if len(qs) != 1 || qs[0].driver != 4 {
		t.Errorf("quarters = %+v, want one with driver 4", qs)
	}
}
