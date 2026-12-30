package goalplanning

import (
	"math"
	"slices"
)

// The money plan: what all active goals ask for each month, whether the money
// available covers it, and what would close the gap. Everything here is a pure
// calculation over the goals as they stand at the start of the open month.
// Month 1 is the open month, and a payment counts at the end of its month.

// fundingOrder decides how goals without a fixed payment share the money.
type fundingOrder string

const (
	// nearestFirst gives everything to the goal with the nearest date until it
	// is complete, then goes on to the next.
	nearestFirst fundingOrder = "nearest_first"
	// sideBySide pays into all goals at once, in proportion to their needs.
	sideBySide fundingOrder = "side_by_side"
)

func (fundingOrder) SwiftEnum() (string, []string, bool) {
	return "FundingOrder", []string{string(nearestFirst), string(sideBySide)}, false
}

// planKind is how money moves in a goal.
type planKind int

const (
	planPlain   planKind = iota // savings without interest, paid in any amounts
	planGrowing                 // savings or investments with a yearly return
	planDebt                    // a debt whose minimum payment is already paid from elsewhere
)

// maximumPlanMonths bounds every walk through a plan's future.
const maximumPlanMonths = 1200

// maximumPrice bounds the search for the highest price a plan covers.
const maximumPrice = 1e12

// planNoise is the float noise that comparisons and rounding allow for.
const planNoise = 1e-9

// planGoal is one active goal at the start of the open month, in the plan's
// currency.
type planGoal struct {
	kind          planKind
	value, target float64 // plain and growing
	annualReturn  float64 // growing: effective yearly rate
	inflation     float64 // growing: yearly rise of the target
	balance       float64 // debt
	debtRate      float64 // debt: yearly rate, charged monthly as rate/12
	minimum       float64 // debt: monthly payment that is not the plan's money
	months        int     // payments up to its date, both ends included, at least 1
}

// planTolerance is how far below amount a goal still counts as complete.
func planTolerance(amount float64) float64 { return math.Max(0.005, amount*planNoise) }

// complete reports whether the goal needs no more money at all.
func (g planGoal) complete() bool {
	if g.kind == planDebt {
		return g.balance <= planTolerance(g.balance)
	}
	return g.target-g.value <= planTolerance(g.target)
}

// monthlyNeed is the level payment that completes the goal by its date. For a
// debt it comes on top of the minimum payment.
func (g planGoal) monthlyNeed() float64 {
	if g.complete() {
		return 0
	}
	months := max(1, g.months)
	switch g.kind {
	case planGrowing:
		// The only error is a horizon below one month.
		payment, _ := requiredMonthlyContribution(g.value, g.target, g.annualReturn, months, 0, g.inflation)
		return payment
	case planDebt:
		return math.Max(0, debtPayment(g.balance, g.debtRate, months)-g.minimum)
	default:
		return (g.target - g.value) / float64(months)
	}
}

// planDemand is what a goal asks of the plan. A fixed demand is a level payment
// every month. The others only need their total by their date.
type planDemand struct {
	monthly float64
	months  int
	fixed   bool
}

func (g planGoal) demand() planDemand {
	return planDemand{monthly: g.monthlyNeed(), months: max(1, g.months), fixed: g.kind != planPlain}
}

// dueBy is the money the goal must have received by the end of month.
func (d planDemand) dueBy(month int) float64 {
	switch {
	case d.fixed:
		return d.monthly * float64(min(d.months, month))
	case d.months <= month:
		return d.monthly * float64(d.months)
	default:
		return 0
	}
}

// planRest is a plan without one of its goals. It keeps the sums that do not
// depend on that goal, so many versions of it can be tried.
type planRest struct {
	order   fundingOrder
	demands []planDemand
	due     []float64 // money due by the date of each demand
	monthly float64   // sum of the monthly needs
}

func restOfPlan(goals []planGoal, without int, order fundingOrder) planRest {
	rest := planRest{order: order, demands: make([]planDemand, 0, len(goals))}
	for i, g := range goals {
		if i != without {
			d := g.demand()
			rest.demands = append(rest.demands, d)
			rest.monthly += d.monthly
		}
	}
	rest.due = make([]float64, len(rest.demands))
	for i, d := range rest.demands {
		rest.due[i] = rest.dueBy(d.months)
	}
	return rest
}

func (r planRest) dueBy(month int) float64 {
	sum := 0.0
	for _, d := range r.demands {
		sum += d.dueBy(month)
	}
	return sum
}

// needWith is the monthly money the plan needs when goal is added to it. Side
// by side that is the sum of the monthly needs. Nearest first it is the highest
// average, over every goal's date, of the money due by then.
func (r planRest) needWith(goal planDemand) float64 {
	if r.order == sideBySide {
		return r.monthly + goal.monthly
	}
	need := (r.dueBy(goal.months) + goal.dueBy(goal.months)) / float64(goal.months)
	for i, d := range r.demands {
		need = math.Max(need, (r.due[i]+goal.dueBy(d.months))/float64(d.months))
	}
	return need
}

// planNeed is a monthly amount that completes every goal by its date. Nearest
// first it is the smallest one. Side by side it is a safe amount, not always
// the smallest: when a fixed payment ends before the first date of a plain
// goal, its money goes to the plain goals from then on, and they can finish on
// time with less. In both orders an almost complete goal whose target rises
// faster than its value can also do with less, because it finishes early.
func planNeed(goals []planGoal, order fundingOrder) float64 {
	if len(goals) == 0 {
		return 0
	}
	return restOfPlan(goals, 0, order).needWith(goals[0].demand())
}

// planCovers reports whether available is enough for need.
func planCovers(available, need float64) bool { return available+planNoise >= need }

// planCoverage is the share of need that available covers, in whole percent.
func planCoverage(available, need float64) int {
	if need <= 0 {
		return 100
	}
	percent := math.Floor(available/need*100 + planNoise)
	return int(math.Max(0, math.Min(100, percent)))
}

// extraToCover is the monthly money missing to cover need, in whole units.
func extraToCover(available, need float64) float64 {
	if need <= 0 {
		return 0
	}
	return math.Max(0, math.Ceil(need-available-planNoise))
}

// highestPrice is the highest target of goal i, a multiple of step, with which
// available covers the plan. It is nil when no price is low enough, and for a
// debt.
func highestPrice(goals []planGoal, i int, available float64, order fundingOrder, step float64) *float64 {
	goal := goals[i]
	if goal.kind == planDebt {
		return nil
	}
	rest := restOfPlan(goals, i, order)
	covers := func(price float64) bool {
		goal.target = price
		return planCovers(available, rest.needWith(goal.demand()))
	}
	if !covers(goal.value) {
		return nil
	}
	// The need rises with the price: covered stays below the limit, and
	// tooHigh above it.
	last := math.Floor(maximumPrice / step)
	covered := math.Min(last, math.Max(0, math.Floor(goal.value/step)))
	tooHigh := covered + 1
	for tooHigh <= last && covers(tooHigh*step) {
		covered, tooHigh = tooHigh, tooHigh*2
	}
	tooHigh = math.Min(tooHigh, last+1)
	for tooHigh-covered > 1 {
		middle := math.Floor((covered + tooHigh) / 2)
		if covers(middle * step) {
			covered = middle
		} else {
			tooHigh = middle
		}
	}
	if covered == 0 {
		return nil
	}
	price := covered * step
	return &price
}

// earliestMonths is the nearest date of goal i, as a number of payments, with
// which available covers the plan. It is nil when no date is late enough. A
// later date can cost a debt more in total, so every month is tried in turn.
func earliestMonths(goals []planGoal, i int, available float64, order fundingOrder) *int {
	goal := goals[i]
	rest := restOfPlan(goals, i, order)
	if !planCovers(available, rest.needWith(planDemand{months: 1})) {
		return nil
	}
	for months := 1; months <= maximumPlanMonths; months++ {
		goal.months = months
		if planCovers(available, rest.needWith(goal.demand())) {
			return intPtr(months)
		}
	}
	return nil
}

// planOutcome is what a plan does for one goal.
type planOutcome struct {
	thisMonth float64   // what month 1 gives this goal
	finish    *int      // month number whose payment completes it; 0 = already complete; nil = not within 1200 months
	path      []float64 // value after months 0..months (debt: balance)
}

// planWalk moves a plan through time, one month at a time.
type planWalk struct {
	order  fundingOrder
	goals  []walkedGoal
	byDate []int // positions in goals, nearest date first
}

// walkedGoal is a goal on its way. The payment stays the one of month 1, also
// when the goal falls behind.
type walkedGoal struct {
	payment      float64
	fixed        bool
	debt         bool
	complete     bool
	amount       float64 // value, or balance of a debt
	target       float64
	growth       float64 // monthly factor on amount
	targetGrowth float64 // monthly factor on target
	minimum      float64
	tolerance    float64
}

func newPlanWalk(goals []planGoal, order fundingOrder) *planWalk {
	w := &planWalk{order: order, goals: make([]walkedGoal, len(goals)), byDate: make([]int, len(goals))}
	for i, g := range goals {
		walked := walkedGoal{
			payment: g.monthlyNeed(), fixed: g.kind != planPlain, complete: g.complete(),
			amount: g.value, target: g.target, growth: 1, targetGrowth: 1, tolerance: planTolerance(g.target),
		}
		switch g.kind {
		case planGrowing:
			walked.growth = 1 + monthlyRate(g.annualReturn)
			walked.targetGrowth = 1 + monthlyRate(g.inflation)
		case planDebt:
			walked.debt, walked.amount, walked.target = true, g.balance, 0
			walked.growth, walked.minimum = 1+g.debtRate/12, g.minimum
			walked.tolerance = planTolerance(g.balance)
		}
		w.goals[i], w.byDate[i] = walked, i
	}
	slices.SortStableFunc(w.byDate, func(a, b int) int { return goals[a].months - goals[b].months })
	return w
}

// grow adds a month of return, or of interest less the minimum payment.
func (g *walkedGoal) grow() {
	g.amount *= g.growth
	g.target *= g.targetGrowth
	if g.debt {
		g.amount = math.Max(0, g.amount-g.minimum)
	}
}

// missing is the payment that completes the goal now.
func (g *walkedGoal) missing() float64 {
	switch {
	case g.complete:
		return 0
	case g.debt:
		return g.amount
	default:
		return math.Max(0, g.target-g.amount)
	}
}

func (g *walkedGoal) pay(amount float64) {
	if g.debt {
		g.amount -= amount
	} else {
		g.amount += amount
	}
	g.complete = g.complete || g.missing() <= g.tolerance
}

// step moves every goal by one month and shares available between them. Fixed
// payments come first. It returns what each goal got and what is left.
func (w *planWalk) step(available float64) (paid []float64, left float64) {
	paid, left = make([]float64, len(w.goals)), math.Max(0, available)
	weights := 0.0
	for i := range w.goals {
		g := &w.goals[i]
		g.grow()
		if !g.fixed && !g.complete {
			weights += g.payment
		}
	}
	give := func(i int, most float64) {
		paid[i] = math.Min(left, math.Min(most, w.goals[i].missing()))
		left -= paid[i]
		w.goals[i].pay(paid[i])
	}
	for _, i := range w.byDate {
		if w.goals[i].fixed {
			give(i, w.goals[i].payment)
		}
	}
	for _, i := range w.byDate {
		g := &w.goals[i]
		if g.fixed || g.complete {
			continue
		}
		most := left
		if w.order == sideBySide {
			// Proportional payments leave the goal with the nearest date
			// closest to completion, so one pass hands on all it leaves.
			most = left * g.payment / weights
			weights -= g.payment
		}
		give(i, most)
	}
	return paid, left
}

// splitMonth shares the money of the open month between the goals.
func splitMonth(goals []planGoal, amount float64, order fundingOrder) (perGoal []float64, unallocated float64) {
	return newPlanWalk(goals, order).step(amount)
}

// runPlan pays available into the goals every month until all are complete.
func runPlan(goals []planGoal, available float64, order fundingOrder) []planOutcome {
	outcomes := make([]planOutcome, len(goals))
	w := newPlanWalk(goals, order)
	lastDate, open := 0, 0
	for i, g := range goals {
		outcomes[i].path = append(make([]float64, 0, max(0, g.months)+1), w.goals[i].amount)
		lastDate = max(lastDate, g.months)
		if w.goals[i].complete {
			outcomes[i].finish = intPtr(0)
		} else {
			open++
		}
	}
	for month := 1; month <= lastDate || (open > 0 && month <= maximumPlanMonths); month++ {
		paid, _ := w.step(available)
		for i, g := range goals {
			o := &outcomes[i]
			if month == 1 {
				o.thisMonth = paid[i]
			}
			if month <= g.months {
				o.path = append(o.path, w.goals[i].amount)
			}
			if o.finish == nil && w.goals[i].complete && month <= maximumPlanMonths {
				o.finish = intPtr(month)
				open--
			}
		}
	}
	return outcomes
}
