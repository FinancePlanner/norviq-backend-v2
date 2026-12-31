package goalplanning

import (
	"context"
	"math"
	"slices"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
)

// The goal screens (overview, progress, suggestions and the daily job) count
// each goal alone, from its own monthly contribution. For the goals on the plan
// of a user who set it up, they show what the plan does instead.

// goalPlan is what a plan does for the savings goals and debts on it. A nil one
// has no goals.
type goalPlan struct {
	failed    bool // it could not be calculated, so it has no goals either
	forecasts map[uuid.UUID]*goalForecast
}

// goalForecast is what the plan does for one goal.
type goalForecast struct {
	open   calendarMonth
	finish *int      // number of the payment that completes it, 1 in the open month; 0: complete; nil: none
	path   []float64 // saved, or paid off, after each payment from 0 on, in the goal's currency
	// keepsUp says that the goal does not fall below its value of today. Only a
	// debt nothing was logged to can: its interest can be more than is paid.
	keepsUp bool
}

// of is the forecast of a goal, or nil when it is not on the plan.
func (p *goalPlan) of(goal *goalplanningdb.FinancialGoal) *goalForecast {
	if p == nil {
		return nil
	}
	return p.forecasts[goal.ID]
}

// canBeOnPlan reports whether the screens can take the numbers of a goal from
// the plan. Those of an invested goal are always its own.
func canBeOnPlan(goal *goalplanningdb.FinancialGoal) bool {
	return goal.Status == statusActive && goalKind(goal.Kind) != kindInvest
}

// goalPlanFor is the plan behind goals, which are of one user. It is nil when
// none of them can be on it, before the user has saved settings, and while the
// money available is unknown. When the plan cannot be calculated it has no goals:
// the screens then show each goal alone. A request that was canceled or ran out
// of time gets its error.
func (s *service) goalPlanFor(ctx context.Context, userID uuid.UUID, goals []goalplanningdb.FinancialGoal) (*goalPlan, error) {
	canBe := func(g goalplanningdb.FinancialGoal) bool { return canBeOnPlan(&g) }
	if !slices.ContainsFunc(goals, canBe) {
		return nil, nil
	}
	plan, err := s.loadGoalPlan(ctx, userID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		if s.valuation.Logger != nil {
			s.valuation.Logger.Error("money plan failed, goals are shown without it", "user_id", apijson.FormatUUID(userID), "error", err)
		}
		return &goalPlan{failed: true}, nil
	}
	return plan, nil
}

func (s *service) loadGoalPlan(ctx context.Context, userID uuid.UUID) (*goalPlan, error) {
	// The language matters only before the settings are saved.
	b, err := s.loadPlanBasis(ctx, s.db, userID, "", nil)
	if err != nil || !b.saved {
		return nil, err
	}
	if err := b.apply(ctx, &planSettingsInput{}, true); err != nil {
		return nil, err
	}
	costs, err := s.yearlyCosts(ctx, userID)
	if err != nil {
		return nil, err
	}
	real, _, err := s.loadRealNumber(ctx, &b, costs)
	if err != nil || real.amount == nil {
		return nil, err
	}
	_, goals, _, err := s.loadPlanGoals(ctx, &b, nil)
	if err != nil {
		return nil, err
	}
	open, engine := b.openMonth(), engineGoals(goals)
	for i := range goals {
		// The line of a goal made in the month of its date ends a month later.
		firstPoint := monthOf(lineStart(goals[i].row, b.now))
		engine[i].pathMonths = min(int(firstPoint+1-open)+1, maximumPlanMonths)
	}
	plan := &goalPlan{forecasts: map[uuid.UUID]*goalForecast{}}
	for i, outcome := range runPlan(engine, b.available(*real.amount), fundingOrder(b.settings.FundingOrder)) {
		if canBeOnPlan(goals[i].row) {
			plan.forecasts[goals[i].row.ID] = goals[i].forecast(open, outcome)
		}
	}
	return plan, nil
}

// forecast is outcome in the currency of g.
func (g *plannedGoal) forecast(open calendarMonth, outcome planOutcome) *goalForecast {
	isDebt := g.goal.kind == planDebt
	f := &goalForecast{
		open: open, finish: outcome.finish, path: make([]float64, len(outcome.path)),
		keepsUp: !isDebt || g.logged+g.loggedLater > 0,
	}
	for i, amount := range outcome.path {
		amount /= g.rate
		if isDebt {
			amount = math.Max(0, g.row.TargetAmount-amount)
		}
		f.path[i] = math.Min(g.row.TargetAmount, amount)
	}
	return f
}

// monthsLeft counts the payments up to targetDate from now, or for a goal on the
// plan from the open month.
func (f *goalForecast) monthsLeft(goal *goalplanningdb.FinancialGoal, now, targetDate time.Time) int {
	if f == nil {
		return monthsLeft(goal, now, targetDate)
	}
	months, _ := paymentsLeft(f.open, monthOf(targetDate))
	return months
}

// state compares the month of the last payment with the goal's own.
func (f *goalForecast) state(targetDate time.Time) string {
	switch {
	case f.finish == nil:
		return driftInsufficientData
	case *f.finish == 0:
		return driftComplete
	}
	switch finish, target := paymentMonth(f.open, *f.finish), monthOf(targetDate); {
	case finish > target:
		return driftBehind
	case finish < target:
		return driftAhead
	default:
		return driftOnTrack
	}
}

// valueAfter is what the goal has at the end of month, which is not before the
// open one or not before this one. current is its value today.
func (f *goalForecast) valueAfter(month calendarMonth, target, current float64) float64 {
	payments := int(month-f.open) + 1
	if f.finish != nil && payments >= *f.finish {
		return target
	}
	value := f.path[max(0, min(payments, len(f.path)-1))]
	if f.keepsUp {
		value = math.Max(value, current)
	}
	return value
}

// project replaces the projection of p, which is that of goal alone, with the
// one of the plan. What the goal has and what was planned stay.
func (f *goalForecast) project(p *Progress, goal *goalplanningdb.FinancialGoal, now time.Time) {
	thisMonth, target := monthOf(now), monthOf(goal.TargetDate)
	p.ProjectedCompletionDate, p.DriftMonths, p.DriftState = nil, nil, f.state(goal.TargetDate)
	if f.finish != nil {
		finish := paymentMonth(f.open, *f.finish)
		p.DriftMonths = intPtr(int(finish - target))
		// The open month can be over.
		done := (finish + 1).start().AddDate(0, 0, -1)
		if done.Before(now) {
			done = now
		}
		date := dateString(done)
		p.ProjectedCompletionDate = &date
	}

	// The points of a line are one calendar month apart. That of this month is
	// today's value.
	firstPoint := monthOf(lineStart(goal, now))
	for i := range p.Trajectory {
		switch month := firstPoint + calendarMonth(i); {
		case month == thisMonth:
			p.Trajectory[i].ProjectedValue = p.CurrentValue
		case month > thisMonth:
			p.Trajectory[i].ProjectedValue = f.valueAfter(month, goal.TargetAmount, p.CurrentValue)
		}
	}
	// The value at the date is that at the end of its month. A date before the
	// open month is over, so it has today's value, unless the goal is complete.
	switch {
	case p.DriftState == driftComplete:
		p.ProjectedValueAtTarget = goal.TargetAmount
	case target >= f.open:
		p.ProjectedValueAtTarget = f.valueAfter(target, goal.TargetAmount, p.CurrentValue)
	default:
		p.ProjectedValueAtTarget = p.CurrentValue
	}
	p.DriftAmount = p.ProjectedValueAtTarget - goal.TargetAmount

	// This one is about the goal's own monthly payment. With no completion on the
	// plan, its money is short.
	p.Warnings = slices.DeleteFunc(p.Warnings, func(w string) bool { return w == neverClearsWarning })
}
