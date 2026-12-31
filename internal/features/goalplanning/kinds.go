package goalplanning

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/goalplanningdb"
	"norviq-api/internal/store/portfoliodb"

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
		(in.DebtMinimumPayment != nil && !within(*in.DebtMinimumPayment, 0, maximumAmount)) ||
		(in.DebtBalance != nil && !within(*in.DebtBalance, 0, maximumAmount)) {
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
// keep Vapor's whole elapsed months. A savings goal or debt whose date is in this
// month or over is due now, which is one payment.
func monthsLeft(goal *goalplanningdb.FinancialGoal, from, targetDate time.Time) int {
	if goalKind(goal.Kind) == kindInvest {
		return max(0, monthsBetween(from, targetDate))
	}
	from, targetDate = from.UTC(), targetDate.UTC()
	return max(1, (targetDate.Year()-from.Year())*12+int(targetDate.Month())-int(from.Month()))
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

// Quotes come from outside and can take long, so a plan has one time limit for
// all of them, the batch calls included. What has no quote by then counts as
// unpriced, unless there is a stored close.
const (
	singleQuotesAtOnce = 10
	quotesTimeout      = 5 * time.Second
)

// planQuotes is the batch call of a Quoter, for one plan. A Quoter's own fails
// as a whole when one symbol fails. Then, and when it has none, each symbol is
// asked for by itself and those that fail are left out of the answer. The other
// portfolios of the plan do not ask for any symbol again, also not for those
// there was no time for, so a symbol has one price in the whole plan.
type planQuotes struct {
	Quoter
	logger   *slog.Logger
	known    map[string]*marketdata.QuoteResponse // by symbol that was asked for; nil: it has no quote
	deadline time.Time                            // for all quotes, set by the first call
}

func (q *planQuotes) QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	var out marketdata.QuoteBatchResponse
	var unknown []string
	for _, symbol := range symbols {
		if quote, asked := q.known[symbol]; !asked {
			unknown = append(unknown, symbol)
		} else if quote != nil {
			out.Quotes = append(out.Quotes, *quote)
		}
	}
	if len(unknown) == 0 {
		return out, nil
	}
	if q.known == nil {
		q.known = map[string]*marketdata.QuoteResponse{}
	}
	inTime, cancel := q.limit(ctx)
	defer cancel()
	if source, ok := q.Quoter.(portfolio.QuoteSource); ok && inTime.Err() == nil {
		batch, err := source.QuoteBatch(inTime, unknown)
		if err == nil {
			q.keep(unknown, batch.Quotes)
			out.Quotes = append(out.Quotes, batch.Quotes...)
			return out, nil
		}
		if ctx.Err() == nil && q.logger != nil {
			q.logger.Warn("goal plan: quote batch failed, asking per symbol if there is time", "symbols", len(unknown), "error", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return marketdata.QuoteBatchResponse{}, err
	}
	q.askEach(inTime, unknown)
	for _, symbol := range unknown {
		if quote := q.known[symbol]; quote != nil {
			out.Quotes = append(out.Quotes, *quote)
		}
	}
	return out, nil
}

// keep remembers the quotes of a batch call for symbols. The quotes may write a
// symbol their own way, and valuation compares them normalized.
func (q *planQuotes) keep(symbols []string, quotes []marketdata.QuoteResponse) {
	bySymbol := make(map[string]*marketdata.QuoteResponse, len(quotes))
	for i := range quotes {
		bySymbol[portfolio.NormalizeSymbol(quotes[i].Symbol)] = &quotes[i]
	}
	for _, symbol := range symbols {
		q.known[symbol] = bySymbol[portfolio.NormalizeSymbol(symbol)]
	}
}

// limit is ctx until the time for the quotes of the plan is up.
func (q *planQuotes) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	if !q.deadline.IsZero() {
		return context.WithDeadline(ctx, q.deadline)
	}
	ctx, cancel := context.WithTimeout(ctx, quotesTimeout)
	q.deadline, _ = ctx.Deadline()
	return ctx, cancel
}

// askEach puts the quotes of symbols in known, as far as there is time.
func (q *planQuotes) askEach(ctx context.Context, symbols []string) {
	quotes := make([]*marketdata.QuoteResponse, len(symbols))
	var wg sync.WaitGroup
	slots := make(chan struct{}, singleQuotesAtOnce)
	for i, symbol := range symbols {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if quote, err := q.Quote(ctx, symbol); err == nil {
				quote.Symbol = symbol
				quotes[i] = &quote
			}
		})
	}
	wg.Wait()
	for i, symbol := range symbols {
		q.known[symbol] = quotes[i]
	}
}

// planHoldings values the portfolios of one plan. Several goals can share one, so
// what it finds is kept.
type planHoldings struct {
	db        goalplanningdb.DBTX
	userID    uuid.UUID
	valuation portfolio.ValuationService
	lists     map[uuid.UUID]*heldList
}

// heldList is a portfolio with what is held in it.
type heldList struct {
	stocks []portfoliodb.Stock  // none when nothing is held
	base   string               // its own currency, "" when that is not usable
	value  *portfolio.Valuation // in base; nil until a goal needs it
}

func (h *planHoldings) list(ctx context.Context, id uuid.UUID) (*heldList, error) {
	if l, ok := h.lists[id]; ok {
		return l, nil
	}
	stocks, err := portfoliodb.New(h.db).StocksForUserList(ctx, portfoliodb.StocksForUserListParams{UserID: h.userID, PortfolioListID: id})
	if err != nil {
		return nil, err
	}
	l := &heldList{}
	if slices.ContainsFunc(stocks, func(st portfoliodb.Stock) bool { return st.Shares > 0 }) {
		stored, err := portfolios.PortfolioBaseCurrency(ctx, h.db, id)
		if err != nil {
			return nil, err
		}
		l.stocks = stocks
		if base, _, ok := fx.Normalize(stored); ok {
			l.base = base
		}
	}
	h.lists[id] = l
	return l, nil
}

// worth is what l is worth in its own currency, at the rates of c.
func (h *planHoldings) worth(ctx context.Context, l *heldList, c *converter) (*portfolio.Valuation, error) {
	if l.value != nil {
		return l.value, nil
	}
	rates := c.rates
	if !fx.Converting(rates) {
		// Value adds up any currencies when conversion is off. These rates
		// know no pair, so it can only add up one.
		rates = fx.Static(nil)
	}
	v, err := h.valuation.Value(ctx, l.stocks, 0, l.base, rates, c.day)
	if err != nil {
		return nil, err
	}
	l.value = &v
	return l.value, nil
}

// holdingsValue is what an invested goal is worth in the plan.
type holdingsValue struct {
	amount   float64
	unpriced []string // held, but not in amount
	leftOut  string   // the reason why the plan cannot count the goal
}

// investedValue is what the holdings behind goal are worth today, in the
// currency of c. Unlike goalValue it never adds up two currencies, and never
// takes what a holding cost for its price. An amount that is too large is
// errAmountTooLarge. Each portfolio is valued in its own currency first, which
// is also that of a holding without one.
func (s *service) investedValue(ctx context.Context, goal *goalplanningdb.FinancialGoal, holdings *planHoldings, c *converter) (holdingsValue, error) {
	allocations, err := s.allocationModels(ctx, goal)
	if err != nil {
		return holdingsValue{}, err
	}
	var out holdingsValue
	held, priced, noRate := false, false, false
	for _, a := range allocations {
		list, err := holdings.list(ctx, a.PortfolioListID)
		if err != nil {
			return holdingsValue{}, err
		}
		if len(list.stocks) == 0 {
			continue
		}
		if list.base == "" {
			noRate = true
			continue
		}
		if _, ok, err := c.into(ctx, 1, list.base); err != nil {
			return holdingsValue{}, err
		} else if !ok {
			noRate = true
			continue
		}
		v, err := holdings.worth(ctx, list, c)
		if err != nil {
			return holdingsValue{}, err
		}
		if len(v.FxMissing) > 0 {
			c.markMissing(v.FxMissing...)
			noRate = true
		}
		c.converted = c.converted || v.Fx.Converted
		held = held || len(v.Holdings)+len(v.Unpriced) > 0
		priced = priced || len(v.Holdings) > 0
		out.unpriced = append(out.unpriced, v.Unpriced...)
		value, _, err := c.into(ctx, v.HoldingsMarketValue*a.AllocationPercentage/100, list.base)
		if err != nil {
			return holdingsValue{}, err
		}
		out.amount += value
	}
	slices.Sort(out.unpriced)
	out.unpriced = slices.Compact(out.unpriced)
	switch {
	case noRate:
		out.leftOut = reasonNoRate
	case held && !priced:
		out.leftOut = reasonNoPrice
	case !held:
		// planGoals has the rate of the goal's own currency already.
		out.amount, _, err = c.into(ctx, goal.StartingCapital, goal.BaseCurrency)
	}
	return out, err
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
