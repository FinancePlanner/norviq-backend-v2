package goalplanning

import (
	"math"

	"norviq-api/internal/apijson"
	"norviq-api/internal/store/goalplanningdb"
)

// The answers and requests of the money plan. Amounts are in the plan's
// currency and per month unless a field says otherwise. A number that is not
// known is null, never 0, and a list is never null.

// What a plan still needs from the user (Plan.Needs).
const (
	needIncome   = "income"
	needSpending = "spending"
	needGoals    = "goals"
)

// Where the figures of the real number come from.
const (
	sourceBudget   = "budget"   // income: the salaries of the budgets
	sourceRecorded = "recorded" // spending: the expenses
	sourceEntered  = "entered"  // the user's own figure
)

// Where the money of a goal could be kept (PlanGoal.SuggestedPlace).
const (
	placeSavings  = "savings"
	placeInvested = "invested"
)

// Why a goal is left out of the plan (LeftOutGoal.Reason).
const (
	reasonNoRate   = "no_exchange_rate"
	reasonNoPrice  = "no_price" // of none of its holdings
	reasonTooLarge = "amount_too_large"
)

// Plan is what all active goals cost each month, and whether the money
// available covers it. Months are written as "2027-01".
type Plan struct {
	Currency          string        `json:"currency"`
	Approximate       bool          `json:"approximate"` // an amount was converted at an exchange rate
	MissingCurrencies []string      `json:"missingCurrencies"`
	CalculatedAt      string        `json:"calculatedAt"`
	IsSetUp           bool          `json:"isSetUp"`
	Needs             []string      `json:"needs"`
	OpenMonth         string        `json:"openMonth"`
	OpenUntil         string        `json:"openUntil"` // the last day the month stays open
	FirstPaymentMonth string        `json:"firstPaymentMonth"`
	FundingOrder      string        `json:"fundingOrder"`
	RealNumber        RealNumber    `json:"realNumber"`
	ExtraPerMonth     float64       `json:"extraPerMonth"`
	Available         *float64      `json:"available"` // the real number and the extra money
	Need              *float64      `json:"need"`
	Difference        *float64      `json:"difference"`
	CoveragePercent   *int          `json:"coveragePercent"`
	ExtraToCover      *float64      `json:"extraToCover"`
	Goals             []PlanGoal    `json:"goals"`
	Parked            []ParkedGoal  `json:"parked"`
	LeftOut           []LeftOutGoal `json:"leftOut"`
	TypicalMonth      *TypicalMonth `json:"typicalMonth"`
	YearlyCosts       []YearlyCost  `json:"yearlyCosts"`

	yearly []yearlyCost // YearlyCosts in Currency, without those that have no rate
}

// RealNumber is what is left in an average month. FutureYou and
// YearlyCostsNotInSpending are null when no month is used.
type RealNumber struct {
	Amount                    *float64 `json:"amount"`
	MonthlyIncome             *float64 `json:"monthlyIncome"`
	IncomeSource              *string  `json:"incomeSource"`
	IncomeConfirmedAt         *string  `json:"incomeConfirmedAt"`
	AskIncomeAgain            bool     `json:"askIncomeAgain"`
	MonthlySpending           *float64 `json:"monthlySpending"`
	SpendingSource            *string  `json:"spendingSource"`
	FutureYou                 *float64 `json:"futureYou"`
	YearlyCostsNotInSpending  *float64 `json:"yearlyCostsNotInSpending"`
	Guess                     *float64 `json:"guess"`
	GuessDifference           *float64 `json:"guessDifference"`
	MonthsUsed                []string `json:"monthsUsed"`
	MonthsWithoutSpending     []string `json:"monthsWithoutSpending"`
	MonthsWithoutRate         []string `json:"monthsWithoutRate"`
	MonthsWithAmountTooLarge  []string `json:"monthsWithAmountTooLarge"`
	MonthsWithGuessedCurrency []string `json:"monthsWithGuessedCurrency"`
}

// PlanGoal is an active goal in the plan. TargetAmount and HighestPrice are in
// the goal's own currency. ThisMonth, FinishMonth, Late, HighestPrice and
// EarliestMonth are null while the money available is unknown.
// A complete goal is never late, whatever the money available.
// FinishMonth is also null for a complete goal and for one with no finish in
// sight, HighestPrice for a debt, and HighestPrice and EarliestMonth when that
// change alone cannot make the plan work.
// SavedAtMonthStart of an invested goal is what its holdings are worth today,
// not when the month began. UnpricedSymbols are the holdings without a price,
// which are not in it.
type PlanGoal struct {
	ID                         string    `json:"id"`
	Name                       string    `json:"name"`
	Kind                       string    `json:"kind"`
	Currency                   string    `json:"currency"`
	TargetAmount               float64   `json:"targetAmount"`
	TargetAmountInPlanCurrency float64   `json:"targetAmountInPlanCurrency"`
	SavedAtMonthStart          float64   `json:"savedAtMonthStart"` // debt: paid off; invested goal: worth today
	LoggedThisMonth            float64   `json:"loggedThisMonth"`   // dated in the open month
	TargetMonth                string    `json:"targetMonth"`
	MonthsLeft                 int       `json:"monthsLeft"`
	DatePassed                 bool      `json:"datePassed"` // the date is over, and its month is before the open one
	Complete                   bool      `json:"complete"`
	MonthlyNeed                float64   `json:"monthlyNeed"`
	ThisMonth                  *float64  `json:"thisMonth"`
	FinishMonth                *string   `json:"finishMonth"`
	Late                       *bool     `json:"late"`
	UnpricedSymbols            []string  `json:"unpricedSymbols"`
	IsEstimate                 bool      `json:"isEstimate"`
	SuggestedPlace             *string   `json:"suggestedPlace,omitempty"`
	HighestPrice               *float64  `json:"highestPrice"`
	EarliestMonth              *string   `json:"earliestMonth"`
	Debt                       *PlanDebt `json:"debt,omitempty"`

	fixed bool // it takes MonthlyNeed every month, before the other goals
}

// PlanDebt is what clearing a debt by its date costs, next to paying only the
// minimum. NewMoney is the part of Payment above the minimum. Balance is what is
// owed at the start of the open month, so Balance less the goal's
// LoggedThisMonth, and what is logged for the month after, is roughly what is
// owed now. Of a cleared debt only the balance and the minimum are not 0.
type PlanDebt struct {
	Balance              float64  `json:"balance"`
	MinimumPayment       float64  `json:"minimumPayment"`
	Payment              float64  `json:"payment"`
	NewMoney             float64  `json:"newMoney"`
	Interest             float64  `json:"interest"` // in total
	MonthsOnMinimum      *int     `json:"monthsOnMinimum"`
	InterestOnMinimum    *float64 `json:"interestOnMinimum"` // in total
	NeverClearsOnMinimum bool     `json:"neverClearsOnMinimum"`
}

// ParkedGoal is a paused goal. It takes no money. TargetAmount is in the goal's
// own currency.
type ParkedGoal struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"`
	Currency     string  `json:"currency"`
	TargetAmount float64 `json:"targetAmount"`
	TargetMonth  string  `json:"targetMonth"`
}

// LeftOutGoal is an active goal the plan cannot count.
type LeftOutGoal struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// TypicalMonth is a month as the budget plans it, next to the real number.
type TypicalMonth struct {
	TakeHome     float64 `json:"takeHome"`
	Fundamentals float64 `json:"fundamentals"`
	Fun          float64 `json:"fun"`
	Other        float64 `json:"other"`
	Left         float64 `json:"left"`
	Gap          float64 `json:"gap"`
	YearlyCosts  float64 `json:"yearlyCosts"`
	NotFound     float64 `json:"notFound"`
	MatchesYear  bool    `json:"matchesYear"`
}

// YearlyCost is a cost that comes in the same month every year, in its own
// currency.
type YearlyCost struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Month    int     `json:"month"`
}

// planSettingsInput is what the user can set about the plan. Currency is the
// plan's currency as the client was shown it, which its amounts are in. Only a
// preview may leave it out.
type planSettingsInput struct {
	Currency          *string       `json:"currency"`
	MonthlyIncome     *float64      `json:"monthlyIncome"`
	ConfirmIncome     *bool         `json:"confirmIncome"`
	MonthlySpending   *float64      `json:"monthlySpending"`
	Guess             *float64      `json:"guess"`
	ExtraPerMonth     *float64      `json:"extraPerMonth"`
	FundingOrder      *fundingOrder `json:"fundingOrder"`
	FirstPaymentMonth *string       `json:"firstPaymentMonth"`
}

// planPreviewInput is a plan with changes. Only what is present changes.
type planPreviewInput struct {
	Settings *planSettingsInput `json:"settings"`
	Goals    []planGoalChange   `json:"goals" swift:"default"`
}

// planGoalChange is a change to try on one goal.
type planGoalChange struct {
	ID           string      `json:"id"`
	TargetAmount *float64    `json:"targetAmount"`
	TargetDate   *string     `json:"targetDate"`
	Status       *goalStatus `json:"status"`
}

type yearlyCostInput struct {
	Name     string  `json:"name"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Month    int     `json:"month"`
}

// closeMonthInput is what the user confirms when closing a month. Amount is new
// money, on top of what is logged in that month already. Currency is the plan's
// currency as the client was shown it.
type closeMonthInput struct {
	TransfersDone    bool    `json:"transfersDone"`
	SpendingNormal   bool    `json:"spendingNormal"`
	YearlyCostsKnown bool    `json:"yearlyCostsKnown"`
	Amount           float64 `json:"amount"`
	Currency         string  `json:"currency"`
}

// ClosedMonth is what closing a month did, and the plan after it. Logged has the
// goals that got money. Unallocated, in the plan's currency, is what no goal
// took: more than they need, or too little to split. It is not logged.
type ClosedMonth struct {
	Month       string        `json:"month"`
	Logged      []LoggedMoney `json:"logged"`
	Unallocated float64       `json:"unallocated"`
	Plan        Plan          `json:"plan"`
}

// LoggedMoney is a contribution to a goal, in the goal's own currency.
type LoggedMoney struct {
	GoalID   string  `json:"goalId"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// orEmpty is list, never nil, so that it is [] in JSON.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func monthList(months []calendarMonth) []string {
	out := make([]string, 0, len(months))
	for _, m := range months {
		out = append(out, m.String())
	}
	return out
}

func realNumberDTO(r realNumber, b *planBasis) RealNumber {
	confirmed := b.settings.IncomeConfirmedAt
	out := RealNumber{
		Amount: r.amount, MonthlyIncome: r.income, MonthlySpending: r.spending,
		IncomeConfirmedAt:         timestampPtr(confirmed),
		AskIncomeAgain:            confirmed == nil || addMonths(*confirmed, incomeConfirmedMonths).Before(b.now),
		Guess:                     b.settings.GuessMonthly,
		MonthsUsed:                monthList(r.monthsUsed),
		MonthsWithoutSpending:     monthList(r.monthsWithoutSpending),
		MonthsWithoutRate:         monthList(r.monthsWithoutRate),
		MonthsWithAmountTooLarge:  monthList(r.monthsWithAmountTooLarge),
		MonthsWithGuessedCurrency: monthList(r.monthsWithGuessedCurrency),
	}
	if len(r.monthsUsed) > 0 {
		out.FutureYou, out.YearlyCostsNotInSpending = &r.futureYou, &r.yearlyNotInSpending
	}
	source := func(value *float64, entered bool, otherwise string) *string {
		if value == nil {
			return nil
		}
		if entered {
			otherwise = sourceEntered
		}
		return &otherwise
	}
	out.IncomeSource = source(r.income, r.incomeEntered, sourceBudget)
	out.SpendingSource = source(r.spending, r.spendingEntered, sourceRecorded)
	if out.Guess != nil && r.amount != nil {
		difference := *r.amount - *out.Guess
		out.GuessDifference = &difference
	}
	return out
}

func typicalMonthDTO(m *typicalMonth) *TypicalMonth {
	if m == nil {
		return nil
	}
	return &TypicalMonth{
		TakeHome: m.takeHome, Fundamentals: m.fundamentals, Fun: m.fun, Other: m.other, Left: m.left,
		Gap: m.gap, YearlyCosts: m.yearlyCosts, NotFound: m.notFound, MatchesYear: m.matchesYear,
	}
}

func parkedGoalDTO(row *goalplanningdb.FinancialGoal) ParkedGoal {
	return ParkedGoal{
		ID: apijson.FormatUUID(row.ID), Name: row.Name, Kind: row.Kind, Currency: row.BaseCurrency,
		TargetAmount: row.TargetAmount, TargetMonth: monthOf(row.TargetDate).String(),
	}
}

// dto is g without what depends on the money available.
func (g *plannedGoal) dto() PlanGoal {
	out := PlanGoal{
		ID: apijson.FormatUUID(g.row.ID), Name: g.row.Name, Kind: g.row.Kind, Currency: g.row.BaseCurrency,
		TargetAmount: g.row.TargetAmount, TargetAmountInPlanCurrency: g.row.TargetAmount * g.rate,
		SavedAtMonthStart: g.saved, LoggedThisMonth: g.logged,
		TargetMonth: g.targetMonth.String(), MonthsLeft: g.goal.months, DatePassed: g.datePassed,
		Complete: g.goal.complete(), MonthlyNeed: g.goal.monthlyNeed(),
		IsEstimate: goalKind(g.row.Kind) == kindInvest, UnpricedSymbols: orEmpty(g.unpriced),
		fixed: g.goal.demand().fixed,
	}
	if out.Complete {
		late := false
		out.Late = &late
	}
	if g.goal.kind == planDebt {
		out.Debt = g.goal.debtDTO()
		return out
	}
	place := placeSavings
	if g.goal.months >= monthsToInvest {
		place = placeInvested
	}
	out.SuggestedPlace = &place
	return out
}

// debtPlanInterest is the interest of a debt until it is cleared with newMoney,
// its monthly need, on top of the minimum. Whatever is paid beyond the balance
// is interest. New money makes the payment the level one that clears the debt
// with its last month, so all months are paid in full. Without it the minimum
// may clear the debt earlier, but never later. Walking the months then finds
// out when, with a float error that grows with the interest: a minimum close to
// the level payment would seem to clear nothing.
func (g planGoal) debtPlanInterest(newMoney float64) float64 {
	highest := math.Max(0, (g.minimum+newMoney)*float64(max(1, g.months))-g.balance)
	if newMoney > 0 {
		return highest
	}
	return math.Min(highest, debtInterest(g.balance, g.debtRate, g.minimum, g.months))
}

func (g planGoal) debtDTO() *PlanDebt {
	if g.complete() {
		// Nothing is owed, so nothing is paid any more, not even the minimum.
		return &PlanDebt{Balance: g.balance, MinimumPayment: g.minimum, MonthsOnMinimum: intPtr(0), InterestOnMinimum: new(float64)}
	}
	newMoney := g.monthlyNeed()
	out := &PlanDebt{
		Balance: g.balance, MinimumPayment: g.minimum, Payment: g.minimum + newMoney, NewMoney: newMoney,
		Interest:        g.debtPlanInterest(newMoney),
		MonthsOnMinimum: debtMonths(g.balance, g.debtRate, g.minimum),
	}
	out.NeverClearsOnMinimum = out.MonthsOnMinimum == nil
	if out.MonthsOnMinimum != nil {
		interest := debtInterest(g.balance, g.debtRate, g.minimum, *out.MonthsOnMinimum)
		out.InterestOnMinimum = &interest
	}
	return out
}
