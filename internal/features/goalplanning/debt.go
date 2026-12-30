package goalplanning

import (
	"context"
	"math"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/store/goalplanningdb"
)

// Debts. A yearly rate is charged monthly as rate/12, the way card and loan
// contracts state it, unlike the effective rates in engine.go. Interest is
// added before a month's payment is taken off.

// lastDebtPaymentDay is the last day of a month on which a debt's balance is
// taken to be from before that month's payment.
const lastDebtPaymentDay = 15

const neverClearsWarning = "The monthly payment doesn't cover the interest, so this debt never clears."

// debtPayment is the level monthly payment that clears balance in months.
func debtPayment(balance, annualRate float64, months int) float64 {
	months = max(1, months)
	rate := annualRate / 12
	if rate <= 0 {
		return balance / float64(months)
	}
	// Expm1 and Log1p keep a rate near zero exact, where 1+rate rounds to 1.
	return balance * rate / -math.Expm1(-float64(months)*math.Log1p(rate))
}

// debtMonths is how many payments clear balance, or nil when the payment does
// not cover the interest (or needs more than a century).
func debtMonths(balance, annualRate, payment float64) *int {
	if balance <= 0 {
		return intPtr(0)
	}
	rate := annualRate / 12
	if payment <= balance*rate {
		return nil
	}
	for month := 1; month <= maximumPlanMonths; month++ {
		balance = balance*(1+rate) - payment
		if balance <= 0.005 {
			return intPtr(month)
		}
	}
	return nil
}

// debtInterest is the interest charged on balance during months of payment. The
// float error of the balance grows with the interest, so it is for a payment
// that is clearly above it and clears the debt.
func debtInterest(balance, annualRate, payment float64, months int) float64 {
	total := 0.0
	for month := 1; month <= months && balance > 0; month++ {
		interest := balance * (annualRate / 12)
		total += interest
		balance += interest - payment
	}
	return total
}

// debtBalanceAfter is what is left of balance after months of payment. extra
// is money logged on top, by month number from 1; money of a month that has
// not ended yet comes off at the end, without interest.
func debtBalanceAfter(balance, annualRate, payment float64, months int, extra map[int]float64) float64 {
	rate := annualRate / 12
	for month := 1; month <= months && balance > 0; month++ {
		balance = balance*(1+rate) - payment - extra[month]
	}
	for month, amount := range extra {
		if month > months {
			balance -= amount
		}
	}
	return math.Max(0, balance)
}

// debtTerms are a debt goal's rate and minimum payment.
func debtTerms(goal *goalplanningdb.FinancialGoal) (rate, minimum float64) {
	if goal.DebtAnnualRate != nil {
		rate = *goal.DebtAnnualRate
	}
	if goal.DebtMinimumPayment != nil {
		minimum = *goal.DebtMinimumPayment
	}
	return rate, minimum
}

// debtBalanceNow estimates what is owed today: the balance the user last gave,
// moved month by month by the interest, the minimum payment and the money
// logged since.
func (s *service) debtBalanceNow(ctx context.Context, q *goalplanningdb.Queries, goal *goalplanningdb.FinancialGoal) (float64, error) {
	if goal.DebtBalance == nil || goal.DebtBalanceAt == nil {
		return goal.TargetAmount, nil
	}
	return s.debtBalanceAfterMonths(ctx, q, goal, max(0, monthsBetween(*goal.DebtBalanceAt, s.now())), nil)
}

// debtBalanceAfterMonths moves the stored balance by months, with the money
// recorded since it was given and, if before is set, before that moment.
func (s *service) debtBalanceAfterMonths(ctx context.Context, q *goalplanningdb.Queries, goal *goalplanningdb.FinancialGoal, months int, before *time.Time) (float64, error) {
	rows, err := q.ListRecordedContributions(ctx, goalplanningdb.ListRecordedContributionsParams{
		GoalID: goal.ID, UserID: goal.UserID, RecordedFrom: goal.DebtBalanceAt,
	})
	if err != nil {
		return 0, err
	}
	extra := map[int]float64{}
	for _, r := range rows {
		if before != nil && !r.RecordedAt.Before(*before) {
			continue
		}
		// A contribution is dated by day, so one made on the day of the
		// balance is "before" it.
		extra[max(0, monthsBetween(*goal.DebtBalanceAt, r.OccurredAt))+1] += r.Amount
	}
	rate, minimum := debtTerms(goal)
	return debtBalanceAfter(*goal.DebtBalance, rate, minimum, months, extra), nil
}

// debtAtMonthStart is what is owed at the start of the open month, in the
// goal's currency: the balance the user last gave, taken back or forward to
// that moment. A balance from the second half of a month has that month's
// payment behind it. money is all that was logged to the goal, and none of the
// open month's comes off.
//
// The stored balance has what was recorded before it was given, whether the
// user corrected it or new terms moved it (closeDebtMonths). A balance of 0 is a
// debt that is paid.
//
// A balance that has the open month's payment behind it is taken back with the
// present terms, because the old ones are not stored. After a change of the
// minimum the result is off by about that change until the next month opens.
// The monthly need is right all the same: it counts the open month at the new
// minimum too, and the two differences cancel out.
func debtAtMonthStart(goal *goalplanningdb.FinancialGoal, open calendarMonth, money []goalplanningdb.ListPlanContributionsRow) float64 {
	if goal.DebtBalance == nil || goal.DebtBalanceAt == nil {
		return goal.TargetAmount
	}
	balance, firstPayment := *goal.DebtBalance, monthOf(*goal.DebtBalanceAt)
	if balance <= 0 {
		return 0
	}
	if goal.DebtBalanceAt.UTC().Day() > lastDebtPaymentDay {
		firstPayment++
	}
	extra := map[int]float64{}
	for _, m := range money {
		inBalance := m.RecordedAt.Before(*goal.DebtBalanceAt)
		payment := int(monthOf(m.OccurredAt)-firstPayment) + 1
		switch {
		case monthOf(m.OccurredAt) >= open:
			if inBalance {
				balance += m.Amount
			}
		case inBalance:
		case payment >= 1:
			extra[payment] += m.Amount
		default:
			balance -= m.Amount
		}
	}
	rate, minimum := debtTerms(goal)
	for ; firstPayment > open; firstPayment-- {
		// The inverse of a month in debtBalanceAfter.
		balance = (balance + minimum) / (1 + rate/12)
	}
	return debtBalanceAfter(balance, rate, minimum, int(open-firstPayment), extra)
}

// closeDebtMonths stores the balance at the start of the running month, so
// that new terms change nothing about the months already charged. The running
// month keeps its start, and the money recorded in it still counts.
func (s *service) closeDebtMonths(ctx context.Context, goal *goalplanningdb.FinancialGoal) error {
	months := monthsBetween(*goal.DebtBalanceAt, s.now())
	if months <= 0 {
		return nil
	}
	start := addMonths(*goal.DebtBalanceAt, months)
	balance, err := s.debtBalanceAfterMonths(ctx, s.q, goal, months, &start)
	if err != nil {
		return err
	}
	goal.DebtBalance, goal.DebtBalanceAt = &balance, &start
	return nil
}

// debtProgress is progress for a debt: the value is what has been paid off,
// and the planned monthly amount comes on top of the minimum payment.
func (s *service) debtProgress(ctx context.Context, goal *goalplanningdb.FinancialGoal, forecast *goalForecast, o overrides) (Progress, error) {
	now := s.now()
	targetDate := goal.TargetDate
	if o.targetDate != nil {
		targetDate = *o.targetDate
	}
	planned := goal.MonthlyContribution
	if o.monthlyContribution != nil {
		planned = *o.monthlyContribution
	}
	balance, err := s.debtBalanceNow(ctx, s.q, goal)
	if err != nil {
		return Progress{}, err
	}
	observed, err := s.observedMonthlyContribution(ctx, goal.ID, goal.UserID)
	if err != nil {
		return Progress{}, err
	}
	snapshots, err := s.q.ListSnapshotsByGoal(ctx, goal.ID)
	if err != nil {
		return Progress{}, err
	}
	rate, minimum := debtTerms(goal)
	paidOff := func(balance float64) float64 { return math.Max(0, goal.TargetAmount-balance) }

	start := lineStart(goal, now)
	elapsed := max(0, monthsBetween(start, now))
	remaining := forecast.monthsLeft(goal, now, targetDate)
	value := paidOff(balance)
	plannedToday := paidOff(debtBalanceAfter(goal.TargetAmount, rate, minimum+goal.MonthlyContribution, elapsed, nil))
	projected := paidOff(debtBalanceAfter(balance, rate, minimum+planned, remaining, nil))

	completion := debtMonths(balance, rate, minimum+planned)
	var driftMonths *int
	var completionDate *string
	if completion != nil {
		driftMonths = intPtr(*completion - remaining)
		d := dateString(addMonths(now, *completion))
		completionDate = &d
	}
	warnings := []string{}
	// A debt can also have no completion because it takes more than a century, or
	// because nothing at all is paid.
	if interest := balance * rate / 12; completion == nil && interest > 0 && minimum+planned <= interest {
		warnings = append(warnings, neverClearsWarning)
	}
	return Progress{
		GoalID:                      apijson.FormatUUID(goal.ID),
		Currency:                    goal.BaseCurrency,
		CurrentValue:                value,
		TargetAmount:                goal.TargetAmount,
		PercentComplete:             math.Min(1, value/goal.TargetAmount),
		PlannedValueToday:           plannedToday,
		ProjectedValueAtTarget:      projected,
		ProjectedCompletionDate:     completionDate,
		DriftAmount:                 projected - goal.TargetAmount,
		DriftMonths:                 driftMonths,
		DriftState:                  driftState(value, goal.TargetAmount, goal.TargetAmount, projected, driftMonths),
		PlannedMonthlyContribution:  planned,
		ObservedMonthlyContribution: observed,
		Trajectory:                  debtTrajectory(goal, start, targetDate, balance, minimum+planned, elapsed, snapshots),
		Warnings:                    warnings,
		CalculatedAt:                timestamp(now),
	}, nil
}

// debtTrajectory is makeTrajectory for a debt. It walks once through the
// months, so a distant target date costs no more than its points.
func debtTrajectory(goal *goalplanningdb.FinancialGoal, start, targetDate time.Time, balance, payment float64, elapsed int,
	snapshots []goalplanningdb.FinancialGoalProgressSnapshot,
) []TrajectoryPoint {
	rate, minimum := debtTerms(goal)
	totalMonths := max(1, monthsLeft(goal, start, targetDate))
	byMonth := snapshotValues(snapshots)
	paidOff := func(balance float64) float64 { return math.Max(0, goal.TargetAmount-balance) }
	planned, projected := goal.TargetAmount, balance
	points := make([]TrajectoryPoint, 0, totalMonths+1)
	for month := 0; month <= totalMonths; month++ {
		if month > 0 {
			planned = debtBalanceAfter(planned, rate, minimum+goal.MonthlyContribution, 1, nil)
		}
		if month > elapsed {
			projected = debtBalanceAfter(projected, rate, payment, 1, nil)
		}
		date := addMonths(start, month)
		p := TrajectoryPoint{Date: dateString(date), PlannedValue: paidOff(planned), ProjectedValue: paidOff(planned)}
		if month >= elapsed {
			p.ProjectedValue = paidOff(projected)
		}
		if v, ok := byMonth[monthKey(date)]; ok {
			p.ActualValue = &v
		}
		points = append(points, p)
	}
	return points
}
