package cadence

import (
	"math"
	"testing"
	"time"
)

const btEps = 1e-9

// btMonths builds a month series with the given closes and zones, one per
// month from January 2020.
func btMonths(closes []float64, zones []Zone) []MonthZone {
	out := make([]MonthZone, len(closes))
	for i, c := range closes {
		out[i] = MonthZone{PeriodEnd: monthEnd(2020, time.January+time.Month(i)), Close: c, Zone: zones[i], Basis: LensTrend}
	}
	return out
}

func btSame(n int, z Zone) []Zone {
	out := make([]Zone, n)
	for i := range out {
		out[i] = z
	}
	return out
}

func btNear(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > btEps {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestSimulateAllOnesEqualsPlain(t *testing.T) {
	closes := []float64{10, 11, 9, 12, 8, 15, 14, 13, 20, 18}
	res := Simulate(btMonths(closes, btSame(len(closes), ZoneSteady)), 0, len(closes)-1, BacktestOptions{})
	btNear(t, "shares", res.Cadence.Shares, res.Plain.Shares)
	btNear(t, "spent", res.Cadence.Spent, res.Plain.Spent)
	btNear(t, "end value", res.Cadence.EndValue, res.Plain.EndValue)
	btNear(t, "avg cost", res.Cadence.AvgCost, res.Plain.AvgCost)
	if res.Months != len(closes)-1 {
		t.Errorf("months = %d, want %d", res.Months, len(closes)-1)
	}
}

func TestSimulateUsesPreviousMonthsZone(t *testing.T) {
	// Bank builds while extended (multiplier 0), then a 4x zone in month 3
	// alone. The 4x purchase must land at month 4's close, not month 3's.
	closes := []float64{10, 10, 10, 5, 20, 20}
	zones := []Zone{ZoneExtended, ZoneExtended, ZoneExtended, ZoneX4, ZoneSteady, ZoneSteady}
	res := Simulate(btMonths(closes, zones), 0, 5, BacktestOptions{ExtendedMultiplier: 0})
	// Buys: m1 0, m2 0, m3 0 (zone of m2 is extended), m4 sized by m3's x4:
	// bank 4, spend 4 at 20 = 0.2; m5 1 at 20 = 0.05.
	btNear(t, "shares", res.Cadence.Shares, 0.25)
	btNear(t, "spent", res.Cadence.Spent, 5)
}

func TestSimulateNeverSpendsMoreThanBanked(t *testing.T) {
	closes := []float64{10, 10, 10}
	zones := []Zone{ZoneX4, ZoneX4, ZoneSteady}
	res := Simulate(btMonths(closes, zones), 0, 2, BacktestOptions{})
	// Each month the bank holds exactly one contribution, so 4x buys 1.
	btNear(t, "spent", res.Cadence.Spent, 2)
	btNear(t, "shares", res.Cadence.Shares, 0.2)
	btNear(t, "max idle", res.Cadence.MaxIdle, 0)
	if res.Cadence.Spent < 0 || res.Cadence.Shares < 0 {
		t.Fatalf("negative purchase: %+v", res.Cadence)
	}
}

func TestSimulateBalances(t *testing.T) {
	closes := []float64{10, 12, 8, 9, 15, 7, 11, 13, 6, 10, 14, 9}
	zones := []Zone{
		ZoneX4, ZoneExtended, ZoneX2, ZoneVeryExtended, ZoneX3, ZoneInsufficient,
		ZoneSteady, ZoneExtended, ZoneX4, ZoneX2, ZoneExtended, ZoneSteady,
	}
	months := btMonths(closes, zones)
	for _, em := range []float64{0, 0.5, 1} {
		for from := 0; from < len(months); from++ {
			for to := from + 1; to < len(months); to++ {
				res := Simulate(months, from, to, BacktestOptions{ExtendedMultiplier: em})
				for name, s := range map[string]SideResult{"cadence": res.Cadence, "plain": res.Plain} {
					bank := s.EndValue - s.Shares*months[to].Close
					btNear(t, name+" contributed", s.Contributed, s.Spent+bank)
					btNear(t, name+" contributed count", s.Contributed, float64(to-from))
					if bank < -btEps {
						t.Fatalf("%s bank negative: %v", name, bank)
					}
				}
			}
		}
	}
}

func TestSimulateExtendedMultiplier(t *testing.T) {
	for _, z := range []Zone{ZoneExtended, ZoneVeryExtended} {
		for _, em := range []float64{0, 0.5, 1} {
			res := Simulate(btMonths([]float64{10, 10}, []Zone{z, ZoneSteady}), 0, 1, BacktestOptions{ExtendedMultiplier: em})
			btNear(t, string(z)+" spent", res.Cadence.Spent, em)
		}
	}
	// Insufficient (and pending) months buy 1x, as BuildPlan does.
	res := Simulate(btMonths([]float64{10, 10}, []Zone{ZoneInsufficient, ZoneSteady}), 0, 1, BacktestOptions{})
	btNear(t, "insufficient spent", res.Cadence.Spent, 1)
}

// TestSimulateHandReconciledYear works one year by hand. Closes for months
// 0..12 and the zone confirmed at each close; ExtendedMultiplier 0.
//
//	i   close zone(i-1)  want bank  spend  shares
//	1   10    steady     1    1     1      0.1
//	2   8     steady     1    1     1      0.125
//	3   8     x4         4    1     1      0.125
//	4   12    steady     1    1     1      1/12
//	5   12    extended   0    1     0      0       (bank 1)
//	6   15    extended   0    2     0      0       (bank 2)
//	7   15    steady     1    3     1      1/15    (bank 2)
//	8   10    x2         2    3     2      0.2     (bank 1)
//	9   10    steady     1    2     1      0.1     (bank 1)
//	10  10    steady     1    2     1      0.1     (bank 1)
//	11  10    x3         3    2     2      0.2     (bank 0)
//	12  20    steady     1    1     1      0.05
//
// Cadence: 1.15 shares, spent 12, bank 0, end 23, largest idle 2.
// Plain: 1/10+1/8+1/8+1/12+1/12+1/15+1/15+4/10+1/20 = 1.1 shares, end 22.
func TestSimulateHandReconciledYear(t *testing.T) {
	closes := []float64{10, 10, 8, 8, 12, 12, 15, 15, 10, 10, 10, 10, 20}
	zones := []Zone{
		ZoneSteady, ZoneSteady, ZoneX4, ZoneSteady, ZoneExtended, ZoneExtended,
		ZoneSteady, ZoneX2, ZoneSteady, ZoneSteady, ZoneX3, ZoneSteady, ZoneSteady,
	}
	res := Simulate(btMonths(closes, zones), 0, 12, BacktestOptions{ExtendedMultiplier: 0})
	btNear(t, "cadence shares", res.Cadence.Shares, 1.15)
	btNear(t, "cadence spent", res.Cadence.Spent, 12)
	btNear(t, "cadence end", res.Cadence.EndValue, 23)
	btNear(t, "cadence max idle", res.Cadence.MaxIdle, 2)
	btNear(t, "cadence avg cost", res.Cadence.AvgCost, 12/1.15)
	btNear(t, "plain shares", res.Plain.Shares, 1.1)
	btNear(t, "plain end", res.Plain.EndValue, 22)
	btNear(t, "plain max idle", res.Plain.MaxIdle, 0)
	if !res.Start.Equal(monthEnd(2020, time.January)) || !res.End.Equal(monthEnd(2021, time.January)) || res.Months != 12 {
		t.Errorf("window = %v..%v (%d months)", res.Start, res.End, res.Months)
	}
}

// btFixture is ten years of month-end bars rising 1% a month, and quarterly
// P/E, P/S and P/FCF. P/S has a constant driver, so its multiple is the price
// and ranks near the top. P/E and P/FCF drivers jump tenfold from March 2023,
// so both rank at the bottom once known. P/FCF does not report September
// 2023, while P/S does.
func btFixture() (bars []Bar, ratios map[Metric][]Ratio, now time.Time) {
	closeAt := map[time.Time]float64{}
	for m := 0; m < 120; m++ {
		end := monthEnd(2014, time.January+time.Month(m))
		c := 100 * math.Pow(1.01, float64(m))
		bars = append(bars, Bar{Date: end, Close: c})
		closeAt[end] = c
	}
	ratios = map[Metric][]Ratio{}
	jump := monthEnd(2023, time.March)
	gap := monthEnd(2023, time.September)
	for m := 2; m < 117; m += 3 { // March 2014 .. September 2023
		end := monthEnd(2014, time.January+time.Month(m))
		c := closeAt[end]
		driver := 1.0
		if !end.Before(jump) {
			driver = 10
		}
		ratios[MetricPS] = append(ratios[MetricPS], Ratio{QuarterEnd: end, Value: c})
		ratios[MetricPE] = append(ratios[MetricPE], Ratio{QuarterEnd: end, Value: c / driver})
		if !end.Equal(gap) {
			ratios[MetricPFCF] = append(ratios[MetricPFCF], Ratio{QuarterEnd: end, Value: c / driver})
		}
	}
	return bars, ratios, time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)
}

func TestMonthlyZonesConfirmedOnlyOldestFirst(t *testing.T) {
	bars, ratios, now := btFixture()
	got := MonthlyZones(bars, ratios, BacktestOptions{Lens: LensValuation}, now)
	if len(got) == 0 {
		t.Fatal("no months")
	}
	for i, m := range got {
		if !m.PeriodEnd.Before(now) {
			t.Fatalf("month %v is not confirmed at %v", m.PeriodEnd, now)
		}
		if i > 0 && !got[i-1].PeriodEnd.Before(m.PeriodEnd) {
			t.Fatalf("months out of order at %d", i)
		}
	}
	if last := got[len(got)-1]; !last.PeriodEnd.Equal(monthEnd(2023, time.December)) || last.Basis != LensValuation {
		t.Errorf("last month = %+v", last)
	}
}

func TestMonthlyZonesNoLookAhead(t *testing.T) {
	bars, ratios, now := btFixture()
	cut := monthEnd(2022, time.June)
	base := MonthlyZones(bars, ratios, BacktestOptions{Lens: LensValuation}, now)
	changed := append([]Bar(nil), bars...)
	for i := range changed {
		if changed[i].Date.After(cut) {
			changed[i].Close *= 0.3
		}
	}
	moved := MonthlyZones(changed, ratios, BacktestOptions{Lens: LensValuation}, now)
	compared, differsLater := 0, false
	for i := range base {
		if base[i].PeriodEnd.After(cut) {
			if base[i].Zone != moved[i].Zone {
				differsLater = true
			}
			continue
		}
		compared++
		if base[i] != moved[i] {
			t.Fatalf("month %v changed by later bars: %+v vs %+v", base[i].PeriodEnd, base[i], moved[i])
		}
	}
	if compared < 60 {
		t.Fatalf("compared only %d months", compared)
	}
	if !differsLater {
		t.Fatal("the change after the cut had no effect: the test proves nothing")
	}
}

func TestMonthlyZonesValuationFallsBackToTrend(t *testing.T) {
	bars, ratios, now := btFixture()
	trend := MonthlyZones(bars, ratios, BacktestOptions{Lens: LensTrend}, now)
	for name, o := range map[string]struct {
		ratios map[Metric][]Ratio
		opts   BacktestOptions
	}{
		"no ratios": {nil, BacktestOptions{Lens: LensValuation}},
		"etf":       {ratios, BacktestOptions{Lens: LensValuation, IsETF: true}},
	} {
		got := MonthlyZones(bars, o.ratios, o.opts, now)
		if len(got) != len(trend) {
			t.Fatalf("%s: %d months, trend has %d", name, len(got), len(trend))
		}
		for i := range got {
			if got[i].Basis != LensTrend || got[i].Zone != trend[i].Zone {
				t.Fatalf("%s: month %v = %+v, trend %+v", name, got[i].PeriodEnd, got[i], trend[i])
			}
		}
	}
}

func TestMonthlyZonesPSSiblingUndefined(t *testing.T) {
	bars, ratios, now := btFixture()
	off := MonthlyZones(bars, ratios, BacktestOptions{Lens: LensValuation}, now)
	on := MonthlyZones(bars, ratios, BacktestOptions{Lens: LensValuation, PSSiblingUndefined: true}, now)
	last := len(off) - 1
	// December 2023: P/E and P/FCF are cheap since May 2023, so seven of
	// about 115 earlier months lie below (rank ~0.06, x3); P/S is at the top.
	// Off, P/FCF still uses June 2023 and the median is x3. On, the missing
	// September P/FCF is undefined (rank 1): very extended.
	if off[last].Zone != ZoneX3 {
		t.Errorf("off: zone %s, want x3", off[last].Zone)
	}
	if on[last].Zone != ZoneVeryExtended {
		t.Errorf("on: zone %s, want very_extended", on[last].Zone)
	}
	// Before September 2023 is known, the flag changes nothing.
	for i := range off {
		if off[i].PeriodEnd.Before(monthEnd(2023, time.November)) && off[i] != on[i] {
			t.Fatalf("month %v differs before the gap is known", off[i].PeriodEnd)
		}
	}
	// The flag must not mutate the caller's ratios.
	if len(ratios[MetricPFCF]) != 38 {
		t.Fatalf("caller's P/FCF ratios changed: %d", len(ratios[MetricPFCF]))
	}
}

func TestSimulateTraceMatchesHandYear(t *testing.T) {
	closes := []float64{10, 10, 8, 8, 12, 12, 15, 15, 10, 10, 10, 10, 20}
	zones := []Zone{
		ZoneSteady, ZoneSteady, ZoneX4, ZoneSteady, ZoneExtended, ZoneExtended,
		ZoneSteady, ZoneX2, ZoneSteady, ZoneSteady, ZoneX3, ZoneSteady, ZoneSteady,
	}
	months := btMonths(closes, zones)
	res, steps := SimulateTrace(months, 0, 12, BacktestOptions{})
	if res != Simulate(months, 0, 12, BacktestOptions{}) {
		t.Fatalf("trace result %+v differs from Simulate", res)
	}
	if len(steps) != 12 {
		t.Fatalf("%d steps, want 12", len(steps))
	}
	// i=8 in the hand table: sized by x2, bank 3, spends 2 at 10, bank 1.
	s := steps[7]
	if s.SizedBy != ZoneX2 || s.Close != 10 || s.Want != 2 || s.Spend != 2 || s.Bank != 1 {
		t.Errorf("step 8 = %+v", s)
	}
	if !s.PeriodEnd.Equal(months[8].PeriodEnd) {
		t.Errorf("step 8 period %v, want %v", s.PeriodEnd, months[8].PeriodEnd)
	}
	btNear(t, "last cadence shares", steps[11].Shares, 1.15)
	btNear(t, "last plain shares", steps[11].PlainShares, 1.1)
}
