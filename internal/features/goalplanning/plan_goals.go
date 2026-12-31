package goalplanning

import (
	"context"
	"errors"
	"math"
	"slices"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
)

// plannedGoal is an active goal at the start of the open month. Its amounts are
// in the plan's currency, except those of row.
type plannedGoal struct {
	row         *goalplanningdb.FinancialGoal
	goal        planGoal
	rate        float64 // the plan's currency for one unit of the goal's
	targetMonth calendarMonth
	datePassed  bool
	saved       float64 // debt: paid off; invested goal: worth today
	logged      float64 // money dated in the open month
	loggedLater float64 // money dated after it
	unpriced    []string
}

// planGoals is the active goals of rows, in the same order. Goals that cannot
// be counted, because of a rate, a price or an amount, are in leftOut instead.
func (s *service) planGoals(ctx context.Context, b *planBasis, rows []goalplanningdb.FinancialGoal) (goals []plannedGoal, leftOut []LeftOutGoal, err error) {
	leftOut = []LeftOutGoal{}
	open := b.openMonth()
	var active []*goalplanningdb.FinancialGoal
	var ids []uuid.UUID
	for i := range rows {
		if rows[i].Status == statusActive {
			active, ids = append(active, &rows[i]), append(ids, rows[i].ID)
		}
	}
	if len(active) == 0 {
		return nil, leftOut, nil
	}
	contributions, err := s.q.ListPlanContributions(ctx, goalplanningdb.ListPlanContributionsParams{UserID: b.userID, GoalIds: ids})
	if err != nil {
		return nil, nil, err
	}
	byGoal := map[uuid.UUID][]goalplanningdb.ListPlanContributionsRow{}
	for _, c := range contributions {
		byGoal[c.GoalID] = append(byGoal[c.GoalID], c)
	}
	holdings := &planHoldings{db: s.db, userID: b.userID, valuation: s.valuation, lists: map[uuid.UUID]*heldList{}}
	holdings.valuation.Quotes = &planQuotes{Quoter: s.quotes, logger: s.valuation.Logger}
	for _, row := range active {
		money := byGoal[row.ID]
		// With a converter of its own, because a goal that is left out has no
		// amount in the plan.
		convert := b.convert.fresh()
		rate, ok, err := convert.into(ctx, 1, row.BaseCurrency)
		if err != nil {
			return nil, nil, err
		}
		value := holdingsValue{}
		switch {
		case !ok:
			value.leftOut = reasonNoRate
		case !calculableGoal(row, money):
			value.leftOut = reasonTooLarge
		case goalKind(row.Kind) == kindInvest:
			value, err = s.investedValue(ctx, row, holdings, convert)
			if errors.Is(err, errAmountTooLarge) {
				value.leftOut = reasonTooLarge
			} else if err != nil {
				return nil, nil, err
			}
		}
		b.convert.markMissing(convert.missing()...)
		if value.leftOut != "" {
			leftOut = append(leftOut, LeftOutGoal{ID: apijson.FormatUUID(row.ID), Name: row.Name, Reason: value.leftOut})
			continue
		}
		b.convert.converted = b.convert.converted || convert.approximate()
		g := plannedGoal{row: row, rate: rate, targetMonth: monthOf(row.TargetDate), saved: value.amount, unpriced: value.unpriced}
		var beforeOpen bool
		g.goal.months, beforeOpen = paymentsLeft(open, g.targetMonth)
		// The open month can be the next one, and this month still has days left.
		g.datePassed = beforeOpen && portfolio.StartOfDay(row.TargetDate).Before(portfolio.StartOfDay(b.now))
		g.fill(open, money)
		goals = append(goals, g)
	}
	return goals, leftOut, nil
}

// earlier is what g got before the money of the open month is split. Money of a
// later month is no part of this one, but the goal needs that much less. What an
// invested goal is worth contains its money.
func (g *plannedGoal) earlier() earlierMoney {
	if goalKind(g.row.Kind) == kindInvest {
		return earlierMoney{thisMonth: g.logged}
	}
	return earlierMoney{thisMonth: g.logged, uncounted: g.logged + g.loggedLater}
}

// calculableGoal reports whether the plan can calculate with every amount that
// is stored for a goal. money is what was logged to it.
func calculableGoal(row *goalplanningdb.FinancialGoal, money []goalplanningdb.ListPlanContributionsRow) bool {
	_, minimum := debtTerms(row)
	amounts := []float64{row.TargetAmount, row.StartingCapital, minimum}
	if row.DebtBalance != nil {
		amounts = append(amounts, *row.DebtBalance)
	}
	for i := range money {
		amounts = append(amounts, money[i].Amount)
	}
	return !slices.ContainsFunc(amounts, func(amount float64) bool { return !calculable(amount) })
}

// fill adds the amounts of g, whose money is oldest first. An invested goal has
// its value already.
func (g *plannedGoal) fill(open calendarMonth, money []goalplanningdb.ListPlanContributionsRow) {
	before := len(money)
	for ; before > 0 && monthOf(money[before-1].OccurredAt) >= open; before-- {
		if m := money[before-1]; monthOf(m.OccurredAt) == open {
			g.logged += m.Amount * g.rate
		} else {
			g.loggedLater += m.Amount * g.rate
		}
	}

	switch goalKind(g.row.Kind) {
	case kindDebt:
		balance := debtAtMonthStart(g.row, open, money)
		rate, minimum := debtTerms(g.row)
		g.goal.kind, g.goal.balance, g.goal.debtRate, g.goal.minimum = planDebt, balance*g.rate, rate, minimum*g.rate
		g.saved = math.Max(0, g.row.TargetAmount-balance) * g.rate
		return
	case kindSavings:
		g.saved = g.row.StartingCapital
		for _, m := range money[:before] {
			g.saved += m.Amount
		}
		g.saved *= g.rate
	}
	g.goal.value, g.goal.target = g.saved, g.row.TargetAmount*g.rate
	if goalKind(g.row.Kind) == kindInvest || g.row.ExpectedAnnualReturn > 0 {
		g.goal.kind = planGrowing
		g.goal.annualReturn, g.goal.inflation = g.row.ExpectedAnnualReturn, g.row.InflationAssumption
	}
}
