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

// maximumPlanMonths is how far ahead a goal's completion is looked for, also
// that of a debt on its minimum payment, and the latest date earliestMonths
// tries. runPlan also walks to the last date of the goals, so callers keep their
// months within it.
const maximumPlanMonths = 1200

// maximumPriceSteps is how far a float64 counts without gaps.
const maximumPriceSteps = 1 << 53

// planNoise is the float noise that comparisons and rounding allow for, and
// planRelativeNoise is the same as a share of large amounts.
const (
	planNoise         = 1e-9
	planRelativeNoise = 1e-12
)

// maximumPlanRate limits the yearly rates the calculation reads from a goal. It
// is far beyond any real goal and keeps every result finite. Amounts need no
// limit here, because callers pass calculable ones only.
const maximumPlanRate = 10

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
	pathMonths    int     // how far the path of its outcome goes, if that is beyond its date
}

// planTolerance is how far below amount a goal still counts as complete.
func planTolerance(amount float64) float64 { return math.Max(0.005, amount*planNoise) }

// bounded is the goal with its rates within what the calculation can handle.
func (g planGoal) bounded() planGoal {
	for _, rate := range []*float64{&g.annualReturn, &g.inflation, &g.debtRate} {
		*rate = math.Max(-1, math.Min(maximumPlanRate, *rate))
	}
	return g
}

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
	g = g.bounded()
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

// open reports whether the goal shares the money that fixed payments leave.
func (d planDemand) open() bool { return !d.fixed && d.monthly > 0 }

// planRest is a plan without one of its goals. It keeps the sums that do not
// depend on that goal, so many versions of it can be tried.
type planRest struct {
	order   fundingOrder
	demands []planDemand
	due     []float64 // money due by the date of each demand
	fixed   float64   // sum of the fixed payments
	shared  float64   // sum of the monthly needs of the open plain goals
	first   int       // nearest date of an open plain goal
}

func restOfPlan(goals []planGoal, without int, order fundingOrder) planRest {
	rest := planRest{order: order, demands: make([]planDemand, 0, len(goals)), first: math.MaxInt}
	for i, g := range goals {
		if i != without {
			d := g.demand()
			rest.demands = append(rest.demands, d)
			rest.fixed, rest.shared, rest.first = rest.sumsWith(d)
		}
	}
	rest.due = make([]float64, len(rest.demands))
	for i, d := range rest.demands {
		rest.due[i] = rest.dueBy(d.months)
	}
	return rest
}

// sumsWith is fixed, shared and first with goal added to them.
func (r planRest) sumsWith(goal planDemand) (fixed, shared float64, first int) {
	switch {
	case goal.fixed:
		return r.fixed + goal.monthly, r.shared, r.first
	case goal.open():
		return r.fixed, r.shared + goal.monthly, min(r.first, goal.months)
	default:
		return r.fixed, r.shared, r.first
	}
}

func (r planRest) dueBy(month int) float64 {
	sum := 0.0
	for _, d := range r.demands {
		sum += d.dueBy(month)
	}
	return sum
}

// needWith is the monthly money the plan needs when goal is added to it.
func (r planRest) needWith(goal planDemand) float64 {
	if r.order == sideBySide {
		return r.needSideBySide(goal)
	}
	// The highest average, over every goal's date, of the money due by then.
	need := (r.dueBy(goal.months) + goal.dueBy(goal.months)) / float64(goal.months)
	for i, d := range r.demands {
		need = math.Max(need, (r.due[i]+goal.dueBy(d.months))/float64(d.months))
	}
	return need
}

// needSideBySide covers the fixed payments from month 1, and the plain goals
// with what those leave. Plain goals share in proportion to their monthly
// needs, so they complete in the order of their dates and the first date is the
// hardest to meet. Until then the fixed payments cost their average, which is
// less than their sum when one ends earlier.
func (r planRest) needSideBySide(goal planDemand) float64 {
	fixed, shared, first := r.sumsWith(goal)
	if shared == 0 {
		return fixed
	}
	due := 0.0
	if goal.fixed {
		due = goal.dueBy(first)
	}
	for _, d := range r.demands {
		if d.fixed {
			due += d.dueBy(first)
		}
	}
	return math.Max(fixed, shared+due/float64(first))
}

// planNeed is the smallest monthly amount that completes every goal by its date.
// The exception is a growing goal whose target rises faster than its value. It
// can reach the target before its date, and then does with less.
func planNeed(goals []planGoal, order fundingOrder) float64 {
	if len(goals) == 0 {
		return 0
	}
	return restOfPlan(goals, 0, order).needWith(goals[0].demand())
}

// needNoise is the float noise to expect in need.
func needNoise(need float64) float64 { return math.Max(planNoise, need*planRelativeNoise) }

// planCovers reports whether available is enough for need.
func planCovers(available, need float64) bool { return available+needNoise(need) >= need }

// planCoverage is the share of need that available covers, in whole percent.
func planCoverage(available, need float64) int {
	if need <= 0 || planCovers(available, need) {
		return 100
	}
	percent := math.Floor(available/need*100 + planNoise)
	return int(math.Max(0, math.Min(99, percent)))
}

// extraToCover is the monthly money missing to cover need, in whole units.
func extraToCover(available, need float64) float64 {
	if need <= 0 || planCovers(available, need) {
		return 0
	}
	return math.Ceil(need - available - needNoise(need))
}

// highestPrice is the highest target of goal i, a multiple of step, with which
// available covers the plan. It is nil when no price is low enough, for a debt,
// and without a positive step.
func highestPrice(goals []planGoal, i int, available float64, order fundingOrder, step float64) *float64 {
	goal := goals[i]
	if goal.kind == planDebt || step <= 0 {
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
	last := math.Min(maximumPriceSteps, math.Floor(maximumAmount/step))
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
// The exception is the one of planNeed: a growing goal whose target rises faster
// than its value can be on time with less than its need. The month is then too
// late, or nil although a date would do.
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
	path      []float64 // value after months 0..months, or 0..pathMonths (debt: balance), for the projected line of the goal and its value on its date
}

// planWalk moves a plan through time, one month at a time.
type planWalk struct {
	order   fundingOrder
	goals   []walkedGoal
	byDate  []int     // positions in goals, nearest date first
	weights []float64 // for each place in byDate, the payments of the open plain goals from there on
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
	w := &planWalk{order: order, goals: make([]walkedGoal, len(goals)), byDate: make([]int, len(goals)), weights: make([]float64, len(goals))}
	for i, g := range goals {
		g = g.bounded()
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

// maximumWalkedAmount stops a debt that nobody pays from growing without end. At
// maximumPlanRate even a small one is infinite before maximumPlanMonths.
const maximumWalkedAmount = 1e300

// grow adds a month of return, or of interest less the minimum payment.
func (g *walkedGoal) grow() {
	g.amount = math.Min(maximumWalkedAmount, g.amount*g.growth)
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

// earlierMoney is what a goal got before the money of a month is shared.
type earlierMoney struct {
	thisMonth float64 // part of what the goal gets this month
	uncounted float64 // not in its value or balance yet
}

// monthShare is what a goal gets of the money of a month.
type monthShare struct {
	paid float64
	most float64 // what it would take if there was enough
}

// step moves every goal by one month and shares available between them. Fixed
// payments come first. What a goal got earlier is part of its share: earlier has
// an entry for each goal, or is nil. It returns the shares and what is left.
func (w *planWalk) step(available float64, earlier []earlierMoney) (shares []monthShare, left float64) {
	shares, left = make([]monthShare, len(w.goals)), math.Max(0, available)
	for i := range w.goals {
		w.goals[i].grow()
		if earlier != nil {
			w.goals[i].pay(earlier[i].uncounted)
		}
	}
	give := func(i int, amount, most float64) {
		paid := math.Min(left, math.Min(amount, most))
		shares[i] = monthShare{paid: paid, most: most}
		left -= paid
		w.goals[i].pay(paid)
	}
	for _, i := range w.byDate {
		if g := &w.goals[i]; g.fixed {
			payment := g.payment
			if earlier != nil {
				payment = math.Max(0, payment-earlier[i].thisMonth)
			}
			give(i, payment, math.Min(payment, g.missing()))
		}
	}
	weight := 0.0
	for place, i := range slices.Backward(w.byDate) {
		if g := w.goals[i]; !g.fixed && !g.complete {
			weight += g.payment
		}
		w.weights[place] = weight
	}
	level := 0.0
	if w.order == sideBySide && earlier != nil {
		level = w.levelAfter(earlier, left)
	}
	for place, i := range w.byDate {
		g := &w.goals[i]
		if g.fixed || g.complete {
			continue
		}
		amount := left
		switch {
		case w.order != sideBySide:
		case earlier != nil:
			amount = math.Max(0, level*g.payment-earlier[i].thisMonth)
		default:
			// Proportional payments leave the goal with the nearest date
			// closest to completion, so one pass hands on all it leaves.
			amount = left * (g.payment / w.weights[place])
		}
		give(i, amount, g.missing())
	}
	return shares, left
}

// levelAfter is how much of its monthly need each open plain goal has in the end
// when left is shared side by side, as a multiple of the need. A goal that has
// more already gets nothing, and none gets more than it misses.
func (w *planWalk) levelAfter(earlier []earlierMoney, left float64) float64 {
	var open []int
	var levels []float64 // where a goal starts to take money, and where it is full
	for i := range w.goals {
		if g := &w.goals[i]; !g.fixed && !g.complete {
			open = append(open, i)
			got := earlier[i].thisMonth
			levels = append(levels, got/g.payment, (got+g.missing())/g.payment)
		}
	}
	slices.Sort(levels)
	low, costOfLow := 0.0, 0.0
	for _, level := range levels {
		cost := 0.0
		for _, i := range open {
			g := &w.goals[i]
			cost += math.Max(0, math.Min(g.missing(), level*g.payment-earlier[i].thisMonth))
		}
		if cost > left {
			return low + (level-low)*(left-costOfLow)/(cost-costOfLow)
		}
		low, costOfLow = level, cost
	}
	return low // all of them are full
}

// splitMonth shares the money of the open month between the goals, which may
// have got some of it already.
func splitMonth(goals []planGoal, earlier []earlierMoney, amount float64, order fundingOrder) (shares []monthShare, unallocated float64) {
	return newPlanWalk(goals, order).step(amount, earlier)
}

// runPlan pays available into the goals every month until all are complete.
func runPlan(goals []planGoal, available float64, order fundingOrder) []planOutcome {
	outcomes := make([]planOutcome, len(goals))
	w := newPlanWalk(goals, order)
	lastMonth, open := 0, 0
	for i, g := range goals {
		pathMonths := max(0, g.months, g.pathMonths)
		outcomes[i].path = append(make([]float64, 0, pathMonths+1), w.goals[i].amount)
		lastMonth = max(lastMonth, pathMonths)
		if w.goals[i].complete {
			outcomes[i].finish = intPtr(0)
		} else {
			open++
		}
	}
	for month := 1; month <= lastMonth || (open > 0 && month <= maximumPlanMonths); month++ {
		shares, _ := w.step(available, nil)
		for i, g := range goals {
			o := &outcomes[i]
			if month == 1 {
				o.thisMonth = shares[i].paid
			}
			if month <= max(g.months, g.pathMonths) {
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
