package goalplanning

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Closing a month: the user confirms what they put aside, and it is logged to
// their goals the way the plan shares it.

// closable is nil when month can be closed now, by a client that was shown the
// plan in currency. A client that lost the answer of a close asks for the same
// month again. It is told that the month is closed, so that the user does not
// enter the money a second time.
func (b *planBasis) closable(ctx context.Context, q *goalplanningdb.Queries, month calendarMonth, currency string) error {
	if !b.saved {
		return httpx.Conflict("Save the settings of the plan before you close a month.")
	}
	if currency != b.convert.to {
		return httpx.Conflict("The plan is now in " + b.convert.to + ". Load it again before closing the month.")
	}
	if b.lastClosed != nil && month <= *b.lastClosed {
		// A month before the last closed one can have passed unclosed.
		closed, err := q.PlanMonthIsClosed(ctx, goalplanningdb.PlanMonthIsClosedParams{UserID: b.userID, Month: month.start()})
		if err != nil {
			return err
		}
		if closed {
			return httpx.Conflict(month.String() + " is closed already, with the amount you confirmed then. Load the plan again.")
		}
	}
	if open := b.openMonth(); month != open {
		return httpx.Conflict("The plan is on " + open.String() + " now. Load it again.")
	}
	if b.now.Before(month.start()) {
		return httpx.Conflict(month.String() + " has not started yet. Close it from its first day on.")
	}
	return nil
}

// closeMonth closes the open month and logs the money of in to the goals. The
// answer has no plan yet. The split waits for quotes, so it is calculated before
// the transaction. That one checks again whether the month can be closed: the
// saves of settings and the other closes of the user wait for its lock. It reads
// through its own connection only, as in savePlanSettings.
func (s *service) closeMonth(ctx context.Context, userID uuid.UUID, acceptLanguage string, month calendarMonth, in *closeMonthInput) (ClosedMonth, error) {
	if !within(in.Amount, 0, maximumAmount) {
		return ClosedMonth{}, httpx.Unprocessable("The amount is out of range")
	}
	b, err := s.loadPlanBasis(ctx, s.db, userID, acceptLanguage, nil)
	if err != nil {
		return ClosedMonth{}, err
	}
	if err := b.closable(ctx, s.q, month, in.Currency); err != nil {
		return ClosedMonth{}, err
	}
	_, goals, _, err := s.loadPlanGoals(ctx, &b, nil)
	if err != nil {
		return ClosedMonth{}, err
	}
	amount := roundMoney(in.Amount, in.Currency)
	parts, unallocated := shareOut(goals, amount, in.Currency, fundingOrder(b.settings.FundingOrder))

	out := ClosedMonth{Month: month.String(), Logged: []LoggedMoney{}, Unallocated: unallocated}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.LockMoneyPlanSettings(ctx, userID); err != nil {
			return err
		}
		b, err := s.loadPlanBasis(ctx, tx, userID, acceptLanguage, nil)
		if err != nil {
			return err
		}
		if err := b.closable(ctx, q, month, in.Currency); err != nil {
			return err
		}
		// Every close holds the lock, so none can have stored the month since.
		if err := q.InsertClosedPlanMonth(ctx, goalplanningdb.InsertClosedPlanMonthParams{
			UserID: userID, Month: month.start(), TransfersDone: in.TransfersDone, SpendingNormal: in.SpendingNormal,
			YearlyCostsKnown: in.YearlyCostsKnown, Amount: amount, Currency: in.Currency, Unallocated: unallocated, ClosedAt: b.now,
		}); err != nil {
			return err
		}
		day := dayInMonth(b.now, month)
		for i, part := range parts {
			if part == 0 {
				continue
			}
			goal := goals[i].row
			if err := q.InsertContribution(ctx, goalplanningdb.InsertContributionParams{
				ID: uuid.New(), GoalID: goal.ID, UserID: userID, Amount: part, OccurredAt: day, CreatedAt: &b.now,
			}); isForeignKeyViolation(err) {
				return httpx.Conflict("A goal was deleted in the meantime. Load the plan again.")
			} else if err != nil {
				return err
			}
			out.Logged = append(out.Logged, LoggedMoney{GoalID: apijson.FormatUUID(goal.ID), Amount: part, Currency: goal.BaseCurrency})
		}
		return nil
	})
	return out, err
}

func isForeignKeyViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

// dayInMonth is the day of now, or the last one of month if that is over.
func dayInMonth(now time.Time, month calendarMonth) time.Time {
	day, last := portfolio.StartOfDay(now), (month+1).start().AddDate(0, 0, -1)
	if day.After(last) {
		return last
	}
	return day
}

// roundMoney rounds to the smallest amount of a currency.
func roundMoney(amount float64, currency string) float64 {
	switch strings.ToUpper(currency) {
	case "JPY", "KRW", "VND":
		return math.Round(amount)
	}
	return math.Round(amount*100) / 100
}

// shareOut splits amount, which is rounded, between goals. Each part is in the
// goal's currency and rounded; unallocated is in currency, the plan's. What
// rounding leaves goes to the goals that are paid, as far as they need it, the
// one paid last first. It stays in unallocated when it is too little to add to
// a part of a goal that is paid. Without a conversion the parts and unallocated add up to amount.
func shareOut(goals []plannedGoal, amount float64, currency string, order fundingOrder) (parts []float64, unallocated float64) {
	engine, earlier := make([]planGoal, len(goals)), make([]earlierMoney, len(goals))
	var fixed, others []int
	for i := range goals {
		engine[i], earlier[i] = goals[i].goal, goals[i].earlier()
		if engine[i].kind != planPlain {
			fixed = append(fixed, i)
		} else {
			others = append(others, i)
		}
	}
	shares, _ := splitMonth(engine, earlier, amount, order)
	// Those that get at least half the smallest amount, in the order they are paid.
	var paid []int
	for _, i := range append(fixed, others...) {
		if roundMoney(shares[i].paid, currency) > 0 {
			paid = append(paid, i)
		}
	}

	parts, unallocated = make([]float64, len(goals)), amount
	taken := make([]float64, len(goals)) // parts in the plan's currency
	take := func(i int, wanted float64) {
		full := roundMoney(shares[i].most, currency)
		total := roundMoney(taken[i]+math.Min(unallocated, wanted), currency)
		worth := total
		if total >= full {
			// All it needs, exactly. In its own currency the cents of the
			// plan's can be too much, or too little to ever reach the target.
			total, worth = full, shares[i].most
		}
		part := roundMoney(worth/goals[i].rate, goals[i].row.BaseCurrency)
		if total > taken[i] && part > parts[i] {
			unallocated = math.Max(0, roundMoney(unallocated-(total-taken[i]), currency)) // never -0
			parts[i], taken[i] = part, total
		}
	}
	for _, i := range paid {
		take(i, roundMoney(shares[i].paid, currency))
	}
	for _, i := range slices.Backward(paid) {
		take(i, unallocated)
	}
	return parts, unallocated
}
