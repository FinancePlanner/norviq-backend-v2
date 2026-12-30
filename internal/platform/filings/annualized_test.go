package filings

import (
	"math"
	"testing"
	"time"
)

func at(day string) time.Time {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		panic(err)
	}
	return t
}

func q(start, end string, v float64) fact {
	return fact{Start: start, End: end, Value: v, Form: "10-Q", Filed: end}
}

func k(start, end string, v float64) fact {
	return fact{Start: start, End: end, Value: v, Form: "10-K", Filed: end}
}

// again is last year's nine months as this year's report repeats them.
func again(v float64) fact {
	return fact{Start: "2025-01-01", End: "2025-09-30", Value: v, Form: "10-Q", Filed: "2026-11-01"}
}

// year is a company with a calendar year whose third quarter is the newest.
func year() []fact {
	return []fact{
		k("2025-01-01", "2025-12-31", 400),
		q("2025-01-01", "2025-09-30", 280), q("2025-01-01", "2025-06-30", 180),
		q("2026-01-01", "2026-06-30", 260), q("2026-04-01", "2026-06-30", 140),
		q("2026-01-01", "2026-09-30", 420), q("2026-07-01", "2026-09-30", 160),
	}
}

func TestTwelveMonths(t *testing.T) {
	for name, c := range map[string]struct {
		facts []fact
		end   string
		want  float64
		ok    bool
	}{
		"year plus this one so far less last one's": {year(), "2026-09-30", 400 + 420 - 280, true},
		"a full year stands alone":                  {year(), "2025-12-31", 400, true},
		"last year's part is missing":               {append(year()[:1:1], year()[2:]...), "2026-09-30", 0, false},
		"the full year is missing":                  {year()[1:], "2026-09-30", 0, false},
		"only the quarter, not the year so far":     {[]fact{year()[0], year()[1], year()[6]}, "2026-09-30", 0, false},
		"a restated year wins": {
			append(year(), fact{Start: "2025-01-01", End: "2025-12-31", Value: 390, Form: "10-K/A", Filed: "2026-10-05"}),
			"2026-09-30", 390 + 420 - 280, true,
		},
		"last year's part again, unchanged": {append(year(), again(280)), "2026-09-30", 540, true},
		// A unit was sold: the year still has it, last year's part no longer.
		// Sold before the annual report: that one has the year without the unit,
		// and the year before restated the same way.
		"a year that was filed without the unit": {
			append(year(), again(206),
				fact{Start: "2024-01-01", End: "2024-12-31", Value: 380, Form: "10-K", Filed: "2024-12-31"},
				fact{Start: "2024-01-01", End: "2024-12-31", Value: 280, Form: "10-K", Filed: "2025-12-31"}),
			"2026-09-30", 400 + 420 - 206, true,
		},
		"last year's part without a unit": {append(year(), again(206)), "2026-09-30", 0, false},
		"and the year without it": {
			append(year(), again(206), fact{Start: "2025-01-01", End: "2025-12-31", Value: 270, Form: "10-K/A", Filed: "2026-11-20"}),
			"2026-09-30", 270 + 420 - 206, true,
		},
		"other forms do not count": {
			append(year(), fact{Start: "2025-01-01", End: "2025-12-31", Value: 1, Form: "8-K", Filed: "2026-10-05"}),
			"2026-09-30", 540, true,
		},
		// A year of 53 weeks, and quarters that end on another day each year.
		"a retail calendar": {[]fact{
			k("2025-02-02", "2026-01-31", 100), q("2025-02-02", "2025-11-01", 70), q("2026-02-01", "2026-10-31", 80),
		}, "2026-10-31", 110, true},
		// The annual report left out one unit, and another one was sold later.
		"a second unit": {
			append(year(), again(157),
				fact{Start: "2024-01-01", End: "2024-12-31", Value: 480, Form: "10-K", Filed: "2024-12-31"},
				fact{Start: "2024-01-01", End: "2024-12-31", Value: 380, Form: "10-K", Filed: "2025-12-31"}),
			"2026-09-30", 0, false,
		},
		"a loss": {[]fact{
			k("2025-01-01", "2025-12-31", -40), q("2025-01-01", "2025-03-31", -15), q("2026-01-01", "2026-03-31", -5),
		}, "2026-03-31", -30, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := amounts(c.facts).twelveMonths(at(c.end))
			if ok != c.ok || got != c.want {
				t.Errorf("%v %v, want %v %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestAnnualize(t *testing.T) {
	now := at("2026-12-30")
	facts := func() map[string][]fact {
		return map[string][]fact{"Revenues": year(), "NetIncomeLoss": year(), "OperatingIncomeLoss": year()}
	}
	c, ok := annualize(facts(), now)
	if !ok || c.End != "2026-09-30" || c.Revenue[0].Value != 540 || c.NetIncome[0].Tag != "NetIncomeLoss" || c.OperatingIncome == nil {
		t.Fatalf("%+v %v", c, ok)
	}
	if c.Filed != "2026-09-30" {
		t.Errorf("filed %s", c.Filed)
	}
	if b := c.Revenue[0].Before; b == nil || *b != 400+260-180 {
		t.Errorf("a quarter earlier: %v", b)
	}

	// Operating profit of an older period is no operating profit.
	f := facts()
	f["OperatingIncomeLoss"] = f["OperatingIncomeLoss"][:1]
	if c, ok := annualize(f, now); !ok || c.OperatingIncome != nil {
		t.Errorf("old operating profit: %+v %v", c, ok)
	}
	// Net income has not been stated for the newest period yet.
	f = facts()
	f["NetIncomeLoss"] = f["NetIncomeLoss"][:5]
	if c, ok := annualize(f, now); ok {
		t.Errorf("two different periods pass: %+v", c)
	}
	if _, ok := annualize(facts(), at("2027-04-20")); ok {
		t.Error("a company that stopped reporting passes")
	}
	if _, ok := annualize(nil, now); ok {
		t.Error("no facts pass")
	}
	// A tag that a company no longer uses is left out.
	f = facts()
	f["RevenueFromContractWithCustomerExcludingAssessedTax"] = f["Revenues"][:3]
	if c, _ := annualize(f, now); len(c.Revenue) != 1 {
		t.Errorf("revenue tags %+v", c.Revenue)
	}
}

func billions(v float64) float64 { return math.Round(v/1e7) / 100 }
