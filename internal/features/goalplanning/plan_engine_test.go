package goalplanning

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"norviq-api/internal/store/goalplanningdb"
)

var (
	japan   = planGoal{kind: planPlain, target: 5000, months: 12}
	kitchen = planGoal{kind: planPlain, target: 20000, months: 36}
	card    = planGoal{kind: planDebt, balance: 2400, debtRate: 0.18, minimum: 60, months: 12}

	fundingOrders = []fundingOrder{nearestFirst, sideBySide}
)

func TestFundingOrderIsAnEnum(t *testing.T) {
	name, allowed, lenient := nearestFirst.SwiftEnum()
	if name != "FundingOrder" || fmt.Sprint(allowed) != "[nearest_first side_by_side]" || lenient {
		t.Fatalf("got %q %v %v", name, allowed, lenient)
	}
}

func TestNeedNearestFirst(t *testing.T) {
	bigFirst := []planGoal{{kind: planPlain, target: 20000, months: 12}, {kind: planPlain, target: 5000, months: 36}}
	for _, tc := range []struct {
		name  string
		goals []planGoal
		want  float64
	}{
		{"the later date asks more", []planGoal{japan, kitchen}, 694.44},
		{"the first date asks more", bigFirst, 1666.67},
		{"with a debt", []planGoal{japan, kitchen, card}, 747.79},
		{"a debt alone, above its minimum", []planGoal{card}, 160.03},
		{"no goals", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nearly(t, "need", planNeed(tc.goals, nearestFirst), tc.want, 0.01)
		})
	}
}

func TestNeedSideBySide(t *testing.T) {
	nearly(t, "two goals", planNeed([]planGoal{japan, kitchen}, sideBySide), 972.22, 0.01)
	nearly(t, "no goals", planNeed(nil, sideBySide), 0, 0)
}

func TestCoverage(t *testing.T) {
	for _, tc := range []struct {
		available, need float64
		want            int
	}{
		{514, 694.44, 74},
		{514, 972.22, 52},
		{514, 747.79, 68},
		{99.6, 100, 99},
		{-20, 100, 0},
		{0, 0, 100},
		{-20, 0, 100},
		{250, 100, 100},
		{0.1 + 0.2, 0.3, 100},
		{0.3, 0.1 + 0.2, 100},
	} {
		if got := planCoverage(tc.available, tc.need); got != tc.want {
			t.Errorf("coverage of %v by %v: got %d, want %d", tc.need, tc.available, got, tc.want)
		}
	}
}

func TestFinishMonths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		goals []planGoal
		order fundingOrder
		want  []int
	}{
		{"nearest first", []planGoal{japan, kitchen}, nearestFirst, []int{10, 49}},
		{"nearest first, whatever the input order", []planGoal{kitchen, japan}, nearestFirst, []int{49, 10}},
		{"side by side", []planGoal{japan, kitchen}, sideBySide, []int{23, 49}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, o := range runPlan(tc.goals, 514, tc.order) {
				wantFinish(t, o, intPtr(tc.want[i]))
				if len(o.path) != tc.goals[i].months+1 {
					t.Fatalf("path has %d points, want %d", len(o.path), tc.goals[i].months+1)
				}
			}
		})
	}
	withCard := runPlan([]planGoal{japan, kitchen, card}, 514, nearestFirst)
	wantFinish(t, withCard[2], intPtr(12))
	nearly(t, "the card starts at its balance", withCard[2].path[0], 2400, 0)
	nearly(t, "the card after a month", withCard[2].path[1], 2215.97, 0.01)
	nearly(t, "the card at its date", withCard[2].path[12], 0, 0.005)
}

func wantFinish(t *testing.T, o planOutcome, want *int) {
	t.Helper()
	if deref(o.finish) != deref(want) {
		t.Fatalf("finish: got %v, want %v", deref(o.finish), deref(want))
	}
}

func TestGoldLines(t *testing.T) {
	goals := []planGoal{japan, kitchen}
	nearly(t, "extra", extraToCover(514, planNeed(goals, nearestFirst)), 181, 0)
	nearly(t, "no extra", extraToCover(700, planNeed(goals, nearestFirst)), 0, 0)
	nearly(t, "a whole amount short, with float noise", extraToCover(0.1, 0.1+3), 3, 0)
	wantPrice(t, highestPrice(goals, 1, 514, nearestFirst, 50), 13500)
	wantPrice(t, highestPrice(goals, 1, 514, nearestFirst, 1000), 13000)
	if got := earliestMonths(goals, 1, 514, nearestFirst); deref(got) != 49 {
		t.Fatalf("kitchen months: got %v, want 49", deref(got))
	}
	for _, order := range fundingOrders {
		for i := range goals {
			if got := highestPrice(goals, i, 0, order, 50); got != nil {
				t.Fatalf("%s, goal %d: a price of %v with nothing available", order, i, *got)
			}
			if got := earliestMonths(goals, i, 0, order); got != nil {
				t.Fatalf("%s, goal %d: %d months with nothing available", order, i, *got)
			}
		}
		if got := highestPrice([]planGoal{japan, card}, 1, 5000, order, 50); got != nil {
			t.Fatalf("%s: a debt has a price of %v", order, *got)
		}
	}
}

func wantPrice(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("price: got %v, want %v", got, want)
	}
}

// Every line is checked against the plan it promises: at the line all goals
// finish on time, and one step past it a goal is late. A step can cost so
// little that every goal still ends within half a cent of its target, so the
// second part runs when the step misses at least 0.1% of the need. It leaves
// out goals whose target rises faster than their value: on a distant date they
// can finish early, also when underpaid.
func TestGoldLinesAreTheBestOnes(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	prices, dates, noPrices, noDates := 0, 0, 0, 0
	for range 600 {
		goals := randomPlan(r)
		for _, order := range fundingOrders {
			available := planNeed(goals, order) * (0.5 + r.Float64())
			onTime := func(i int, change func(*planGoal)) bool {
				changed := slices.Clone(goals)
				change(&changed[i])
				return firstLate(changed, runPlan(changed, available, order)) < 0
			}
			// tooMuch checks that a changed plan is past the line, and
			// reports whether it showed a late goal.
			tooMuch := func(i int, change func(*planGoal)) bool {
				changed := slices.Clone(goals)
				change(&changed[i])
				need := planNeed(changed, order)
				if need <= available {
					t.Fatalf("%s: %v still covers a step past the line of goal %d: %+v", order, available, i, changed)
				}
				outpaced := goals[i].kind == planGrowing && goals[i].inflation > goals[i].annualReturn
				if available > need*0.999 || outpaced {
					return false
				}
				if onTime(i, change) {
					t.Fatalf("%s: with %v all goals are on time a step past the line of goal %d: %+v", order, available, i, changed)
				}
				return true
			}
			for i, goal := range goals {
				if goal.kind != planDebt {
					next := (math.Floor(goal.value/50) + 1) * 50
					if price := highestPrice(goals, i, available, order, 50); price == nil {
						if tooMuch(i, func(g *planGoal) { g.target = next }) {
							noPrices++
						}
					} else {
						next = *price + 50
						if !onTime(i, func(g *planGoal) { g.target = *price }) {
							t.Fatalf("%s: with %v a goal is late at the price %v of goal %d: %+v", order, available, *price, i, goals)
						}
						if tooMuch(i, func(g *planGoal) { g.target = next }) {
							prices++
						}
					}
				}
				if months := earliestMonths(goals, i, available, order); months == nil {
					if tooMuch(i, func(g *planGoal) { g.months = 1200 }) {
						noDates++
					}
				} else {
					if !onTime(i, func(g *planGoal) { g.months = *months }) {
						t.Fatalf("%s: with %v a goal is late with %d months for goal %d: %+v", order, available, *months, i, goals)
					}
					if *months > 1 && tooMuch(i, func(g *planGoal) { g.months = *months - 1 }) {
						dates++
					}
				}
			}
		}
	}
	t.Logf("a late goal past %d prices and %d dates, and in %d plans without a price and %d without a date", prices, dates, noPrices, noDates)
	if min(prices, dates, noPrices, noDates) < 100 {
		t.Fatal("too few of one sort")
	}
}

func TestHighestPriceStep(t *testing.T) {
	for _, step := range []float64{0, -50} {
		if got := highestPrice([]planGoal{japan}, 0, 514, nearestFirst, step); got != nil {
			t.Fatalf("a price of %v in steps of %v", *got, step)
		}
	}
	// More steps than a float can count: the search must still end.
	if got := highestPrice([]planGoal{japan}, 0, 514, nearestFirst, 1e-9); got == nil || *got <= 0 {
		t.Fatalf("no price in tiny steps: %v", got)
	}
}

// A fixed payment that ends before the first plain date leaves its money to
// the plain goals, and the need counts on it.
func TestNeedSideBySideCountsFreedMoney(t *testing.T) {
	short := card
	short.months = 3
	goals := []planGoal{short, japan}
	need := planNeed(goals, sideBySide)
	nearly(t, "need", need, short.monthlyNeed(), 0.000_001)
	if got := planCoverage(800, need); got != 100 {
		t.Fatalf("coverage: got %d, want 100", got)
	}
	nearly(t, "extra", extraToCover(800, need), 0, 0)
	if i := firstLate(goals, runPlan(goals, 800, sideBySide)); i >= 0 {
		t.Fatalf("goal %d is late", i)
	}
}

func TestUnderpaidDebtKeepsItsPayment(t *testing.T) {
	for _, order := range fundingOrders {
		for available, want := range map[float64]int{100: 18, 40: 30, 1: 60} {
			wantFinish(t, runPlan([]planGoal{card}, available, order)[0], intPtr(want))
		}
	}
}

// Float noise is in proportion to the amounts, and no line may see a gap where
// another sees none.
func TestCoversLargeAmounts(t *testing.T) {
	need := 1e12 / 3
	if a := need * (1 - 1e-14); !planCovers(a, need) || planCoverage(a, need) != 100 || extraToCover(a, need) != 0 {
		t.Fatalf("float noise: covered %v, %d%%, extra %v", planCovers(a, need), planCoverage(a, need), extraToCover(a, need))
	}
	if a := need - 1000; planCovers(a, need) || planCoverage(a, need) != 99 || extraToCover(a, need) != 1000 {
		t.Fatalf("1000 short: covered %v, %d%%, extra %v", planCovers(a, need), planCoverage(a, need), extraToCover(a, need))
	}
}

// wantFinite fails on any output that is not a finite number.
func wantFinite(t *testing.T, goals []planGoal, available float64, order fundingOrder) {
	t.Helper()
	check := func(name string, v float64) {
		t.Helper()
		if !finite(v) {
			t.Fatalf("%s, %v available: %s is %v: %+v", order, available, name, v, goals)
		}
	}
	need := planNeed(goals, order)
	check("the need", need)
	check("the extra", extraToCover(available, need))
	if c := planCoverage(available, need); c < 0 || c > 100 {
		t.Fatalf("coverage %d: %+v", c, goals)
	}
	shares, unallocated := splitMonth(goals, nil, available, order)
	check("the unallocated money", unallocated)
	for i, o := range runPlan(goals, available, order) {
		check("a need", goals[i].monthlyNeed())
		check("a share", shares[i].paid)
		check("the most it can take", shares[i].most)
		check("this month", o.thisMonth)
		for _, v := range o.path {
			check("a path", v)
		}
		if price := highestPrice(goals, i, available, order, 50); price != nil {
			check("a price", *price)
		}
		earliestMonths(goals, i, available, order)
	}
}

// The largest amounts the plan calculates with, at any rate.
func TestExtremeAmountsStayFinite(t *testing.T) {
	plain := func(target float64, months int) planGoal {
		return planGoal{kind: planPlain, target: target, months: months}
	}
	for _, order := range fundingOrders {
		wantFinite(t, []planGoal{plain(1e12, 1), plain(0.006, 1200)}, 1000, order)
		wantFinite(t, []planGoal{plain(maximumAmount, 1), kitchen}, 514, order)
	}
	// The tiny goal still gets its share of what is left.
	outcomes := runPlan([]planGoal{plain(100, 1), plain(0.006, 1200)}, 1000, sideBySide)
	wantFinish(t, outcomes[1], intPtr(1))

	r := rand.New(rand.NewPCG(5, 6))
	pick := func(values ...float64) float64 { return values[r.IntN(len(values))] }
	for range 600 {
		goals := make([]planGoal, 1+r.IntN(4))
		for i := range goals {
			goals[i] = planGoal{
				kind:         planKind(r.IntN(3)),
				value:        pick(0, 0.001, 100, maximumAmount),
				target:       pick(0.006, 5000, maximumAmount),
				annualReturn: pick(-2, -1, -0.5, 0, 1e-17, 0.07, 0.5, 1e300),
				inflation:    pick(-1, 0, 1e-17, 0.03, 0.5, 1, 1e300),
				balance:      pick(0, 0.006, 2400, maximumAmount),
				debtRate:     pick(-1, 0, 1e-17, 1e-15, 0.18, 1, 1e300),
				minimum:      pick(0, 60, maximumAmount),
				months:       int(pick(1, 12, 1200)),
			}
		}
		available := pick(-maximumAmount, 0, 514, maximumAmount)
		for _, order := range fundingOrders {
			wantFinite(t, goals, available, order)
		}
	}
}

func TestDebtBelowInterest(t *testing.T) {
	debt := card
	debt.minimum = 30
	for _, order := range fundingOrders {
		o := runPlan([]planGoal{debt}, 0, order)[0]
		wantFinish(t, o, nil)
		nearly(t, "the balance grows", o.path[1], 2406, 0.000_001)
	}
}

func TestAlreadyComplete(t *testing.T) {
	for _, tc := range []struct {
		name string
		goal planGoal
	}{
		{"plain", planGoal{kind: planPlain, value: 5000, target: 5000, months: 12}},
		{"more than enough", planGoal{kind: planPlain, value: 6000, target: 5000, months: 12}},
		{"growing slower than prices", planGoal{kind: planGrowing, value: 5000, target: 5000, annualReturn: 0.01, inflation: 0.03, months: 12}},
		{"nothing owed", planGoal{kind: planDebt, debtRate: 0.18, minimum: 60, months: 12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range fundingOrders {
				nearly(t, "need", planNeed([]planGoal{tc.goal}, order), 0, 0)
				o := runPlan([]planGoal{tc.goal}, 514, order)[0]
				wantFinish(t, o, intPtr(0))
				nearly(t, "this month", o.thisMonth, 0, 0)
			}
		})
	}
}

func TestSplitMonth(t *testing.T) {
	for _, tc := range []struct {
		name        string
		goals       []planGoal
		amount      float64
		order       fundingOrder
		want        []float64
		unallocated float64
	}{
		{"the nearest goal takes all", []planGoal{japan, kitchen}, 514, nearestFirst, []float64{514, 0}, 0},
		{"more than the goal needs", []planGoal{japan}, 6000, nearestFirst, []float64{5000}, 1000},
		{"more than the goal needs, side by side", []planGoal{japan}, 6000, sideBySide, []float64{5000}, 1000},
		{"a debt comes first", []planGoal{card, japan}, 100, nearestFirst, []float64{100, 0}, 0},
		{"a debt comes first, side by side", []planGoal{japan, card}, 100, sideBySide, []float64{0, 100}, 0},
		{"in proportion", []planGoal{japan, kitchen}, 700, sideBySide, []float64{300, 400}, 0},
		{"what a full goal leaves goes to the other", []planGoal{japan, kitchen}, 14000, sideBySide, []float64{5000, 9000}, 0},
		{"the older of two equal dates", []planGoal{japan, japan}, 6000, nearestFirst, []float64{5000, 1000}, 0},
		{"less than nothing", []planGoal{japan}, -50, nearestFirst, []float64{0}, 0},
		{"no goals", nil, 100, nearestFirst, nil, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shares, unallocated := splitMonth(tc.goals, nil, tc.amount, tc.order)
			if len(shares) != len(tc.want) {
				t.Fatalf("got %v, want %v", shares, tc.want)
			}
			for i, want := range tc.want {
				nearly(t, fmt.Sprintf("goal %d", i), shares[i].paid, want, 0.000_001)
				nearly(t, "month 1 of the plan", runPlan(tc.goals, tc.amount, tc.order)[i].thisMonth, shares[i].paid, 0)
			}
			nearly(t, "unallocated", unallocated, tc.unallocated, 0.000_001)
		})
	}
}

// Money a goal has already is part of its share, however the goals share.
func TestSplitMonthAfterEarlierMoney(t *testing.T) {
	ofThisMonth := func(amounts ...float64) []earlierMoney {
		var out []earlierMoney
		for _, amount := range amounts {
			out = append(out, earlierMoney{thisMonth: amount, uncounted: amount})
		}
		return out
	}
	payment := card.monthlyNeed()
	for _, tc := range []struct {
		name        string
		goals       []planGoal
		earlier     []earlierMoney
		amount      float64
		order       fundingOrder
		want        []float64
		unallocated float64
	}{
		{"what is still missing", []planGoal{japan}, ofThisMonth(4900), 500, nearestFirst, []float64{100}, 400},
		{"full already", []planGoal{japan, kitchen}, ofThisMonth(5200, 0), 500, nearestFirst, []float64{0, 500}, 0},
		{"the rest of a fixed payment", []planGoal{card}, ofThisMonth(100), 500, nearestFirst, []float64{payment - 100}, 600 - payment},
		{"more than a fixed payment", []planGoal{card}, ofThisMonth(200), 500, nearestFirst, []float64{0}, 500},
		{"money of the next month is no payment of this one", []planGoal{card}, []earlierMoney{{uncounted: 100}}, 500, nearestFirst, []float64{payment}, 500 - payment},
		{"but it fills the goal", []planGoal{japan}, []earlierMoney{{uncounted: 4900}}, 500, nearestFirst, []float64{100}, 400},
		{"money that is in the value", []planGoal{{kind: planGrowing, value: 900, target: 1000, months: 1}}, []earlierMoney{{thisMonth: 30}}, 500, nearestFirst, []float64{70}, 430},
		// Japan needs 416.67 a month and the kitchen 555.56, so 3 to 4.
		{"side by side", []planGoal{japan, kitchen}, ofThisMonth(100, 0), 600, sideBySide, []float64{200, 400}, 0},
		{"side by side, one is ahead", []planGoal{japan, kitchen}, ofThisMonth(0, 500), 200, sideBySide, []float64{200, 0}, 0},
		{"side by side, one is nearly full", []planGoal{japan, kitchen}, ofThisMonth(4950, 0), 9000, sideBySide, []float64{50, 8950}, 0},
		{"side by side, too much", []planGoal{japan, kitchen}, ofThisMonth(4950, 19000), 9000, sideBySide, []float64{50, 1000}, 7950},
		{"side by side, nothing before", []planGoal{japan, kitchen}, ofThisMonth(0, 0), 14000, sideBySide, []float64{5000, 9000}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shares, unallocated := splitMonth(tc.goals, tc.earlier, tc.amount, tc.order)
			for i, want := range tc.want {
				nearly(t, fmt.Sprintf("goal %d", i), shares[i].paid, want, 0.000_001)
			}
			nearly(t, "unallocated", unallocated, tc.unallocated, 0.000_001)
		})
	}
}

// However a month's money comes, no goal gets more than it can take, side by
// side they end up at the same share of their needs, and all of it is somewhere.
func TestSplitMonthInParts(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	for range 2000 {
		goals := randomPlan(r)
		first, second := 2000*r.Float64(), 2000*r.Float64()
		for _, order := range fundingOrders {
			whole, _ := splitMonth(goals, nil, first+second, order)
			parts, left := splitMonth(goals, nil, first, order)
			earlier := make([]earlierMoney, len(goals))
			for i := range parts {
				earlier[i] = earlierMoney{thisMonth: parts[i].paid, uncounted: parts[i].paid}
			}
			rest, unallocated := splitMonth(goals, earlier, left+second, order)
			sum := unallocated
			for i := range goals {
				sum += rest[i].paid
				nearly(t, "in two parts", parts[i].paid+rest[i].paid, whole[i].paid, 0.006)
				if rest[i].paid < 0 || rest[i].paid > rest[i].most {
					t.Errorf("paid %v of at most %v", rest[i].paid, rest[i].most)
				}
			}
			nearly(t, "all of it", sum, left+second, 0.000_01)
		}
	}
}

// The parts are whole cents and add up, and none is more than its goal can take.
func TestShareOutToTheCent(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 10))
	isWhole := func(v float64) bool { return math.Abs(v*100-math.Round(v*100)) < 0.000_1 }
	for range 5000 {
		var goals []plannedGoal
		for _, g := range randomPlan(r) {
			goals = append(goals, plannedGoal{row: &goalplanningdb.FinancialGoal{BaseCurrency: "EUR"}, goal: g, rate: 1})
		}
		amount := math.Round(200_000*r.Float64()*r.Float64()) / 100
		for _, order := range fundingOrders {
			parts, unallocated := shareOut(goals, amount, "EUR", order)
			engine := make([]planGoal, len(goals))
			for i := range goals {
				engine[i] = goals[i].goal
			}
			shares, _ := splitMonth(engine, nil, amount, order)
			sum := unallocated
			for i, part := range parts {
				sum += part
				if !isWhole(part) || part < 0 || part > shares[i].most+0.005_001 || math.Abs(part-shares[i].paid) > 0.03 {
					t.Errorf("part %v of %v, at most %v", part, shares[i].paid, shares[i].most)
				}
			}
			if !isWhole(unallocated) || unallocated < 0 {
				t.Errorf("unallocated %v", unallocated)
			}
			nearly(t, "all of it", sum, amount, 0.000_01)
		}
	}
}

// No cent stays while a goal that is paid needs it, unless it is worth less than
// the smallest amount of the goal's own currency. None gets more than half a
// cent, or half a unit of its own currency, too much. The amounts are close to
// all that the goals can take, where some are full and rounding decides.
func TestShareOutLeavesNoCentAGoalNeeds(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	currencies := []struct {
		code string
		rate float64
	}{{"EUR", 1}, {"EUR", 1}, {"USD", 0.8}, {"HUF", 0.0025}, {"KWD", 3.1}, {"JPY", 0.006}}
	for n := range 4000 {
		var goals []plannedGoal
		var engine []planGoal
		sameCurrency := true
		for _, g := range randomPlan(r) {
			c := currencies[0]
			if n%2 == 1 {
				c = currencies[r.IntN(len(currencies))]
			}
			sameCurrency = sameCurrency && c.rate == 1
			goals = append(goals, plannedGoal{row: &goalplanningdb.FinancialGoal{BaseCurrency: c.code}, goal: g, rate: c.rate})
			engine = append(engine, g)
		}
		for _, order := range fundingOrders {
			all, _ := splitMonth(engine, nil, 1e9, order)
			most := 0.0
			for _, share := range all {
				most += share.most
			}
			amount := roundMoney(math.Max(0, most+0.1*r.Float64()-0.07), "EUR")
			shares, _ := splitMonth(engine, nil, amount, order)
			parts, unallocated := shareOut(goals, amount, "EUR", order)
			sum, noise := unallocated, 0.000_01
			for i, part := range parts {
				rate := goals[i].rate
				smallest := 0.01
				if goals[i].row.BaseCurrency == "JPY" {
					smallest = 1
				}
				half := smallest / 2 * rate
				sum += part * rate
				if rate != 1 {
					noise += 0.005 + half
				}
				if part*rate > shares[i].most+math.Max(0.005, half)+0.000_01 {
					t.Errorf("part %v is worth %v, at most %v", part, part*rate, shares[i].most)
				}
				if unallocated >= 2*half-0.000_01 && shares[i].paid > 0 && part*rate < shares[i].most-math.Max(0.005, half)-0.000_01 {
					t.Errorf("%v of %v stay, and a goal with %v needs %v", unallocated, amount, part*rate, shares[i].most)
				}
			}
			nearly(t, "all of it", sum, amount, noise)
			if sameCurrency {
				nearly(t, "all of it, to the cent", roundMoney(sum, "EUR"), amount, 0.000_01)
			}
		}
	}
}

// The last cents go only to goals that are paid and can use them.
func TestShareOutTheLastCent(t *testing.T) {
	goal := func(currency string, rate, target float64) plannedGoal {
		return plannedGoal{
			row:  &goalplanningdb.FinancialGoal{BaseCurrency: currency},
			goal: planGoal{kind: planPlain, target: target, months: 12}, rate: rate,
		}
	}
	euros, dinars, yen := goal("EUR", 1, 900), goal("KWD", 3, 900), goal("JPY", 1, 900)
	third := goal("EUR", 1, 1.0/3)
	for _, tc := range []struct {
		name        string
		goals       []plannedGoal
		amount      float64
		currency    string
		order       fundingOrder
		want        []float64
		unallocated float64
	}{
		// A cent is too little for another 0.01 dinars.
		{"a goal that cannot use it passes it on", []plannedGoal{euros, euros, dinars}, 100, "EUR", sideBySide, []float64{33.33, 33.34, 11.11}, 0},
		{"nobody can use it", []plannedGoal{dinars, dinars, dinars}, 100, "EUR", sideBySide, []float64{11.11, 11.11, 11.11}, 0.01},
		// The first three take all of it, but for 1e-16.
		{"a goal that is not paid", []plannedGoal{third, third, third, euros}, 1, "EUR", nearestFirst, []float64{0.33, 0.33, 0.33, 0}, 0.01},
		{"half a cent is paid", []plannedGoal{euros, euros}, 0.01, "EUR", sideBySide, []float64{0.01, 0}, 0},
		{"half a yen is paid", []plannedGoal{yen, yen}, 1, "JPY", sideBySide, []float64{1, 0}, 0},
		{"a third of a yen is not", []plannedGoal{yen, yen, yen}, 1, "JPY", sideBySide, []float64{0, 0, 0}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, unallocated := shareOut(tc.goals, tc.amount, tc.currency, tc.order)
			if !slices.Equal(parts, tc.want) || unallocated != tc.unallocated {
				t.Errorf("got %v and %v left, want %v and %v", parts, unallocated, tc.want, tc.unallocated)
			}
		})
	}
}

// randomPlan is 1 to 5 goals of all kinds. What is left to pay stays far above
// the half cent within which a goal counts as complete: values are at most
// half of the target, and a minimum payment covers at most nine tenths of the
// level payment, or all of it.
func randomPlan(r *rand.Rand) []planGoal {
	goals := make([]planGoal, 1+r.IntN(5))
	for i := range goals {
		amount := 100 + 50_000*r.Float64()*r.Float64()
		g := planGoal{kind: planKind(r.IntN(3)), months: 1 + r.IntN(60)}
		switch g.kind {
		case planPlain:
			g.target, g.value = amount, amount*0.5*r.Float64()
		case planGrowing:
			g.target, g.value = amount, amount*0.5*r.Float64()
			g.annualReturn, g.inflation = 0.1*r.Float64(), 0.05*r.Float64()
		case planDebt:
			g.balance, g.debtRate = amount, 0.3*r.Float64()
			share := 0.9 * r.Float64()
			if r.IntN(10) == 0 {
				share = 1.2
			}
			g.minimum = share * debtPayment(g.balance, g.debtRate, g.months)
		}
		goals[i] = g
	}
	return goals
}

// firstLate is the first goal that finishes after its date, or -1.
func firstLate(goals []planGoal, outcomes []planOutcome) int {
	for i, o := range outcomes {
		if o.finish == nil || *o.finish > goals[i].months {
			return i
		}
	}
	return -1
}

// The need is enough, and nothing less is.
func TestNeedIsExact(t *testing.T) {
	for _, order := range fundingOrders {
		t.Run(string(order), func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, 2))
			checked := 0
			for n := range 20_000 {
				goals := randomPlan(r)
				need := planNeed(goals, order)
				if i := firstLate(goals, runPlan(goals, need, order)); i >= 0 {
					t.Fatalf("plan %d: goal %d is late with the need %v: %+v", n, i, need, goals)
				}
				if need == 0 {
					continue
				}
				checked++
				if firstLate(goals, runPlan(goals, need*0.999, order)) < 0 {
					t.Fatalf("plan %d: no goal is late with 0.1%% less than the need %v: %+v", n, need, goals)
				}
			}
			if checked < 15_000 {
				t.Fatalf("only %d plans have a need", checked)
			}
		})
	}
}

func BenchmarkGoldLines50Goals(b *testing.B) {
	r := rand.New(rand.NewPCG(3, 4))
	goals := make([]planGoal, 50)
	for i := range goals {
		goals[i] = randomPlan(r)[0]
		goals[i].months = 600 - r.IntN(60)
	}
	for _, order := range fundingOrders {
		// Exactly enough is the slow case: every date is searched for long.
		available := planNeed(goals, order)
		b.Run(string(order), func(b *testing.B) {
			for b.Loop() {
				for i := range goals {
					highestPrice(goals, i, available, order, 50)
					earliestMonths(goals, i, available, order)
				}
			}
		})
	}
}
