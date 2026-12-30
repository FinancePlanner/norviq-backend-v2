package goalplanning

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"norviq-api/internal/httpx"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// freeActiveGoals is how many active goals the free plan includes. Paused
// ("parked") goals are unlimited.
const freeActiveGoals = 2

// goalKind decides which rules a goal follows. It is Go-only: installed
// iPhones fail to decode the whole list on an unknown goalType or status, so
// a new sort of goal is never a new value of those.
type goalKind string

const (
	kindInvest  goalKind = "invest"
	kindSavings goalKind = "savings"
	kindDebt    goalKind = "debt"
)

func (goalKind) SwiftEnum() (string, []string, bool) {
	return "FinancialGoalKind", []string{string(kindInvest), string(kindSavings), string(kindDebt)}, false
}

// reportedPortfolio is the portfolioListId a client is told. It is always a
// valid id: the iPhone goals screen requires the field and its Scenarios
// screen requires it to be a UUID, and either failure empties a whole list. A
// goal without a portfolio reports the user's default one, or the zero id.
func (s *service) reportedPortfolio(ctx context.Context, q *goalplanningdb.Queries, goal *goalplanningdb.FinancialGoal) (uuid.UUID, error) {
	if goal.PortfolioListID != nil {
		return *goal.PortfolioListID, nil
	}
	id, err := q.FallbackPortfolioID(ctx, goal.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// maximumSavingsReturn is the highest yearly rate a savings goal can assume.
const maximumSavingsReturn = 0.10

// prepared is a validated goal input: what applyInput and replaceLinks store.
type prepared struct {
	kind        goalKind
	allocations []allocation
	portfolio   *uuid.UUID
	targetDate  time.Time
}

// resolveKind is the kind the input asks for. An input without one creates an
// invested goal, or keeps the kind of the goal it edits.
func resolveKind(in *goalInput, existing *goalplanningdb.FinancialGoal) (goalKind, error) {
	if existing == nil {
		if in.Kind == nil {
			return kindInvest, nil
		}
		return *in.Kind, nil
	}
	stored := goalKind(existing.Kind)
	if in.Kind == nil || *in.Kind == stored {
		return stored, nil
	}
	if stored == kindDebt || *in.Kind == kindDebt {
		return "", httpx.Unprocessable("A debt cannot become another kind of goal, or the other way round")
	}
	return *in.Kind, nil
}

// validateUninvested is validateLinks for a goal without a portfolio. What a
// client that does not know kinds sends about investing is ignored, because
// its form always has it.
func (s *service) validateUninvested(ctx context.Context, in *goalInput, kind goalKind, existing *goalplanningdb.FinancialGoal, userID uuid.UUID) error {
	if err := validateInput(in); err != nil {
		return err
	}
	if in.Kind != nil {
		if len(in.PortfolioAllocations) > 0 {
			return httpx.Unprocessable("Only an invested goal can use a portfolio")
		}
		switch kind {
		case kindSavings:
			if in.ExpectedAnnualReturn != nil && !within(*in.ExpectedAnnualReturn, 0, maximumSavingsReturn) {
				return httpx.Unprocessable("A savings rate must be between 0% and 10%")
			}
		case kindDebt:
			if err := validateDebt(in, existing); err != nil {
				return err
			}
		}
	}
	return s.validateCategoryLinks(ctx, in, userID)
}

func validateDebt(in *goalInput, existing *goalplanningdb.FinancialGoal) error {
	if existing == nil && (in.DebtAnnualRate == nil || in.DebtMinimumPayment == nil) {
		return httpx.Unprocessable("A debt needs a yearly rate and a minimum payment")
	}
	if (in.DebtAnnualRate != nil && !(finite(*in.DebtAnnualRate) && within(*in.DebtAnnualRate, 0, 1))) ||
		(in.DebtMinimumPayment != nil && !(finite(*in.DebtMinimumPayment) && *in.DebtMinimumPayment >= 0)) ||
		(in.DebtBalance != nil && !(finite(*in.DebtBalance) && *in.DebtBalance >= 0)) {
		return httpx.Unprocessable("A debt's rate, minimum payment or balance is out of range")
	}
	return nil
}

// applyInput writes a validated input onto goal, new or stored.
func (s *service) applyInput(ctx context.Context, goal *goalplanningdb.FinancialGoal, in *goalInput, p prepared, now time.Time) error {
	previous := goalKind(goal.Kind)
	goal.Kind = string(p.kind)
	goal.PortfolioListID = p.portfolio
	goal.Name = strings.TrimSpace(in.Name)
	goal.GoalType = string(in.GoalType)
	goal.TargetAmount = in.TargetAmount
	goal.TargetDate = p.targetDate
	goal.BaseCurrency = strings.ToUpper(in.BaseCurrency)
	goal.MonthlyContribution = in.MonthlyContribution
	goal.RiskProfile = string(in.RiskProfile)
	goal.Status = string(in.Status)
	goal.UpdatedAt = &now

	if p.kind == kindInvest {
		goal.StartingCapital = in.StartingCapital
		goal.AnnualContributionGrowth = in.AnnualContributionGrowth
		goal.InflationAssumption = in.InflationAssumption
		goal.ExpectedAnnualReturn = in.configuredReturn()
		goal.CountingFrom = nil
		return nil
	}
	goal.AnnualContributionGrowth = 0
	goal.InflationAssumption = 0
	if p.kind == kindDebt {
		goal.StartingCapital = 0
		goal.ExpectedAnnualReturn = 0
		return s.applyDebt(ctx, goal, in, now)
	}
	goal.StartingCapital = in.StartingCapital
	if in.Kind != nil {
		goal.ExpectedAnnualReturn = 0
		if in.ExpectedAnnualReturn != nil {
			goal.ExpectedAnnualReturn = *in.ExpectedAnnualReturn
		}
	}
	if previous == kindInvest {
		goal.CountingFrom = &now
	}
	return nil
}

// applyDebt writes a debt's terms and, when the user corrects it, its balance.
// Sending back the balance the API reported is not a correction: a client that
// renames a debt does that.
func (s *service) applyDebt(ctx context.Context, goal *goalplanningdb.FinancialGoal, in *goalInput, now time.Time) error {
	if goal.DebtBalance == nil {
		balance := goal.TargetAmount
		if in.DebtBalance != nil {
			balance = *in.DebtBalance
		}
		goal.DebtBalance, goal.DebtBalanceAt = &balance, &now
	} else if in.Kind != nil && in.DebtBalance != nil {
		estimate, err := s.debtBalanceNow(ctx, s.q, goal)
		if err != nil {
			return err
		}
		if math.Abs(estimate-*in.DebtBalance) > 0.005 {
			balance := *in.DebtBalance
			goal.DebtBalance, goal.DebtBalanceAt = &balance, &now
		}
	}
	if in.Kind == nil {
		return nil
	}
	oldRate, oldMinimum := debtTerms(goal)
	rate, minimum := oldRate, oldMinimum
	if in.DebtAnnualRate != nil {
		rate = *in.DebtAnnualRate
	}
	if in.DebtMinimumPayment != nil {
		minimum = *in.DebtMinimumPayment
	}
	if rate != oldRate || minimum != oldMinimum {
		if err := s.closeDebtMonths(ctx, goal); err != nil {
			return err
		}
	}
	goal.DebtAnnualRate, goal.DebtMinimumPayment = &rate, &minimum
	return nil
}

// monthsLeft is how many monthly payments fit before targetDate. Savings goals
// and debts count calendar months, so the day of the month never costs one: a
// goal set on 30 December for December next year has twelve. Invested goals
// keep Vapor's whole elapsed months.
func monthsLeft(goal *goalplanningdb.FinancialGoal, from, targetDate time.Time) int {
	if goalKind(goal.Kind) == kindInvest {
		return max(0, monthsBetween(from, targetDate))
	}
	from, targetDate = from.UTC(), targetDate.UTC()
	return max(0, (targetDate.Year()-from.Year())*12+int(targetDate.Month())-int(from.Month()))
}

// goalValue is what a goal is worth today, with the warnings of an estimate.
func (s *service) goalValue(ctx context.Context, goal *goalplanningdb.FinancialGoal, userID uuid.UUID) (float64, []string, error) {
	if goalKind(goal.Kind) == kindSavings {
		saved, err := s.savedAmount(ctx, goal)
		return saved, []string{}, err
	}
	allocations, err := s.allocationModels(ctx, goal)
	if err != nil {
		return 0, nil, err
	}
	return s.currentValue(ctx, allocations, goal.StartingCapital, userID)
}

// savedAmount is a savings goal's value: its starting amount plus the money
// logged since it started counting.
func (s *service) savedAmount(ctx context.Context, goal *goalplanningdb.FinancialGoal) (float64, error) {
	rows, err := s.q.ListRecordedContributions(ctx, goalplanningdb.ListRecordedContributionsParams{
		GoalID: goal.ID, UserID: goal.UserID, RecordedFrom: goal.CountingFrom,
	})
	if err != nil {
		return 0, err
	}
	total := goal.StartingCapital
	for _, r := range rows {
		total += r.Amount
	}
	return total, nil
}

// requiredMonthly is the monthly amount that reaches goal in months. For a
// debt it is what must come on top of the minimum payment.
func (s *service) requiredMonthly(ctx context.Context, goal *goalplanningdb.FinancialGoal, p *Progress, months int) (float64, error) {
	if goalKind(goal.Kind) != kindDebt {
		return requiredMonthlyContribution(p.CurrentValue, goal.TargetAmount, goal.ExpectedAnnualReturn, months,
			goal.AnnualContributionGrowth, goal.InflationAssumption)
	}
	balance, err := s.debtBalanceNow(ctx, s.q, goal)
	if err != nil {
		return 0, err
	}
	rate, minimum := debtTerms(goal)
	return math.Max(0, debtPayment(balance, rate, months)-minimum), nil
}
