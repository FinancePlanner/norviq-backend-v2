package goalplanning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// maximumAmount is the largest amount of money a user can enter.
const maximumAmount = 1e12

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

// loadPlanBasis reads the settings, or the defaults for a user without any.
// Their amounts are still in the currency they were saved in: apply converts
// them. The plan's currency is the display currency the user chose, else the
// one of the settings. Only a user with neither gets a currency that can
// depend on the request, so that every client shows the same plan.
//
// Without a rate between the two, the plan stays in the currency of the
// settings and the chosen one is missing. Saved figures would be unknown
// otherwise, and a client that sends back what it was shown would erase them.
func (s *service) loadPlanBasis(ctx context.Context, userID uuid.UUID, acceptLanguage string) (planBasis, error) {
	b := planBasis{userID: userID, now: s.now()}
	currency, source, err := portfolio.ResolveDisplayCurrency(ctx, s.db, userID, acceptLanguage)
	if err != nil {
		return planBasis{}, err
	}
	b.settings, err = s.q.GetMoneyPlanSettings(ctx, userID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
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
		rates = portfolio.RatesFor(s.db)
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
	} else if !keep {
		b.settings.IncomeConfirmedAt = nil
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
	return math.Abs(*old-income) > 0.005, nil
}

// convertStored is a stored amount in the plan's currency, or nil when there is
// none. Zero needs no rate. loadPlanBasis has seen to it that there is one: a
// saved figure must not get lost.
func convertStored(ctx context.Context, c *converter, amount *float64, currency string) (*float64, error) {
	if amount == nil || *amount == 0 {
		return amount, nil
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
	b, err := s.loadPlanBasis(ctx, userID, acceptLanguage)
	if err != nil {
		return Plan{}, err
	}
	in := ch.settings
	if in == nil {
		in = &planSettingsInput{}
	}
	if err := b.apply(ctx, in, true); err != nil {
		return Plan{}, err
	}
	return s.planFrom(ctx, &b, ch.goals)
}

// savePlanSettings stores in, in the plan's currency, and returns the new plan.
func (s *service) savePlanSettings(ctx context.Context, userID uuid.UUID, acceptLanguage string, in *planSettingsInput) (Plan, error) {
	b, err := s.loadPlanBasis(ctx, userID, acceptLanguage)
	if err != nil {
		return Plan{}, err
	}
	if err := b.apply(ctx, in, false); err != nil {
		return Plan{}, err
	}
	if !b.saved {
		b.settings.CreatedAt = b.now
	}
	b.settings.UpdatedAt = b.now
	if err := s.q.UpsertMoneyPlanSettings(ctx, goalplanningdb.UpsertMoneyPlanSettingsParams(b.settings)); err != nil {
		return Plan{}, err
	}
	b.saved = true
	return s.planFrom(ctx, &b, nil)
}

// planFrom calculates the plan from its basis, with changes to the goals.
func (s *service) planFrom(ctx context.Context, b *planBasis, changes []planGoalChange) (Plan, error) {
	costs, err := s.yearlyCosts(ctx, b.userID)
	if err != nil {
		return Plan{}, err
	}
	yearly, err := convertCosts(ctx, b.convert, costs)
	if err != nil {
		return Plan{}, err
	}
	records, withoutRate, latestSalary, err := s.loadRecords(ctx, b.userID, b.now, b.convert, b.settings.IncomeMonthly == nil)
	if err != nil {
		return Plan{}, err
	}
	real := surplus(surplusInput{
		records: records, withoutRate: withoutRate, window: finishedMonths(b.now), latestSalary: latestSalary,
		income: b.settings.IncomeMonthly, spending: b.settings.SpendingMonthly, yearly: yearly,
	})
	typical, err := s.loadTypicalMonth(ctx, b.userID, b.now, b.convert, real.amount, yearly)
	if err != nil {
		return Plan{}, err
	}
	rows, err := s.q.ListFinancialGoalsByUser(ctx, b.userID)
	if err != nil {
		return Plan{}, err
	}
	if err := changeGoals(rows, changes, b.now); err != nil {
		return Plan{}, err
	}
	slices.SortFunc(rows, byTargetMonth)
	goals, leftOut, err := s.planGoals(ctx, b, rows)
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
		available := *real.amount + b.settings.ExtraMonthly
		out.Available = &available
	}
	out.fund(goals, open, fundingOrder(b.settings.FundingOrder))
	return out, nil
}

// fund adds what the goals need together and, when the money available is
// known, what it does for them. goals are those of p.Goals.
func (p *Plan) fund(goals []plannedGoal, open calendarMonth, order fundingOrder) {
	engine := make([]planGoal, len(goals))
	for i := range goals {
		engine[i] = goals[i].goal
	}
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
	// Month 1 of the engine is the open month.
	monthOfPayment := func(n int) *string {
		text := (open + calendarMonth(n-1)).String()
		return &text
	}
	for i, outcome := range runPlan(engine, available, order) {
		g := &p.Goals[i]
		g.ThisMonth = &outcome.thisMonth
		if !g.Complete {
			late := outcome.finish == nil || open+calendarMonth(*outcome.finish-1) > goals[i].targetMonth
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

// plannedGoal is an active goal at the start of the open month. Its amounts are
// in the plan's currency, except those of row.
type plannedGoal struct {
	row         *goalplanningdb.FinancialGoal
	goal        planGoal
	rate        float64 // the plan's currency for one unit of the goal's
	targetMonth calendarMonth
	datePassed  bool
	saved       float64 // debt: paid off; invested goal: worth today
	logged      float64 // money dated in the open month or later
	unpriced    []string
}

// planGoals is the active goals of rows, in the same order. Goals that cannot
// be counted, because of a rate or a price, are in leftOut instead.
func (s *service) planGoals(ctx context.Context, b *planBasis, rows []goalplanningdb.FinancialGoal) (goals []plannedGoal, leftOut []LeftOutGoal, err error) {
	leftOut = []LeftOutGoal{}
	open := b.openMonth()
	var ids []uuid.UUID
	for i := range rows {
		row := &rows[i]
		if row.Status != statusActive {
			continue
		}
		// With a converter of its own, because a goal that is left out has no
		// amount in the plan.
		convert := b.convert.fresh()
		rate, ok, err := convert.into(ctx, 1, row.BaseCurrency)
		if err != nil {
			return nil, nil, err
		}
		value := holdingsValue{}
		if !ok {
			value.leftOut = reasonNoRate
		} else if goalKind(row.Kind) == kindInvest {
			if value, err = s.investedValue(ctx, row, convert); err != nil {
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
		g.goal.months, g.datePassed = paymentsLeft(open, g.targetMonth)
		goals, ids = append(goals, g), append(ids, row.ID)
	}
	if len(goals) == 0 {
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
	for i := range goals {
		goals[i].fill(open, byGoal[goals[i].row.ID])
	}
	return goals, leftOut, nil
}

// fill adds the amounts of g, whose money is oldest first. An invested goal has
// its value already.
func (g *plannedGoal) fill(open calendarMonth, money []goalplanningdb.ListPlanContributionsRow) {
	before := len(money)
	for before > 0 && monthOf(money[before-1].OccurredAt) >= open {
		before--
		g.logged += money[before].Amount * g.rate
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
