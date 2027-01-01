package goalplanning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// maximumAmount is the largest amount of money a user can enter, and the
// largest the plan calculates with. Amounts within it stay finite in every
// calculation. What is stored can be larger: not every feature has a limit.
const maximumAmount = 1e12

var errAmountTooLarge = errors.New("an amount is too large for the plan")

// calculable reports whether the plan can calculate with an amount.
func calculable(amount float64) bool { return within(amount, -maximumAmount, maximumAmount) }

const (
	// priceStep is what a highest price is a multiple of, in the goal's own
	// currency.
	priceStep = 50
	// monthsToInvest is how far away a goal's date is from which on investing
	// its money is suggested.
	monthsToInvest = 60
	// incomeConfirmedMonths is how long a confirmed income is trusted.
	incomeConfirmedMonths = 12
)

// planChanges is what a preview changes. Only what is present changes.
type planChanges struct {
	settings *planSettingsInput
	goals    []planGoalChange
}

// planBasis is what the whole plan rests on: one moment, one currency, and the
// settings in that currency.
type planBasis struct {
	userID     uuid.UUID
	now        time.Time
	saved      bool // the user has saved settings
	settings   goalplanningdb.MoneyPlanSetting
	lastClosed *calendarMonth // nil: no month has been closed
	convert    *converter
}

func (b *planBasis) openMonth() calendarMonth {
	return openMonth(monthOf(b.settings.FirstMonth), b.lastClosed, b.now)
}

// available is the monthly money for the goals, given the real number.
func (b *planBasis) available(real float64) float64 { return real + b.settings.ExtraMonthly }

// loadPlanBasis reads the last closed month and the settings, or the defaults
// for a user without any.
// Their amounts are still in the currency they were saved in: apply converts
// them. The plan's currency is the display currency the user chose, else the
// one of the settings, so that every client shows the same plan. A user with
// neither has a default that can depend on the request. Their client may send
// back the currency it was shown in a request with another default, so shown,
// when it is there, comes before the default.
//
// Without a rate between the two, the plan stays in the currency of the
// settings and the chosen one is missing. Saved figures would be unknown
// otherwise, and a client that sends back what it was shown would erase them.
//
// Everything is read through db, also the rates of the plan's converter.
func (s *service) loadPlanBasis(ctx context.Context, db goalplanningdb.DBTX, userID uuid.UUID, acceptLanguage string, shown *string) (planBasis, error) {
	b := planBasis{userID: userID, now: s.now()}
	currency, source, err := portfolio.ResolveDisplayCurrency(ctx, db, userID, acceptLanguage)
	if err != nil {
		return planBasis{}, err
	}
	q := goalplanningdb.New(db)
	if closed, err := q.LastClosedPlanMonth(ctx, userID); err == nil {
		month := monthOf(closed)
		b.lastClosed = &month
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return planBasis{}, err
	}
	b.settings, err = q.GetMoneyPlanSettings(ctx, userID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if shown != nil && source != portfolio.DisplayCurrencySourceUser {
			if !fx.Supported(*shown) {
				return planBasis{}, httpx.Unprocessable("This currency is not supported")
			}
			currency = *shown
		}
		b.settings = goalplanningdb.MoneyPlanSetting{
			UserID: userID, Currency: currency, FundingOrder: string(nearestFirst), FirstMonth: (monthOf(b.now) + 1).start(),
		}
	case err != nil:
		return planBasis{}, err
	default:
		b.saved = true
		if source != portfolio.DisplayCurrencySourceUser {
			currency = b.settings.Currency
		}
	}
	rates := s.rates
	if rates == nil {
		// The store of rates keeps what it has read, so it lives for one plan.
		rates = portfolio.RatesFor(db)
	}
	_, ok, err := newConverter(rates, currency, b.now).into(ctx, 1, b.settings.Currency)
	if err != nil {
		return planBasis{}, err
	}
	if ok {
		b.convert = newConverter(rates, currency, b.now)
		return b, nil
	}
	b.convert = newConverter(rates, b.settings.Currency, b.now)
	b.convert.markMissing(currency)
	return b, nil
}

// apply joins the stored settings and in, and leaves them in the plan's
// currency. With keep, what is absent in in stays as it is. Without, the absent
// amounts are cleared. Only an income of the user's own is ever confirmed.
func (b *planBasis) apply(ctx context.Context, in *planSettingsInput, keep bool) error {
	if in.Currency != nil && *in.Currency != b.convert.to {
		return httpx.Conflict("The plan is now in " + b.convert.to + ". Load it again before saving.")
	}
	for _, amount := range []*float64{in.MonthlyIncome, in.MonthlySpending, in.Guess, in.ExtraPerMonth} {
		if amount != nil && !within(*amount, 0, maximumAmount) {
			return httpx.Unprocessable("An amount of the plan is out of range")
		}
	}
	confirmed := in.ConfirmIncome != nil && *in.ConfirmIncome
	if confirmed && in.MonthlyIncome == nil {
		return httpx.Unprocessable("Send the monthly income you confirm")
	}
	stored := b.settings
	b.settings.Currency = b.convert.to

	if in.MonthlyIncome != nil {
		changed, err := b.incomeChanged(ctx, stored.IncomeMonthly, stored.Currency, *in.MonthlyIncome)
		if err != nil {
			return err
		}
		if changed || confirmed {
			b.settings.IncomeConfirmedAt = &b.now
		}
	}

	var extra *float64
	for _, a := range []struct {
		given, stored *float64
		result        **float64
	}{
		{in.MonthlyIncome, stored.IncomeMonthly, &b.settings.IncomeMonthly},
		{in.MonthlySpending, stored.SpendingMonthly, &b.settings.SpendingMonthly},
		{in.Guess, stored.GuessMonthly, &b.settings.GuessMonthly},
		{in.ExtraPerMonth, &stored.ExtraMonthly, &extra},
	} {
		*a.result = a.given
		if a.given == nil && keep {
			var err error
			if *a.result, err = convertStored(ctx, b.convert, a.stored, stored.Currency); err != nil {
				return err
			}
		}
	}
	if b.settings.IncomeMonthly == nil {
		b.settings.IncomeConfirmedAt = nil
	}
	b.settings.ExtraMonthly = 0
	if extra != nil {
		b.settings.ExtraMonthly = *extra
	}

	if in.FundingOrder != nil {
		b.settings.FundingOrder = string(*in.FundingOrder)
	}
	if in.FirstPaymentMonth != nil {
		first, ok := parseMonth(*in.FirstPaymentMonth)
		current := monthOf(b.now)
		if !ok || (first != current && first != current+1 && first != monthOf(stored.FirstMonth)) {
			return httpx.Unprocessable("The first payment month must be this month or the next, written like 2027-01")
		}
		b.settings.FirstMonth = first.start()
	}
	return nil
}

// incomeChanged compares the stored income with a new one in the plan's
// currency. Sending back the income the plan reported is no change.
func (b *planBasis) incomeChanged(ctx context.Context, stored *float64, currency string, income float64) (bool, error) {
	if stored == nil {
		return true, nil
	}
	// With a converter of its own, because the plan may not use the old income.
	old, err := convertStored(ctx, newConverter(b.convert.rates, b.convert.to, b.now), stored, currency)
	if err != nil {
		return false, err
	}
	return old == nil || math.Abs(*old-income) > 0.005, nil
}

// convertStored is a stored amount in the plan's currency, or nil when there is
// none. One too large for any save to accept counts as none. Zero needs no rate.
// loadPlanBasis has seen to it that there is one: a saved figure must not get
// lost.
func convertStored(ctx context.Context, c *converter, amount *float64, currency string) (*float64, error) {
	if amount == nil || *amount == 0 {
		return amount, nil
	}
	if !calculable(*amount) {
		return nil, nil
	}
	value, ok, err := c.into(ctx, *amount, currency)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("plan settings from %s to %s: %w", currency, c.to, fx.ErrMissing)
	}
	return &value, nil
}

// moneyPlan is the user's plan with ch, which is not stored. It writes nothing.
func (s *service) moneyPlan(ctx context.Context, userID uuid.UUID, acceptLanguage string, ch planChanges) (Plan, error) {
	in := ch.settings
	if in == nil {
		in = &planSettingsInput{}
	}
	b, err := s.loadPlanBasis(ctx, s.db, userID, acceptLanguage, in.Currency)
	if err != nil {
		return Plan{}, err
	}
	if err := b.apply(ctx, in, true); err != nil {
		return Plan{}, err
	}
	return s.planFrom(ctx, &b, ch.goals)
}

// savePlanSettings stores in, in the plan's currency, and returns the new plan.
// The saves of one user wait for each other, because a save keeps some of what
// is stored. The transaction reads through its own connection only: with all
// others waiting for the lock, there may be no second one.
func (s *service) savePlanSettings(ctx context.Context, userID uuid.UUID, acceptLanguage string, in *planSettingsInput) (Plan, error) {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.LockMoneyPlanSettings(ctx, userID); err != nil {
			return err
		}
		b, err := s.loadPlanBasis(ctx, tx, userID, acceptLanguage, in.Currency)
		if err != nil {
			return err
		}
		if err := b.apply(ctx, in, false); err != nil {
			return err
		}
		if !b.saved {
			b.settings.CreatedAt = b.now
		}
		b.settings.UpdatedAt = b.now
		return q.UpsertMoneyPlanSettings(ctx, goalplanningdb.UpsertMoneyPlanSettingsParams(b.settings))
	})
	if err != nil {
		return Plan{}, err
	}
	return s.moneyPlan(ctx, userID, acceptLanguage, planChanges{})
}

// loadRealNumber is the real number, and the yearly costs in the plan's
// currency.
func (s *service) loadRealNumber(ctx context.Context, b *planBasis, costs []YearlyCost) (realNumber, []yearlyCost, error) {
	in, err := s.loadRecords(ctx, b.userID, b.now, b.convert, b.settings.IncomeMonthly == nil)
	if err != nil {
		return realNumber{}, nil, err
	}
	in.income, in.spending = b.settings.IncomeMonthly, b.settings.SpendingMonthly
	if in.yearly, err = convertCosts(ctx, b.convert, costs); err != nil {
		return realNumber{}, nil, err
	}
	return surplus(in), in.yearly, nil
}

// loadPlanGoals is the user's goals with changes, nearest date first: all of
// them, and what planGoals makes of the active ones.
func (s *service) loadPlanGoals(ctx context.Context, b *planBasis, changes []planGoalChange) (rows []goalplanningdb.FinancialGoal, goals []plannedGoal, leftOut []LeftOutGoal, err error) {
	if rows, err = s.q.ListFinancialGoalsByUser(ctx, b.userID); err != nil {
		return nil, nil, nil, err
	}
	if err := changeGoals(rows, changes, b.now); err != nil {
		return nil, nil, nil, err
	}
	slices.SortFunc(rows, byTargetMonth)
	goals, leftOut, err = s.planGoals(ctx, b, rows)
	return rows, goals, leftOut, err
}

// planFrom calculates the plan from its basis, with changes to the goals.
func (s *service) planFrom(ctx context.Context, b *planBasis, changes []planGoalChange) (Plan, error) {
	costs, err := s.yearlyCosts(ctx, b.userID)
	if err != nil {
		return Plan{}, err
	}
	real, yearly, err := s.loadRealNumber(ctx, b, costs)
	if err != nil {
		return Plan{}, err
	}
	typical, tooLarge, err := s.loadTypicalMonth(ctx, b.userID, b.now, b.convert, real.amount, yearly)
	if err != nil {
		return Plan{}, err
	}
	if tooLarge != nil {
		real.monthsWithAmountTooLarge = withMonth(real.monthsWithAmountTooLarge, *tooLarge)
	}
	rows, goals, leftOut, err := s.loadPlanGoals(ctx, b, changes)
	if err != nil {
		return Plan{}, err
	}

	open := b.openMonth()
	out := Plan{
		Currency:          b.convert.to,
		Approximate:       b.convert.approximate(),
		MissingCurrencies: orEmpty(b.convert.missing()),
		CalculatedAt:      timestamp(b.now),
		IsSetUp:           b.saved,
		Needs:             []string{},
		OpenMonth:         open.String(),
		OpenUntil:         dateString((open + 1).start().AddDate(0, 0, monthCloseDays-1)),
		FirstPaymentMonth: monthOf(b.settings.FirstMonth).String(),
		FundingOrder:      b.settings.FundingOrder,
		RealNumber:        realNumberDTO(real, b),
		ExtraPerMonth:     b.settings.ExtraMonthly,
		Goals:             make([]PlanGoal, 0, len(goals)),
		Parked:            []ParkedGoal{},
		LeftOut:           leftOut,
		TypicalMonth:      typicalMonthDTO(typical),
		YearlyCosts:       costs,
		yearly:            yearly,
	}
	if real.income == nil {
		out.Needs = append(out.Needs, needIncome)
	}
	if real.spending == nil {
		out.Needs = append(out.Needs, needSpending)
	}
	if len(goals)+len(leftOut) == 0 {
		out.Needs = append(out.Needs, needGoals)
	}
	for i := range rows {
		if rows[i].Status == statusPaused {
			out.Parked = append(out.Parked, parkedGoalDTO(&rows[i]))
		}
	}
	for i := range goals {
		out.Goals = append(out.Goals, goals[i].dto())
	}
	if real.amount != nil {
		available := b.available(*real.amount)
		out.Available = &available
	}
	out.fund(goals, open, fundingOrder(b.settings.FundingOrder))
	return out, nil
}

// engineGoals is goals as the engine takes them.
func engineGoals(goals []plannedGoal) []planGoal {
	engine := make([]planGoal, len(goals))
	for i := range goals {
		engine[i] = goals[i].goal
	}
	return engine
}

// paymentMonth is the month of payment n, counted from 1 in the open month.
func paymentMonth(open calendarMonth, n int) calendarMonth { return open + calendarMonth(n-1) }

// fund adds what the goals need together and, when the money available is
// known, what it does for them. goals are those of p.Goals.
func (p *Plan) fund(goals []plannedGoal, open calendarMonth, order fundingOrder) {
	engine := engineGoals(goals)
	need := planNeed(engine, order)
	if len(goals) > 0 {
		p.Need = &need
	}
	if p.Available == nil {
		return
	}
	available := *p.Available
	difference, extra := available-need, extraToCover(available, need)
	p.Difference, p.ExtraToCover = &difference, &extra
	if len(goals) > 0 {
		p.CoveragePercent = intPtr(planCoverage(available, need))
	}
	monthOfPayment := func(n int) *string {
		text := paymentMonth(open, n).String()
		return &text
	}
	for i, outcome := range runPlan(engine, available, order) {
		g := &p.Goals[i]
		g.ThisMonth = &outcome.thisMonth
		if !g.Complete {
			late := outcome.finish == nil || paymentMonth(open, *outcome.finish) > goals[i].targetMonth
			g.Late = &late
			if outcome.finish != nil {
				g.FinishMonth = monthOfPayment(*outcome.finish)
			}
		}
		step := priceStep * goals[i].rate
		if price := highestPrice(engine, i, available, order, step); price != nil {
			own := math.Round(*price/step) * priceStep
			g.HighestPrice = &own
		}
		if months := earliestMonths(engine, i, available, order); months != nil {
			g.EarliestMonth = monthOfPayment(*months)
		}
	}
}

// changeGoals applies the changes of a preview to the user's goals.
func changeGoals(rows []goalplanningdb.FinancialGoal, changes []planGoalChange, now time.Time) error {
	for _, ch := range changes {
		id, ok := portfolios.ParseSwiftUUID(ch.ID)
		i := slices.IndexFunc(rows, func(g goalplanningdb.FinancialGoal) bool { return g.ID == id })
		if !ok || i < 0 {
			return ownedGoalNotFound()
		}
		goal := &rows[i]
		if ch.TargetAmount != nil {
			if goalKind(goal.Kind) == kindDebt {
				return httpx.Unprocessable("A debt has no target amount to change")
			}
			if !(*ch.TargetAmount > 0) || *ch.TargetAmount > maximumAmount {
				return httpx.Unprocessable("The target amount is out of range")
			}
			goal.TargetAmount = *ch.TargetAmount
		}
		if ch.TargetDate != nil {
			date, ok := parseDate(*ch.TargetDate)
			if !ok || !date.After(now) {
				return httpx.Unprocessable("Target date must be in the future")
			}
			goal.TargetDate = date
		}
		if ch.Status != nil {
			goal.Status = string(*ch.Status)
		}
	}
	return nil
}

// byTargetMonth orders goals by the month of their date, the older goal first.
func byTargetMonth(a, b goalplanningdb.FinancialGoal) int {
	created := func(g goalplanningdb.FinancialGoal) time.Time {
		if g.CreatedAt == nil {
			return time.Time{}
		}
		return *g.CreatedAt
	}
	return cmp.Or(
		cmp.Compare(monthOf(a.TargetDate), monthOf(b.TargetDate)),
		created(a).Compare(created(b)),
		cmp.Compare(a.ID.String(), b.ID.String()),
	)
}
