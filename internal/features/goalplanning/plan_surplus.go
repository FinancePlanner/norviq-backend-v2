package goalplanning

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"norviq-api/internal/features/expenses"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/store/goalplanningdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The real number: what a user has left in a month, from the budgets and
// expenses of the last year, or from the figures they entered themselves.

// surplusMonths is how many finished months the real number looks back.
const surplusMonths = 12

// converter turns amounts into the plan's currency at one day's rates. It keeps
// the rate of each currency, and which currencies had none.
type converter struct {
	rates     fx.Rates
	to        string
	day       time.Time
	seen      map[string]conversion // by currency as given
	marked    []string              // missing as well, found out elsewhere
	converted bool                  // an amount was converted elsewhere
}

// conversion is how one currency becomes the plan's.
type conversion struct {
	iso    string  // the code as given when it is not a currency code
	factor float64 // 0: no rate
	exact  bool    // the plan's own currency, or its minor unit
}

// newConverter converts into to, an ISO code, at the rates of day.
func newConverter(rates fx.Rates, to string, day time.Time) *converter {
	return &converter{rates: rates, to: to, day: day, seen: map[string]conversion{}}
}

// into is amount in the plan's currency. ok is false when the currency has no
// rate; it is then in missing. All money of the plan that is not a goal's own
// comes through here, so an amount that is too large is stopped here, with
// errAmountTooLarge.
func (c *converter) into(ctx context.Context, amount float64, currency string) (value float64, ok bool, err error) {
	if !calculable(amount) {
		return 0, false, errAmountTooLarge
	}
	conv, seen := c.seen[currency]
	if !seen {
		if conv, err = c.lookup(ctx, currency); err != nil {
			return 0, false, err
		}
		c.seen[currency] = conv
	}
	if conv.factor == 0 {
		return 0, false, nil
	}
	return amount * conv.factor, true, nil
}

func (c *converter) lookup(ctx context.Context, currency string) (conversion, error) {
	iso, unit, ok := fx.Normalize(currency)
	if !ok {
		return conversion{iso: currency}, nil
	}
	if iso == c.to {
		return conversion{iso: iso, factor: unit, exact: true}, nil
	}
	// Without valuation the rates answer 1 for every pair.
	if !fx.Converting(c.rates) || !fx.Supported(iso) {
		return conversion{iso: iso}, nil
	}
	rate, err := c.rates.Rate(ctx, iso, c.to, c.day)
	if errors.Is(err, fx.ErrMissing) {
		return conversion{iso: iso}, nil
	}
	if err != nil {
		return conversion{}, err
	}
	return conversion{iso: iso, factor: rate.Value * unit}, nil
}

// markMissing puts currencies, as ISO codes, in missing.
func (c *converter) markMissing(currencies ...string) { c.marked = append(c.marked, currencies...) }

// fresh is a converter like c that has converted nothing yet.
func (c *converter) fresh() *converter { return newConverter(c.rates, c.to, c.day) }

// missing lists the currencies that had no rate, sorted.
func (c *converter) missing() []string {
	codes := map[string]struct{}{}
	for _, conv := range c.seen {
		if conv.factor == 0 {
			codes[conv.iso] = struct{}{}
		}
	}
	for _, code := range c.marked {
		codes[code] = struct{}{}
	}
	return slices.Sorted(maps.Keys(codes))
}

// approximate reports whether any amount was converted at a rate.
func (c *converter) approximate() bool {
	for _, conv := range c.seen {
		if conv.factor != 0 && !conv.exact {
			return true
		}
	}
	return c.converted
}

// monthRecord is a finished month with at least one expense, in the plan's
// currency.
type monthRecord struct {
	month           calendarMonth
	spending        map[string]float64 // own share by pillar
	salary          *float64           // nil: no budget that month; 0: never entered
	currencyGuessed bool               // the month has no budget to name its currency
}

// yearlyCost is a cost that comes once a year, in the plan's currency. month
// counts from 1.
type yearlyCost struct {
	name   string
	amount float64
	month  int
}

// surplusInput is what the real number is calculated from.
type surplusInput struct {
	records          []monthRecord   // months of the window, oldest first
	withoutRate      []monthRecord   // months of the window with expenses in a currency without a rate; no amounts
	tooLarge         []calendarMonth // months left out because of an amount the plan cannot calculate with, oldest first
	window           []calendarMonth // the finished months looked at
	latestSalary     *float64        // for when no month of records has a salary
	income, spending *float64        // the user's own monthly figures
	yearly           []yearlyCost
}

// realNumber is what is left in a month, and where it comes from. All amounts
// are monthly.
type realNumber struct {
	amount                         *float64 // nil: income or spending unknown
	income, spending               *float64 // nil: unknown
	incomeEntered, spendingEntered bool
	futureYou                      float64 // average, not part of spending
	yearlyNotInSpending            float64 // yearly costs of months that are not used

	monthsUsed, monthsWithoutSpending, monthsWithGuessedCurrency, monthsWithoutRate []calendarMonth

	monthsWithAmountTooLarge []calendarMonth // can be months before or after the window
}

// finishedMonths is the window of the real number: the months before the one
// now falls in, oldest first.
func finishedMonths(now time.Time) []calendarMonth {
	months := make([]calendarMonth, surplusMonths)
	for i := range months {
		months[i] = monthOf(now) - surplusMonths + calendarMonth(i)
	}
	return months
}

// surplus is income less spending in an average month. Money put into Future
// You is not spending: it is what the goals are paid from.
func surplus(in surplusInput) realNumber {
	out := realNumber{
		income: in.income, incomeEntered: in.income != nil,
		spending: in.spending, spendingEntered: in.spending != nil,
		monthsWithAmountTooLarge: in.tooLarge,
	}
	used := map[calendarMonth]bool{}
	hasData := map[int]bool{} // by month of the year, from 1
	var spent, futureYou, salaries float64
	paid := 0
	for _, r := range in.records {
		used[r.month] = true
		hasData[int(r.month.start().Month())] = true
		out.monthsUsed = append(out.monthsUsed, r.month)
		// In a fixed order, so that the same records always give the same sum.
		for _, pillar := range slices.Sorted(maps.Keys(r.spending)) {
			if pillar == string(expenses.PillarFutureYou) {
				futureYou += r.spending[pillar]
			} else {
				spent += r.spending[pillar]
			}
		}
		if r.salary != nil && *r.salary > 0 {
			salaries += *r.salary
			paid++
		}
	}
	for _, r := range in.withoutRate {
		out.monthsWithoutRate = append(out.monthsWithoutRate, r.month)
	}
	for _, r := range slices.Concat(in.records, in.withoutRate) {
		if r.currencyGuessed {
			out.monthsWithGuessedCurrency = append(out.monthsWithGuessedCurrency, r.month)
		}
	}
	slices.Sort(out.monthsWithGuessedCurrency)
	for _, m := range in.window {
		if !used[m] && !slices.Contains(out.monthsWithoutRate, m) && !slices.Contains(in.tooLarge, m) {
			out.monthsWithoutSpending = append(out.monthsWithoutSpending, m)
		}
	}

	if months := float64(len(in.records)); months > 0 {
		out.futureYou = futureYou / months
		if !out.spendingEntered {
			average := spent / months
			out.spending = &average
			// The expenses of a month without a rate or with an amount too
			// large are not counted, so its yearly costs are added like those
			// of a month without expenses.
			for _, cost := range in.yearly {
				if !hasData[cost.month] {
					out.yearlyNotInSpending += cost.amount / 12
				}
			}
		}
	}
	if !out.incomeEntered {
		salary := in.latestSalary
		if paid > 0 {
			average := salaries / float64(paid)
			salary = &average
		}
		if salary != nil && *salary > 0 {
			out.income = salary
		}
	}
	if out.income != nil && out.spending != nil {
		amount := *out.income - *out.spending - out.yearlyNotInSpending
		out.amount = &amount
	}
	return out
}

// typicalMonth is a month as the budget plans it, next to the real number. All
// amounts are monthly and in the plan's currency.
type typicalMonth struct {
	takeHome, fundamentals, fun, other float64
	left                               float64 // before Future You
	gap                                float64 // how much more is left than in reality
	yearlyCosts                        float64 // all yearly costs, per month
	notFound                           float64 // the gap that yearly costs do not explain
	matchesYear                        bool    // reality leaves as much, or more
}

// against completes the planned month with the real number and the yearly costs.
func (m typicalMonth) against(real float64, yearly []yearlyCost) typicalMonth {
	for _, cost := range yearly {
		m.yearlyCosts += cost.amount / 12
	}
	m.left = m.takeHome - m.fundamentals - m.fun - m.other
	noise := needNoise(m.takeHome)
	if m.gap = m.left - real; math.Abs(m.gap) <= noise {
		m.gap = 0
	}
	if m.notFound = m.gap - m.yearlyCosts; m.notFound <= noise {
		m.notFound = 0
	}
	m.matchesYear = m.gap <= 0
	return m
}

// canonicalPillar is a stored pillar as the expenses feature reads it.
func canonicalPillar(raw string) string {
	if p, ok := expenses.ParsePillar(raw); ok {
		return string(p)
	}
	return raw
}

// nearestBudget is the budget closest to month m, the earlier one of two as
// close, or nil. budgets are oldest first.
func nearestBudget(budgets []goalplanningdb.ListPlanBudgetsRow, m calendarMonth) *goalplanningdb.ListPlanBudgetsRow {
	var nearest *goalplanningdb.ListPlanBudgetsRow
	best := 0
	for i := range budgets {
		distance := abs(int(monthOf(budgets[i].MonthStart) - m))
		if nearest == nil || distance < best {
			nearest, best = &budgets[i], distance
		}
	}
	return nearest
}

// newestSalary is the newest budget, up to month last, that has a salary the
// plan can calculate with, or nil. tooLarge are the months of newer budgets it
// cannot calculate with. A stored salary of 0 was never entered. budgets are
// oldest first.
func newestSalary(budgets []goalplanningdb.ListPlanBudgetsRow, last calendarMonth) (newest *goalplanningdb.ListPlanBudgetsRow, tooLarge []calendarMonth) {
	for i := range slices.Backward(budgets) {
		switch budget := &budgets[i]; {
		case monthOf(budget.MonthStart) > last:
		case !calculable(budget.NetSalary):
			tooLarge = append(tooLarge, monthOf(budget.MonthStart))
		case budget.NetSalary > 0:
			return budget, tooLarge
		}
	}
	return nil, tooLarge
}

// withMonth is months, sorted and each once, with m.
func withMonth(months []calendarMonth, m calendarMonth) []calendarMonth {
	i, found := slices.BinarySearch(months, m)
	if found {
		return months
	}
	return slices.Insert(months, i, m)
}

// loadRecords reads the finished months, for surplus. Expenses do not store
// their currency: it is their month's budget's, else the nearest budget's, else
// the plan's. A month that has expenses or a salary too large to calculate with
// is in tooLarge only. Salaries are used only when withSalary is set, and
// latestSalary is there only when no month of records has one.
func (s *service) loadRecords(ctx context.Context, userID uuid.UUID, now time.Time, c *converter, withSalary bool) (surplusInput, error) {
	in := surplusInput{window: finishedMonths(now)}
	budgets, err := s.q.ListPlanBudgets(ctx, userID)
	if err != nil {
		return surplusInput{}, err
	}
	thisMonth := monthOf(now)
	rows, err := s.q.ListMonthlySpending(ctx, goalplanningdb.ListMonthlySpendingParams{
		UserID: userID, FromDay: in.window[0].start(), BeforeDay: thisMonth.start(),
	})
	if err != nil {
		return surplusInput{}, err
	}
	salaryKnown := false
	for _, m := range in.window {
		var spending []goalplanningdb.ListMonthlySpendingRow
		for len(rows) > 0 && calendarMonth(rows[0].Month) == m {
			spending, rows = append(spending, rows[0]), rows[1:]
		}
		budget := nearestBudget(budgets, m)
		hasBudget := budget != nil && monthOf(budget.MonthStart) == m
		if (hasBudget && !calculable(budget.NetSalary)) ||
			slices.ContainsFunc(spending, func(r goalplanningdb.ListMonthlySpendingRow) bool { return !calculable(r.Spent) }) {
			in.tooLarge = append(in.tooLarge, m)
			continue
		}
		if len(spending) == 0 {
			continue
		}
		r := monthRecord{month: m, spending: map[string]float64{}, currencyGuessed: !hasBudget}
		currency := c.to
		if budget != nil {
			currency = budget.CurrencyCode
		}
		hasRate := true
		for _, row := range spending {
			spent, ok, err := c.into(ctx, row.Spent, currency)
			if err != nil {
				return surplusInput{}, err
			}
			hasRate = ok
			r.spending[canonicalPillar(row.Pillar)] += spent
		}
		if !hasRate {
			in.withoutRate = append(in.withoutRate, monthRecord{month: m, currencyGuessed: r.currencyGuessed})
			continue
		}
		if withSalary && hasBudget {
			salary, _, err := c.into(ctx, budget.NetSalary, currency)
			if err != nil {
				return surplusInput{}, err
			}
			r.salary = &salary
			salaryKnown = salaryKnown || salary > 0
		}
		in.records = append(in.records, r)
	}
	if !withSalary || salaryKnown {
		return in, nil
	}
	budget, tooLarge := newestSalary(budgets, thisMonth)
	for _, m := range tooLarge {
		in.tooLarge = withMonth(in.tooLarge, m)
	}
	if budget != nil {
		salary, ok, err := c.into(ctx, budget.NetSalary, budget.CurrencyCode)
		if err != nil {
			return surplusInput{}, err
		}
		if ok {
			in.latestSalary = &salary
		}
	}
	return in, nil
}

// loadTypicalMonth is the newest budget with a salary and a plan, up to the
// current month, next to the real number. It is nil without a real number,
// without such a budget, and when that budget's currency has no rate or one of
// its amounts is too large to calculate with. tooLarge is its month then.
func (s *service) loadTypicalMonth(ctx context.Context, userID uuid.UUID, now time.Time, c *converter, real *float64, yearly []yearlyCost) (typical *typicalMonth, tooLarge *calendarMonth, err error) {
	if real == nil {
		return nil, nil, nil
	}
	budget, err := s.q.GetTypicalBudget(ctx, goalplanningdb.GetTypicalBudgetParams{
		UserID: userID, BeforeDay: (monthOf(now) + 1).start(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	items, err := s.q.ListPlannedByPillar(ctx, goalplanningdb.ListPlannedByPillarParams{UserID: userID, SnapshotID: budget.ID})
	if err != nil {
		return nil, nil, err
	}
	if !calculable(budget.NetSalary) ||
		slices.ContainsFunc(items, func(r goalplanningdb.ListPlannedByPillarRow) bool { return !calculable(r.Planned) }) {
		month := monthOf(budget.MonthStart)
		return nil, &month, nil
	}
	var m typicalMonth
	var ok bool
	if m.takeHome, ok, err = c.into(ctx, budget.NetSalary, budget.CurrencyCode); err != nil || !ok {
		return nil, nil, err
	}
	for _, item := range items {
		planned, _, err := c.into(ctx, item.Planned, budget.CurrencyCode)
		if err != nil {
			return nil, nil, err
		}
		switch canonicalPillar(item.Pillar) {
		case string(expenses.PillarFutureYou):
		case string(expenses.PillarFundamentals):
			m.fundamentals += planned
		case string(expenses.PillarFun):
			m.fun += planned
		default:
			m.other += planned
		}
	}
	m = m.against(*real, yearly)
	return &m, nil, nil
}
