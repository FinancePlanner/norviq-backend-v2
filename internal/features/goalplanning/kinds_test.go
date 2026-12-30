package goalplanning_test

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/goalplanning"

	"github.com/google/uuid"
)

const zeroID = "00000000-0000-0000-0000-000000000000"

func savingsBody(name string, target, starting float64) map[string]any {
	return map[string]any{
		"kind": "savings", "name": name, "goalType": "custom", "targetAmount": target, "targetDate": targetDate(1),
		"baseCurrency": "EUR", "startingCapital": starting, "monthlyContribution": 417,
		"annualContributionGrowth": 0, "inflationAssumption": 0, "riskProfile": "conservative", "status": "active",
		"portfolioAllocations": []any{}, "expenseCategoryLinks": []any{},
	}
}

// debtBody is a debt at 18% a year.
func debtBody(name string, balance, minimum, monthly float64) map[string]any {
	b := savingsBody(name, balance, 0)
	b["kind"], b["debtAnnualRate"], b["debtMinimumPayment"], b["monthlyContribution"] = "debt", 0.18, minimum, monthly
	return b
}

func allocated(portfolio uuid.UUID) []any {
	return []any{map[string]any{"id": uuid.NewString(), "portfolioListId": portfolio.String(), "allocationPercentage": 100}}
}

func (e *env) log(token, goalID string, amount float64) {
	e.t.Helper()
	expectStatus(e.t, e.Do(http.MethodPost, "/v1/financial-goals/"+goalID+"/contributions", token, map[string]any{
		"amount": amount, "occurredAt": time.Now().UTC().Format("2006-01-02"),
	}), http.StatusOK, "")
}

func (e *env) put(token, goalID string, body any) goalplanning.FinancialGoal {
	e.t.Helper()
	r := e.Do(http.MethodPut, "/v1/financial-goals/"+goalID, token, body)
	expectStatus(e.t, r, http.StatusOK, "")
	var g goalplanning.FinancialGoal
	r.JSON(e.t, &g)
	return g
}

func (e *env) expectValue(token, goalID string, want float64) goalplanning.Progress {
	e.t.Helper()
	p := e.progress(token, goalID)
	if math.Abs(p.CurrentValue-want) > 0.01 {
		e.t.Fatalf("current value %v, want %v", p.CurrentValue, want)
	}
	return p
}

func TestSavingsGoalNeedsNoPortfolio(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("savings")
	goal := e.create(token, savingsBody("Japan", 5000, 0))
	if goal.Kind != "savings" || goal.GoalType != "custom" || goal.ExpectedAnnualReturn != 0 || len(goal.PortfolioAllocations) != 0 {
		t.Fatalf("goal %+v", goal)
	}
	if goal.PortfolioListID != zeroID {
		t.Fatalf("a user without portfolios is told %q", goal.PortfolioListID)
	}
	portfolio := e.portfolio(user, "Main")
	var again goalplanning.FinancialGoal
	e.Do(http.MethodGet, "/v1/financial-goals/"+goal.ID, token, nil).JSON(t, &again)
	if !strings.EqualFold(again.PortfolioListID, portfolio.String()) {
		t.Fatalf("a user with a portfolio is told %q", again.PortfolioListID)
	}
}

func TestLoggedMoneyRaisesASavingsGoal(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("logged")
	goal := e.create(token, savingsBody("Japan", 5000, 500))
	e.expectValue(token, goal.ID, 500)
	e.log(token, goal.ID, 417)
	p := e.expectValue(token, goal.ID, 917)
	if len(p.Warnings) != 0 {
		t.Fatalf("warnings %v", p.Warnings)
	}
	// One month's money must not read as a third of a month's.
	if p.DriftState == "behind" {
		t.Fatalf("a goal paid as planned is %q", p.DriftState)
	}
}

func TestSavingsReturnRange(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("range")
	e.grantPro(user)
	for _, tc := range []struct {
		rate float64
		want int
	}{{0, 200}, {0.02, 200}, {0.10, 200}, {0.11, 422}, {-0.01, 422}} {
		body := savingsBody("Savings", 5000, 0)
		body["expectedAnnualReturn"] = tc.rate
		expectStatus(t, e.Do(http.MethodPost, "/v1/financial-goals", token, body), tc.want, "")
	}
}

func TestSavingsGoalRejectsAPortfolio(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("reject")
	body := savingsBody("Japan", 5000, 0)
	body["portfolioAllocations"] = allocated(e.portfolio(user, "Main"))
	expectStatus(t, e.Do(http.MethodPost, "/v1/financial-goals", token, body), http.StatusUnprocessableEntity, "portfolio")
}

func TestSavingsGoalsShareNoCapacity(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("capacity")
	e.create(token, goalBody("Invested", e.portfolio(user, "Main"), 0, 0))
	e.create(token, savingsBody("Japan", 5000, 0))
}

func TestGoalWithoutKindIsInvest(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("invest")
	goal := e.create(token, goalBody("Invested", e.portfolio(user, "Main"), 0, 0.02))
	if goal.Kind != "invest" || goal.InflationAssumption != 0.02 || len(goal.PortfolioAllocations) != 1 || goal.DebtBalance != nil {
		t.Fatalf("goal %+v", goal)
	}
}

func TestUnknownKindIsRefused(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("unknown")
	body := savingsBody("Japan", 5000, 0)
	body["kind"] = "lottery"
	expectStatus(t, e.Do(http.MethodPost, "/v1/financial-goals", token, body), http.StatusBadRequest, "")
}

// An iPhone from before kinds edits a savings goal: it sends the whole goal,
// no kind, and the investing fields its form always has.
func TestOldClientEditKeepsTheKind(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("old")
	portfolio := e.portfolio(user, "Main")
	body := savingsBody("Japan", 5000, 500)
	body["expectedAnnualReturn"] = 0.02
	saving := e.create(token, body)
	e.log(token, saving.ID, 417)
	debt := e.create(token, debtBody("Card", 2400, 60, 160))
	e.log(token, debt.ID, 400)

	old := goalBody("Japan 2027", portfolio, 0.03, 0.02)
	old["targetAmount"], old["startingCapital"] = 5000, 500
	got := e.put(token, saving.ID, old)
	if got.Name != "Japan 2027" || got.Kind != "savings" || got.ExpectedAnnualReturn != 0.02 ||
		got.InflationAssumption != 0 || got.AnnualContributionGrowth != 0 || len(got.PortfolioAllocations) != 0 {
		t.Fatalf("savings goal %+v", got)
	}
	e.expectValue(token, saving.ID, 917)

	old["name"], old["targetAmount"] = "Visa", 2400
	got = e.put(token, debt.ID, old)
	if got.Name != "Visa" || got.Kind != "debt" || got.DebtAnnualRate == nil || *got.DebtAnnualRate != 0.18 ||
		got.DebtMinimumPayment == nil || *got.DebtMinimumPayment != 60 {
		t.Fatalf("debt %+v", got)
	}
	e.expectValue(token, debt.ID, 400)
}

func TestInvestToSavings(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("convert")
	goal := e.create(token, goalBody("Fund", e.portfolio(user, "Main"), 0, 0.02))
	e.log(token, goal.ID, 300)
	got := e.put(token, goal.ID, savingsBody("Fund", 5000, 1200))
	if got.Kind != "savings" || len(got.PortfolioAllocations) != 0 {
		t.Fatalf("goal %+v", got)
	}
	// The 300 is already in the 1200 the user confirmed.
	e.expectValue(token, goal.ID, 1200)
	// Logged the same day: counted, once.
	e.log(token, goal.ID, 100)
	e.expectValue(token, goal.ID, 1300)
	// Saving the form again must not restart the count.
	e.put(token, goal.ID, savingsBody("Fund", 5000, 1200))
	e.expectValue(token, goal.ID, 1300)
}

func TestSavingsToInvest(t *testing.T) {
	e := newEnv(t, stubQuotes{"AAPL": 100})
	user, token := e.user("invest")
	goal := e.create(token, savingsBody("Fund", 5000, 700))
	body := goalBody("Fund", uuid.New(), 0, 0)
	body["kind"], body["portfolioAllocations"] = "invest", []any{}
	expectStatus(t, e.Do(http.MethodPut, "/v1/financial-goals/"+goal.ID, token, body), http.StatusUnprocessableEntity, "Create a portfolio")
	portfolio := e.portfolio(user, "Main")
	e.exec(`INSERT INTO stocks (id, user_id, portfolio_list_id, symbol, shares, buy_price, buy_date, created_at)
		VALUES ($1, $2, $3, 'AAPL', 10, 80, '2024-01-01', now())`, uuid.New(), user, portfolio)
	body["portfolioAllocations"] = allocated(portfolio)
	if got := e.put(token, goal.ID, body); got.Kind != "invest" || len(got.PortfolioAllocations) != 1 {
		t.Fatalf("goal %+v", got)
	}
	e.expectValue(token, goal.ID, 1000)
}

func TestDebtNeverChangesKind(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("fixed")
	debt := e.create(token, debtBody("Card", 2400, 60, 160))
	saving := e.create(token, savingsBody("Japan", 5000, 0))
	expectStatus(t, e.Do(http.MethodPut, "/v1/financial-goals/"+debt.ID, token, savingsBody("Card", 2400, 0)), http.StatusUnprocessableEntity, "debt")
	expectStatus(t, e.Do(http.MethodPut, "/v1/financial-goals/"+saving.ID, token, debtBody("Japan", 5000, 60, 0)), http.StatusUnprocessableEntity, "debt")
}

func TestDebtGoal(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("debt")
	goal := e.create(token, debtBody("Card", 2400, 60, 160.04))
	if goal.Kind != "debt" || goal.GoalType != "custom" || goal.DebtBalance == nil || *goal.DebtBalance != 2400 {
		t.Fatalf("goal %+v", goal)
	}
	p := e.expectValue(token, goal.ID, 0)
	if p.DriftState != "on_track" || p.DriftMonths == nil || p.ProjectedCompletionDate == nil || len(p.Trajectory) != 13 {
		t.Fatalf("progress %+v", p)
	}
	if last := p.Trajectory[12]; math.Abs(last.PlannedValue-2400) > 0.01 || math.Abs(last.ProjectedValue-2400) > 0.01 {
		t.Fatalf("last point %+v", last)
	}
	e.log(token, goal.ID, 400)
	e.expectValue(token, goal.ID, 400)
	e.log(token, goal.ID, 2000)
	if p := e.expectValue(token, goal.ID, 2400); p.DriftState != "complete" || p.PercentComplete != 1 {
		t.Fatalf("a cleared debt is %+v", p)
	}
}

// Three months on, the balance has grown with interest and shrunk by the
// minimum, although nobody opened the app.
func TestDebtBalanceMovesWithTime(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("time")
	goal := e.create(token, debtBody("Card", 2400, 60, 160))
	e.exec(`UPDATE financial_goals SET debt_balance_at = debt_balance_at - interval '3 months' - interval '1 day', created_at = created_at - interval '3 months' - interval '1 day' WHERE id = $1`, uuid.MustParse(goal.ID))
	balance := 2400.0
	for range 3 {
		balance = balance*1.015 - 60
	}
	e.expectValue(token, goal.ID, 2400-balance)
}

func TestDebtThatNeverClears(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("never")
	goal := e.create(token, debtBody("Card", 2400, 30, 0))
	p := e.progress(token, goal.ID)
	if p.DriftState != "insufficient_data" || p.ProjectedCompletionDate != nil || p.DriftMonths != nil || p.ProjectedValueAtTarget != 0 {
		t.Fatalf("progress %+v", p)
	}
	expectStatus(t, e.Do(http.MethodGet, "/v1/financial-goals/"+goal.ID+"/suggestions", token, nil), http.StatusOK, "")
}

func TestDebtBalanceCorrection(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("correct")
	goal := e.create(token, debtBody("Card", 2400, 60, 160))
	e.log(token, goal.ID, 400)
	body := debtBody("Card", 2400, 60, 160)

	// Sending back the balance the API reported changes nothing.
	body["debtBalance"] = 2000
	e.put(token, goal.ID, body)
	e.expectValue(token, goal.ID, 400)
	e.log(token, goal.ID, 100)
	e.expectValue(token, goal.ID, 500)

	body["debtBalance"] = 1500
	if got := e.put(token, goal.ID, body); got.DebtBalance == nil || *got.DebtBalance != 1500 {
		t.Fatalf("goal %+v", got)
	}
	e.expectValue(token, goal.ID, 900)
	e.log(token, goal.ID, 100)
	e.expectValue(token, goal.ID, 1000)

	// More borrowed than it started with: no progress, not less than none.
	body["debtBalance"] = 3000
	e.put(token, goal.ID, body)
	e.expectValue(token, goal.ID, 0)
}

func TestDebtValidation(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("invalid")
	for name, change := range map[string]func(map[string]any){
		"no rate":          func(b map[string]any) { delete(b, "debtAnnualRate") },
		"no minimum":       func(b map[string]any) { delete(b, "debtMinimumPayment") },
		"negative rate":    func(b map[string]any) { b["debtAnnualRate"] = -0.01 },
		"rate over 100%":   func(b map[string]any) { b["debtAnnualRate"] = 1.01 },
		"negative minimum": func(b map[string]any) { b["debtMinimumPayment"] = -1 },
		"negative balance": func(b map[string]any) { b["debtBalance"] = -1 },
		"a portfolio":      func(b map[string]any) { b["portfolioAllocations"] = allocated(uuid.New()) },
	} {
		t.Run(name, func(t *testing.T) {
			body := debtBody("Card", 2400, 60, 160)
			change(body)
			expectStatus(t, e.Do(http.MethodPost, "/v1/financial-goals", token, body), http.StatusUnprocessableEntity, "")
		})
	}
}

func TestAmountsHaveAnUpperLimit(t *testing.T) {
	const limit, above = 1e12, 1e12 + 1
	e := newEnv(t, nil)
	user, token := e.user("limit")
	e.grantPro(user)
	invested := goalBody("Invested", e.portfolio(user, "Main"), 0, 0)
	invested["status"] = "paused" // so that several can share the portfolio
	outOfRange := "Goal amounts or rates are out of range"

	for _, tc := range []struct {
		body   map[string]any
		field  string
		status int
		reason string
	}{
		{savingsBody("Japan", 5000, 0), "targetAmount", http.StatusBadRequest, outOfRange},
		{savingsBody("Japan", 5000, 0), "startingCapital", http.StatusBadRequest, outOfRange},
		{savingsBody("Japan", 5000, 0), "monthlyContribution", http.StatusBadRequest, outOfRange},
		{invested, "targetAmount", http.StatusBadRequest, outOfRange},
		{invested, "startingCapital", http.StatusBadRequest, outOfRange},
		{invested, "monthlyContribution", http.StatusBadRequest, outOfRange},
		{debtBody("Card", 2400, 60, 160), "targetAmount", http.StatusBadRequest, outOfRange},
		{debtBody("Card", 2400, 60, 160), "monthlyContribution", http.StatusBadRequest, outOfRange},
		{debtBody("Card", 2400, 60, 160), "debtBalance", http.StatusUnprocessableEntity, "out of range"},
		{debtBody("Card", 2400, 60, 160), "debtMinimumPayment", http.StatusUnprocessableEntity, "out of range"},
	} {
		t.Run(fmt.Sprint(tc.body["name"], " ", tc.field), func(t *testing.T) {
			with := func(amount float64) map[string]any {
				body := maps.Clone(tc.body)
				body[tc.field] = amount
				return body
			}
			id := e.create(token, with(limit)).ID
			e.put(token, id, with(limit))
			e.progress(token, id)
			expectStatus(t, e.Do(http.MethodPost, "/v1/financial-goals", token, with(above)), tc.status, tc.reason)
			expectStatus(t, e.Do(http.MethodPut, "/v1/financial-goals/"+id, token, with(above)), tc.status, tc.reason)
		})
	}

	goal := "/v1/financial-goals/" + e.create(token, savingsBody("Japan", 5000, 0)).ID
	contribution := func(amount float64) map[string]any {
		return map[string]any{"amount": amount, "occurredAt": "2026-01-01"}
	}
	expectStatus(t, e.Do(http.MethodPost, goal+"/contributions", token, contribution(limit)), http.StatusOK, "")
	expectStatus(t, e.Do(http.MethodPost, goal+"/contributions", token, contribution(above)), http.StatusBadRequest, outOfRange)
	expectStatus(t, e.Do(http.MethodPost, goal+"/contributions", token, contribution(0)), http.StatusBadRequest, "Contribution must be positive")
	whatIf := func(amount float64) map[string]any { return map[string]any{"monthlyContribution": amount} }
	expectStatus(t, e.Do(http.MethodPost, goal+"/what-if", token, whatIf(limit)), http.StatusOK, "")
	expectStatus(t, e.Do(http.MethodPost, goal+"/what-if", token, whatIf(above)), http.StatusBadRequest, "Invalid what-if assumptions")
}

// A late goal is told how much more it needs, counted from what was planned.
func TestSuggestionsForSavingsAndDebt(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("suggest")
	late := savingsBody("Japan", 5000, 0)
	late["monthlyContribution"] = 200
	debt := debtBody("Card", 2400, 60, 60)
	for _, tc := range []struct {
		body map[string]any
		want float64
	}{{late, 5000.0/12 - 200}, {debt, 100.03}} {
		goal := e.create(token, tc.body)
		var got []goalplanning.Suggestion
		r := e.Do(http.MethodGet, "/v1/financial-goals/"+goal.ID+"/suggestions", token, nil)
		expectStatus(t, r, http.StatusOK, "")
		r.JSON(t, &got)
		if len(got) == 0 || got[0].Kind != "increase_contribution" || got[0].MonthlyAmount == nil || math.Abs(*got[0].MonthlyAmount-tc.want) > 0.02 {
			t.Fatalf("suggestions %+v, want %v more a month", got, tc.want)
		}
		for _, s := range got {
			if s.Kind == "rebalance_allocation" || strings.Contains(s.Explanation, "return assumption") {
				t.Fatalf("investing advice on a %v goal: %+v", tc.body["kind"], s)
			}
		}
	}
}

// Three iPhone types read these responses: FinancialGoal (goals),
// ScenarioGoal (scenarios) and BudgetFinancialGoalWire (budget). Each decodes
// the whole list, so one goal they cannot read empties the screen.
func TestEveryKindDecodesOnInstalledIPhones(t *testing.T) {
	for name, withPortfolio := range map[string]bool{"without a portfolio": false, "with a portfolio": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			user, token := e.user("iphone")
			e.grantPro(user)
			if withPortfolio {
				e.create(token, goalBody("Invested", e.portfolio(user, "Main"), 0, 0.02))
			}
			e.create(token, savingsBody("Japan", 5000, 0))
			e.create(token, debtBody("Card", 2400, 60, 160))

			var goals []map[string]any
			e.Do(http.MethodGet, "/v1/financial-goals", token, nil).JSON(t, &goals)
			var overview struct {
				Items []struct {
					Goal     map[string]any `json:"goal"`
					Progress map[string]any `json:"progress"`
				} `json:"items"`
			}
			e.Do(http.MethodGet, "/v1/financial-goals/overview", token, nil).JSON(t, &overview)
			if want := len(overview.Items); want < 2 || len(goals) != want {
				t.Fatalf("%d goals, %d in the overview", len(goals), want)
			}
			for _, item := range overview.Items {
				goals = append(goals, item.Goal)
				for _, key := range []string{"currentValue", "targetAmount", "percentComplete", "plannedValueToday", "projectedValueAtTarget", "driftAmount", "plannedMonthlyContribution", "observedMonthlyContribution"} {
					if _, ok := item.Progress[key].(float64); !ok {
						t.Fatalf("progress %s is %v", key, item.Progress[key])
					}
				}
				if state, _ := item.Progress["driftState"].(string); !slices.Contains([]string{"ahead", "on_track", "behind", "complete", "insufficient_data"}, state) {
					t.Fatalf("driftState %v", item.Progress["driftState"])
				}
				if _, ok := item.Progress["warnings"].([]any); !ok {
					t.Fatalf("warnings %v", item.Progress["warnings"])
				}
				if points, ok := item.Progress["trajectory"].([]any); !ok || len(points) == 0 {
					t.Fatalf("trajectory %v", item.Progress["trajectory"])
				}
			}
			for _, g := range goals {
				for _, key := range []string{"id", "portfolioListId"} {
					if v, _ := g[key].(string); uuid.Validate(v) != nil {
						t.Fatalf("%v: %s is %v", g["name"], key, g[key])
					}
				}
				for _, key := range []string{"targetAmount", "startingCapital", "monthlyContribution", "annualContributionGrowth", "inflationAssumption", "expectedAnnualReturn"} {
					if _, ok := g[key].(float64); !ok {
						t.Fatalf("%v: %s is %v", g["name"], key, g[key])
					}
				}
				for _, key := range []string{"portfolioAllocations", "expenseCategoryLinks"} {
					if _, ok := g[key].([]any); !ok {
						t.Fatalf("%v: %s is %v", g["name"], key, g[key])
					}
				}
				if g["goalType"] != "custom" || g["status"] != "active" || g["riskProfile"] == nil {
					t.Fatalf("goal %v", g)
				}
				if date, _ := g["targetDate"].(string); len(date) != 10 {
					t.Fatalf("targetDate %v", g["targetDate"])
				}
			}
		})
	}
}

// New terms hold from the current month on. The months already gone were
// charged on the old ones, so the change alone pays nothing off.
func TestNewDebtTermsKeepThePast(t *testing.T) {
	for name, tc := range map[string]struct{ rate, minimum float64 }{
		"higher minimum": {0.18, 100},
		"higher rate":    {0.24, 60},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			_, token := e.user("terms")
			goal := e.create(token, debtBody("Card", 2400, 60, 160))
			e.log(token, goal.ID, 100)
			past := `- interval '3 months' - interval '10 days'`
			e.exec(`UPDATE financial_goals SET debt_balance_at = debt_balance_at `+past+`, created_at = created_at `+past+` WHERE id = $1`, uuid.MustParse(goal.ID))
			e.exec(`UPDATE financial_goal_contributions SET occurred_at = occurred_at `+past+`, created_at = created_at `+past+` WHERE goal_id = $1`, uuid.MustParse(goal.ID))
			e.log(token, goal.ID, 50)
			balance := 2400*1.015 - 60 - 100
			for range 2 {
				balance = balance*1.015 - 60
			}
			e.expectValue(token, goal.ID, 2400-(balance-50))

			body := debtBody("Card", 2400, tc.minimum, 160)
			body["debtAnnualRate"] = tc.rate
			body["debtBalance"] = balance - 50
			e.put(token, goal.ID, body)
			e.expectValue(token, goal.ID, 2400-(balance-50))

			// The running month did not start over: 25 days later it ends,
			// on the new terms.
			e.exec(`UPDATE financial_goals SET debt_balance_at = debt_balance_at - interval '25 days' WHERE id = $1`, uuid.MustParse(goal.ID))
			e.expectValue(token, goal.ID, 2400-(balance*(1+tc.rate/12)-tc.minimum-50))
		})
	}
}
