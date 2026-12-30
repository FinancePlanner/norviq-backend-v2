package goalplanning

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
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

// Every line must be the best one that covers the plan: a step more, or a
// month less, does not.
func TestGoldLinesAreTheBestOnes(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	prices, dates := 0, 0
	for range 60 {
		goals := randomPlan(r)
		for _, order := range fundingOrders {
			available := planNeed(goals, order) * (0.5 + r.Float64())
			covered := func(i int, change func(*planGoal)) bool {
				changed := append([]planGoal(nil), goals...)
				change(&changed[i])
				return planNeed(changed, order) <= available+1e-9
			}
			for i := range goals {
				if price := highestPrice(goals, i, available, order, 50); price != nil {
					prices++
					if !covered(i, func(g *planGoal) { g.target = *price }) {
						t.Fatalf("price %v of goal %d is not covered: %+v", *price, i, goals)
					}
					if covered(i, func(g *planGoal) { g.target = *price + 50 }) {
						t.Fatalf("a price above %v of goal %d is covered too: %+v", *price, i, goals)
					}
				}
				months := earliestMonths(goals, i, available, order)
				last := 1200
				if months != nil {
					dates++
					last = *months - 1
					if !covered(i, func(g *planGoal) { g.months = *months }) {
						t.Fatalf("%d months for goal %d are not covered: %+v", *months, i, goals)
					}
				}
				for m := 1; m <= last; m++ {
					if covered(i, func(g *planGoal) { g.months = m }) {
						t.Fatalf("%d months for goal %d are covered, got %v: %+v", m, i, deref(months), goals)
					}
				}
			}
		}
	}
	if prices == 0 || dates == 0 {
		t.Fatalf("checked %d prices and %d dates", prices, dates)
	}
}

func TestDebtBelowInterest(t *testing.T) {
	debt := card
	debt.minimum = 30
	for _, order := range fundingOrders {
		start := time.Now()
		o := runPlan([]planGoal{debt}, 0, order)[0]
		wantFinish(t, o, nil)
		if took := time.Since(start); took > 100*time.Millisecond {
			t.Fatalf("took %v", took)
		}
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
			perGoal, unallocated := splitMonth(tc.goals, tc.amount, tc.order)
			if len(perGoal) != len(tc.want) {
				t.Fatalf("got %v, want %v", perGoal, tc.want)
			}
			for i, want := range tc.want {
				nearly(t, fmt.Sprintf("goal %d", i), perGoal[i], want, 0.000_001)
				nearly(t, "month 1 of the plan", runPlan(tc.goals, tc.amount, tc.order)[i].thisMonth, perGoal[i], 0)
			}
			nearly(t, "unallocated", unallocated, tc.unallocated, 0.000_001)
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

// fixedEndsFirst reports whether a fixed payment ends before the first date of
// a plain goal.
func fixedEndsFirst(goals []planGoal) bool {
	firstPlain, firstFixed := math.MaxInt, math.MaxInt
	for _, g := range goals {
		switch {
		case g.kind == planPlain:
			firstPlain = min(firstPlain, g.months)
		case g.monthlyNeed() > 0:
			firstFixed = min(firstFixed, g.months)
		}
	}
	return firstPlain != math.MaxInt && firstFixed < firstPlain
}

// The need is always enough. Nearest first, nothing less is.
func TestNeedIsExact(t *testing.T) {
	for _, tc := range []struct {
		order   fundingOrder
		atLeast int // plans that must be tried with less than the need
	}{{nearestFirst, 15_000}, {sideBySide, 5_000}} {
		t.Run(string(tc.order), func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, 2))
			checked := 0
			for n := range 20_000 {
				goals := randomPlan(r)
				need := planNeed(goals, tc.order)
				if i := firstLate(goals, runPlan(goals, need, tc.order)); i >= 0 {
					t.Fatalf("plan %d: goal %d is late with the need %v: %+v", n, i, need, goals)
				}
				// Side by side, the money of a fixed payment that has ended
				// goes to the plain goals. If that happens before the first
				// plain date, they can make up for a short start, so the sum
				// of the needs is more than the plan strictly takes.
				if need == 0 || (tc.order == sideBySide && fixedEndsFirst(goals)) {
					continue
				}
				checked++
				if firstLate(goals, runPlan(goals, need*0.999, tc.order)) < 0 {
					t.Fatalf("plan %d: no goal is late with 0.1%% less than the need %v: %+v", n, need, goals)
				}
			}
			t.Logf("%d plans tried with less than the need", checked)
			if checked < tc.atLeast {
				t.Fatalf("only %d plans tried with less than the need, want %d", checked, tc.atLeast)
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
