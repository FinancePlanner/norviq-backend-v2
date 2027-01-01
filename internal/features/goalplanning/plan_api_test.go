package goalplanning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/features/goalplanning"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// setUpDay is when Sarah makes her plan: January 2027 is the open month, and
// the last twelve finished months are December 2025 to November 2026.
var setUpDay = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

const (
	planPath     = "/v1/financial-goals/plan"
	previewPath  = planPath + "/preview"
	settingsPath = planPath + "/settings"
)

// planAPI is the API for one user, at a time the test sets.
type planAPI struct {
	*env
	now    atomic.Pointer[time.Time]
	user   uuid.UUID
	token  string
	checks atomic.Int32 // achievement checks for the user
	box    outbox

	feature goalplanning.Feature
}

// newPlanAPI knows the rates of usd US dollars and a euro, or none if it is "".
func newPlanAPI(t *testing.T, usd string) *planAPI {
	t.Helper()
	return newPlanAPIWith(t, euroInDollars(usd))
}

func euroInDollars(usd string) fx.Rates {
	var rows []fx.DailyRate
	if usd != "" {
		for day := setUpDay; day.Before(setUpDay.AddDate(0, 3, 0)); day = day.AddDate(0, 0, 1) {
			rows = append(rows, fx.DailyRate{Date: day, Quote: "USD", Rate: usd})
		}
	}
	return fx.Static(rows)
}

func newPlanAPIWith(t *testing.T, rates fx.Rates) *planAPI {
	t.Helper()
	return newPlanAPIQuoting(t, stubQuotes{"VWCE": 150}, rates)
}

func newPlanAPIQuoting(t *testing.T, quotes goalplanning.Quoter, rates fx.Rates, mutate ...func(*server.Deps)) *planAPI {
	t.Helper()
	a := &planAPI{env: &env{t: t}}
	a.at(setUpDay)
	a.feature = goalplanning.Feature{
		Quotes: quotes, Rates: rates, Now: func() time.Time { return *a.now.Load() }, Mailer: &a.box,
		ScheduleAchievementCheck: func(user uuid.UUID) {
			if user == a.user {
				a.checks.Add(1)
			}
		},
	}
	a.App = testutil.NewApp(t, []server.Feature{a.feature}, mutate...)
	a.user, a.token = a.env.user("sarah")
	return a
}

func (a *planAPI) at(now time.Time) { a.now.Store(&now) }

func (a *planAPI) atDay(day string) {
	a.t.Helper()
	now, err := time.Parse(time.DateOnly, day)
	if err != nil {
		a.t.Fatal(err)
	}
	a.at(now.Add(12 * time.Hour))
}

func (a *planAPI) call(method, path string, body any) goalplanning.Plan {
	a.t.Helper()
	r := a.Do(method, path, a.token, body)
	expectStatus(a.t, r, http.StatusOK, "")
	var p goalplanning.Plan
	r.JSON(a.t, &p)
	return p
}

func (a *planAPI) plan() goalplanning.Plan {
	a.t.Helper()
	return a.call(http.MethodGet, planPath, nil)
}

func (a *planAPI) preview(body map[string]any) goalplanning.Plan {
	a.t.Helper()
	return a.call(http.MethodPost, previewPath, body)
}

// save stores settings in euros, unless they name another currency.
func (a *planAPI) save(settings map[string]any) goalplanning.Plan {
	a.t.Helper()
	return a.call(http.MethodPut, settingsPath, inEuros(settings))
}

func inEuros(settings map[string]any) map[string]any {
	body := map[string]any{"currency": "EUR"}
	maps.Copy(body, settings)
	return body
}

// asSeen is the plan as raw JSON, where null, [] and absent differ.
func (a *planAPI) asSeen() map[string]json.RawMessage {
	a.t.Helper()
	r := a.Do(http.MethodGet, planPath, a.token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	var fields map[string]json.RawMessage
	r.JSON(a.t, &fields)
	return fields
}

func (a *planAPI) budget(month string, salary float64) uuid.UUID {
	a.t.Helper()
	id := uuid.New()
	a.exec(`INSERT INTO budget_snapshots (id, user_id, month_start, net_salary, target_shares, currency_code)
		VALUES ($1, $2, $3::date, $4, '{}', 'EUR')`, id, a.user, month+"-01", salary)
	return id
}

func (a *planAPI) spent(day, pillar string, amount float64) {
	a.t.Helper()
	a.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on, split_mode, user_share_percent)
		VALUES ($1, $2, 'Expense', $3, $4, $5::date, 'personal', 100)`, uuid.New(), a.user, amount, pillar, day)
}

func (a *planAPI) logged(goalID, day string, amount float64) {
	a.t.Helper()
	expectStatus(a.t, a.Do(http.MethodPost, "/v1/financial-goals/"+goalID+"/contributions", a.token,
		map[string]any{"amount": amount, "occurredAt": day}), http.StatusOK, "")
}

// by is a goal body with a literal target date.
func by(date string, body map[string]any) map[string]any {
	body["targetDate"] = date
	return body
}

func (a *planAPI) goal(body map[string]any) string {
	a.t.Helper()
	return a.create(a.token, body).ID
}

// sarah has 514 left in an average month and wants a holiday and a kitchen.
func sarah(t *testing.T) (a *planAPI, holiday, kitchen string) {
	t.Helper()
	a = newPlanAPI(t, "")
	for i, m := range sarahsMonths {
		a.budget(m, 3260)
		a.spent(m+"-05", "fundamentals", 1746+float64(i))
		a.spent(m+"-15", "fun", 1000-float64(i))
		a.spent(m+"-20", "future_you", 300)
	}
	december := a.budget("2026-12", 3260)
	a.spent("2026-12-10", "fun", 5000)
	for pillar, amount := range map[string]float64{"fundamentals": 1746, "fun": 750} {
		a.exec(`INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, split_mode, user_share_percent)
			VALUES ($1, $2, $3, 'Item', $4, $5, 'personal', 100)`, uuid.New(), december, a.user, amount, pillar)
	}
	holiday = a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	kitchen = a.goal(by("2029-12-31", savingsBody("Kitchen", 20000, 0)))
	a.save(map[string]any{"guess": 700})
	return a, holiday, kitchen
}

// entered is a user who typed in that 1000 comes in, and what goes out.
func entered(t *testing.T, usd string, spending float64) *planAPI {
	t.Helper()
	a := newPlanAPI(t, usd)
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": spending})
	return a
}

func text[T any](v *T) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(*v)
}

func wantNumber(t *testing.T, what string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 0.005 {
		t.Errorf("%s = %s, want %v", what, text(got), want)
	}
}

func wantText[T any](t *testing.T, what string, got *T, want string) {
	t.Helper()
	if text(got) != want {
		t.Errorf("%s = %s, want %s", what, text(got), want)
	}
}

func wantList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// goalsNamed checks which goals the plan has, in order, and returns them.
func goalsNamed(t *testing.T, p goalplanning.Plan, names ...string) []goalplanning.PlanGoal {
	t.Helper()
	got := []string{}
	for i := range p.Goals {
		got = append(got, p.Goals[i].Name)
	}
	if !slices.Equal(got, names) {
		t.Fatalf("goals %v, want %v", got, names)
	}
	return p.Goals
}

func TestPlanSarah(t *testing.T) {
	a, _, _ := sarah(t)
	p := a.plan()
	if p.Currency != "EUR" || p.Approximate || !p.IsSetUp || p.FundingOrder != "nearest_first" ||
		p.OpenMonth != "2027-01" || p.OpenUntil != "2027-02-07" || p.FirstPaymentMonth != "2027-01" ||
		p.CalculatedAt != "2026-12-30T12:00:00Z" {
		t.Errorf("plan %+v", p)
	}
	wantList(t, "needs", p.Needs)
	real := p.RealNumber
	wantNumber(t, "real number", real.Amount, 514)
	wantNumber(t, "income", real.MonthlyIncome, 3260)
	wantText(t, "income source", real.IncomeSource, "budget")
	wantNumber(t, "spending", real.MonthlySpending, 2746)
	wantText(t, "spending source", real.SpendingSource, "recorded")
	wantNumber(t, "Future You", real.FutureYou, 300)
	wantNumber(t, "guess", real.Guess, 700)
	wantNumber(t, "guess difference", real.GuessDifference, -186)
	wantText(t, "income confirmed at", real.IncomeConfirmedAt, "null")
	if !real.AskIncomeAgain || len(real.MonthsUsed) != 12 || real.MonthsUsed[0] != "2025-12" || real.MonthsUsed[11] != "2026-11" {
		t.Errorf("real number %+v", real)
	}
	wantNumber(t, "available", p.Available, 514)
	wantNumber(t, "need", p.Need, 694.44)
	wantNumber(t, "difference", p.Difference, -180.44)
	wantText(t, "coverage", p.CoveragePercent, "74")
	wantNumber(t, "extra to cover", p.ExtraToCover, 181)

	goals := goalsNamed(t, p, "Japan", "Kitchen")
	japan, kitchen := goals[0], goals[1]
	wantNumber(t, "Japan's need", &japan.MonthlyNeed, 416.67)
	wantNumber(t, "Japan this month", japan.ThisMonth, 514)
	wantText(t, "Japan's finish", japan.FinishMonth, "2027-10")
	wantText(t, "Japan late", japan.Late, "false")
	wantText(t, "Japan's place", japan.SuggestedPlace, "savings")
	if japan.MonthsLeft != 12 || japan.TargetMonth != "2027-12" || japan.DatePassed || japan.Complete || japan.IsEstimate || japan.Debt != nil {
		t.Errorf("Japan %+v", japan)
	}
	wantNumber(t, "the kitchen's need", &kitchen.MonthlyNeed, 555.56)
	wantNumber(t, "the kitchen this month", kitchen.ThisMonth, 0)
	wantText(t, "the kitchen's finish", kitchen.FinishMonth, "2031-01")
	wantText(t, "the kitchen late", kitchen.Late, "true")
	wantNumber(t, "the kitchen's highest price", kitchen.HighestPrice, 13500)
	wantText(t, "the kitchen's earliest month", kitchen.EarliestMonth, "2031-01")

	if m := p.TypicalMonth; m == nil {
		t.Error("no typical month")
	} else {
		wantNumber(t, "left in a typical month", &m.Left, 764)
		wantNumber(t, "gap", &m.Gap, 250)
		wantNumber(t, "not found", &m.NotFound, 250)
	}
}

// fingerprints is a checksum of the rows of every table.
func (a *planAPI) fingerprints() map[string]string {
	a.t.Helper()
	ctx := context.Background()
	rows, err := a.Deps.DB.Query(ctx, `SELECT format('%I', table_name) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		a.t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			a.t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		a.t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range tables {
		var sum string
		if err := a.Deps.DB.QueryRow(ctx, `SELECT count(*) || ' ' || COALESCE(md5(string_agg(r::text, '|' ORDER BY r::text)), '') FROM `+name+` r`).Scan(&sum); err != nil {
			a.t.Fatalf("%s: %v", name, err)
		}
		out[name] = sum
	}
	return out
}

func (a *planAPI) expectNothingWritten(before map[string]string) {
	a.t.Helper()
	after := a.fingerprints()
	if len(after) < 50 {
		a.t.Fatalf("only %d tables", len(after))
	}
	for name, sum := range after {
		if before[name] != sum {
			a.t.Errorf("%s changed", name)
		}
	}
}

func TestPlanPreview(t *testing.T) {
	a, holiday, kitchen := sarah(t)
	before := a.fingerprints()
	saved := a.Do(http.MethodGet, planPath, a.token, nil)

	p := a.preview(map[string]any{"settings": map[string]any{"extraPerMonth": 201}})
	wantNumber(t, "extra", &p.ExtraPerMonth, 201)
	wantNumber(t, "available with extra", p.Available, 715)
	wantNumber(t, "difference with extra", p.Difference, 20.56)
	wantText(t, "coverage with extra", p.CoveragePercent, "100")
	wantNumber(t, "extra to cover with extra", p.ExtraToCover, 0)
	wantNumber(t, "the guess stays", p.RealNumber.Guess, 700)
	wantNumber(t, "extra is not part of the real number", p.RealNumber.Amount, 514)

	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": kitchen, "targetAmount": 10000}}})
	wantNumber(t, "need of a smaller kitchen", p.Need, 416.67)
	wantText(t, "coverage of a smaller kitchen", p.CoveragePercent, "100")

	p = a.preview(map[string]any{"settings": map[string]any{"fundingOrder": "side_by_side"}})
	wantNumber(t, "need side by side", p.Need, 972.22)
	wantText(t, "coverage side by side", p.CoveragePercent, "52")
	goals := goalsNamed(t, p, "Japan", "Kitchen")
	wantText(t, "Japan side by side", goals[0].FinishMonth, "2028-11")
	wantText(t, "the kitchen side by side", goals[1].FinishMonth, "2031-01")

	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": strings.ToLower(kitchen), "status": "paused"}}})
	goalsNamed(t, p, "Japan")
	wantNumber(t, "need with the kitchen parked", p.Need, 416.67)
	want := goalplanning.ParkedGoal{ID: kitchen, Name: "Kitchen", Kind: "savings", Currency: "EUR", TargetAmount: 20000, TargetMonth: "2029-12"}
	if len(p.Parked) != 1 || p.Parked[0] != want {
		t.Errorf("parked %+v, want %+v", p.Parked, want)
	}

	// A later date moves the holiday behind the kitchen.
	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": holiday, "targetDate": "2030-06-15"}}})
	goals = goalsNamed(t, p, "Kitchen", "Japan")
	if goals[1].TargetMonth != "2030-06" || goals[1].MonthsLeft != 42 {
		t.Errorf("Japan with a later date %+v", goals[1])
	}

	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": holiday, "status": "completed"}, map[string]any{"id": kitchen, "status": "archived"}}})
	goalsNamed(t, p)
	if len(p.Parked) != 0 || !slices.Equal(p.Needs, []string{"goals"}) || p.Need != nil || p.CoveragePercent != nil {
		t.Errorf("plan without goals %+v", p)
	}

	if r := a.Do(http.MethodPost, previewPath, a.token, map[string]any{}); !bytes.Equal(r.Body, saved.Body) {
		t.Errorf("a preview without changes = %s, want %s", r.Body, saved.Body)
	}
	a.expectNothingWritten(before)
}

func TestPlanPreviewIgnoresTheGoalLimit(t *testing.T) {
	a, _, _ := sarah(t)
	body := by("2028-12-31", savingsBody("Car", 6000, 0))
	body["status"] = "paused"
	car := a.goal(body)
	p := a.preview(map[string]any{"goals": []any{map[string]any{"id": car, "status": "active"}}})
	goalsNamed(t, p, "Japan", "Car", "Kitchen")
}

func TestPlanPreviewRefuses(t *testing.T) {
	a, holiday, _ := sarah(t)
	a.grantPro(a.user)
	card := a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	stranger, strangerToken := a.env.user("stranger")
	if stranger == a.user {
		t.Fatal("same user")
	}
	theirs := a.create(strangerToken, by("2027-12-31", savingsBody("Theirs", 100, 0))).ID
	for name, tc := range map[string]struct {
		change map[string]any
		status int
	}{
		"unknown goal":      {map[string]any{"id": uuid.NewString()}, 404},
		"not an ID":         {map[string]any{"id": "kitchen"}, 404},
		"another user's":    {map[string]any{"id": theirs, "targetAmount": 5}, 404},
		"a debt's amount":   {map[string]any{"id": card, "targetAmount": 100}, 422},
		"a past date":       {map[string]any{"id": holiday, "targetDate": "2026-12-29"}, 422},
		"not a date":        {map[string]any{"id": holiday, "targetDate": "soon"}, 422},
		"an amount of 0":    {map[string]any{"id": holiday, "targetAmount": 0}, 422},
		"a negative amount": {map[string]any{"id": holiday, "targetAmount": -5}, 422},
		"too much":          {map[string]any{"id": holiday, "targetAmount": 1.1e12}, 422},
		"unknown status":    {map[string]any{"id": holiday, "status": "gone"}, 400},
	} {
		r := a.Do(http.MethodPost, previewPath, a.token, map[string]any{"goals": []any{tc.change}})
		if r.Status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, r.Status, r.Body, tc.status)
		}
	}
	expectStatus(t, a.Do(http.MethodPost, previewPath, a.token, map[string]any{"settings": map[string]any{"guess": -1}}), 422, "")
	a.preview(map[string]any{"goals": []any{map[string]any{"id": card, "targetDate": "2028-12-31"}}})
}

func TestPlanWithDebt(t *testing.T) {
	a, _, _ := sarah(t)
	a.grantPro(a.user)
	a.at(setUpDay.Add(time.Minute)) // Japan has the same date and is older
	card := a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	p := a.plan()
	wantNumber(t, "need", p.Need, 747.79)
	wantText(t, "coverage", p.CoveragePercent, "68")
	g := goalsNamed(t, p, "Japan", "Card", "Kitchen")[1]
	if g.Debt == nil {
		t.Fatal("no debt")
	}
	wantNumber(t, "balance", &g.Debt.Balance, 2400)
	wantNumber(t, "minimum", &g.Debt.MinimumPayment, 60)
	wantNumber(t, "payment", &g.Debt.Payment, 220.03)
	wantNumber(t, "new money", &g.Debt.NewMoney, 160.03)
	wantNumber(t, "monthly need", &g.MonthlyNeed, 160.03)
	wantNumber(t, "interest", &g.Debt.Interest, 240.38)
	wantText(t, "months on the minimum", g.Debt.MonthsOnMinimum, "62")
	if i := g.Debt.InterestOnMinimum; i == nil || math.Abs(*i-1290) > 5 {
		t.Errorf("interest on the minimum = %s, want about 1290", text(i))
	}
	if g.Debt.NeverClearsOnMinimum || g.SuggestedPlace != nil || g.HighestPrice != nil || g.SavedAtMonthStart != 0 {
		t.Errorf("card %+v", g)
	}
	wantText(t, "finish", g.FinishMonth, "2027-12")

	// The interest of the first month is 36.
	body := by("2027-12-31", debtBody("Card", 2400, 30, 160))
	a.put(a.token, card, body)
	g = goalsNamed(t, a.plan(), "Japan", "Card", "Kitchen")[1]
	wantText(t, "months on a minimum of 30", g.Debt.MonthsOnMinimum, "null")
	wantText(t, "interest on a minimum of 30", g.Debt.InterestOnMinimum, "null")
	wantNumber(t, "payment above a minimum of 30", &g.Debt.Payment, 220.03)
	if !g.Debt.NeverClearsOnMinimum {
		t.Error("a minimum below the interest never clears the debt")
	}

	// Conditional fields are absent, unknown numbers are null.
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(a.asSeen()["goals"], &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw[0]["debt"]; ok {
		t.Error("a savings goal has a debt")
	}
	if _, ok := raw[1]["suggestedPlace"]; ok {
		t.Error("a debt has a suggested place")
	}
	for i, goal := range raw {
		if string(goal["unpricedSymbols"]) != "[]" {
			t.Errorf("goal %d: unpriced symbols %q, want []", i, goal["unpricedSymbols"])
		}
	}
	if string(raw[1]["highestPrice"]) != "null" {
		t.Errorf("a debt's highest price is %q, want null", raw[1]["highestPrice"])
	}
}

// A minimum above the level payment clears the debt before its date.
func TestPlanDebtWithAHighMinimum(t *testing.T) {
	a := entered(t, "", 500)
	a.goal(by("2027-12-31", debtBody("Card", 2400, 500, 0)))
	g := goalsNamed(t, a.plan(), "Card")[0]
	wantNumber(t, "new money", &g.Debt.NewMoney, 0)
	wantNumber(t, "payment", &g.Debt.Payment, 500)
	wantText(t, "months on the minimum", g.Debt.MonthsOnMinimum, "6")
	wantNumber(t, "both ways cost the same interest", g.Debt.InterestOnMinimum, g.Debt.Interest)
	wantText(t, "finish", g.FinishMonth, "2027-06")
}

// A debt that is cleared costs nothing any more, not even its minimum. Less
// than half a cent counts as cleared.
func TestPlanDebtThatIsCleared(t *testing.T) {
	a := entered(t, "", 500)
	balances := map[string]float64{"Cleared": 0, "Nearly": 0.004}
	for _, name := range []string{"Cleared", "Nearly"} {
		body := by("2027-12-31", debtBody(name, 2400, 60, 0))
		id := a.goal(body)
		body["debtBalance"] = balances[name]
		a.put(a.token, id, body)
	}
	p := a.plan()
	if len(p.Goals) != 2 {
		t.Fatalf("goals %+v", p.Goals)
	}
	for _, g := range p.Goals {
		if !g.Complete || g.Debt == nil || g.Debt.Balance != balances[g.Name] {
			t.Fatalf("%s: %+v, debt %+v", g.Name, g, g.Debt)
		}
		wantNumber(t, g.Name+": minimum", &g.Debt.MinimumPayment, 60)
		wantNumber(t, g.Name+": payment", &g.Debt.Payment, 0)
		wantNumber(t, g.Name+": new money", &g.Debt.NewMoney, 0)
		wantNumber(t, g.Name+": interest", &g.Debt.Interest, 0)
		wantText(t, g.Name+": months on the minimum", g.Debt.MonthsOnMinimum, "0")
		wantText(t, g.Name+": interest on the minimum", g.Debt.InterestOnMinimum, "0")
		if g.Debt.NeverClearsOnMinimum {
			t.Errorf("%s: never clears", g.Name)
		}
	}
}

func TestPlanBeforeSetUp(t *testing.T) {
	a := newPlanAPI(t, "")
	before := a.fingerprints()
	r := a.Do(http.MethodGet, planPath, a.token, nil)
	expectStatus(t, r, http.StatusOK, "")
	want := `{"currency":"EUR","approximate":false,"missingCurrencies":[],"calculatedAt":"2026-12-30T12:00:00Z",` +
		`"isSetUp":false,"needs":["income","spending","goals"],"openMonth":"2027-01","openUntil":"2027-02-07",` +
		`"firstPaymentMonth":"2027-01","fundingOrder":"nearest_first","realNumber":{"amount":null,"monthlyIncome":null,` +
		`"incomeSource":null,"incomeConfirmedAt":null,"askIncomeAgain":true,"monthlySpending":null,"spendingSource":null,` +
		`"futureYou":null,"yearlyCostsNotInSpending":null,"guess":null,"guessDifference":null,"monthsUsed":[],` +
		`"monthsWithoutSpending":["2025-12","2026-01","2026-02","2026-03","2026-04","2026-05","2026-06","2026-07","2026-08","2026-09","2026-10","2026-11"],` +
		`"monthsWithoutRate":[],"monthsWithAmountTooLarge":[],"monthsWithGuessedCurrency":[]},"extraPerMonth":0,"available":null,"need":null,` +
		`"difference":null,"coveragePercent":null,"extraToCover":null,"goals":[],"parked":[],"leftOut":[],` +
		`"typicalMonth":null,"yearlyCosts":[]}`
	var got, wanted map[string]any
	r.JSON(t, &got)
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(wanted) {
		t.Errorf("plan  %s\nwant %s", r.Body, want)
	}
	a.expectNothingWritten(before)
}

// What the records would say stays unknown until a month of them is used, also
// when the user's own figures make the real number known.
func TestPlanWithoutAUsedMonth(t *testing.T) {
	a := entered(t, "", 500)
	a.cost(costBody("Holiday", 600, "EUR", 8))
	real := a.plan().RealNumber
	wantNumber(t, "real number", real.Amount, 500)
	wantText(t, "Future You", real.FutureYou, "null")
	wantText(t, "yearly costs not in the spending", real.YearlyCostsNotInSpending, "null")

	a.spent("2026-11-10", "fun", 100)
	real = a.plan().RealNumber
	wantText(t, "Future You with a month", real.FutureYou, "0")
	wantText(t, "yearly costs not in the entered spending", real.YearlyCostsNotInSpending, "0")
}

// Without income or spending the goals still say what they need.
func TestPlanWithUnknownMoney(t *testing.T) {
	a := newPlanAPI(t, "")
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	p := a.plan()
	wantList(t, "needs", p.Needs, "income", "spending")
	wantNumber(t, "need", p.Need, 416.67)
	if p.Available != nil || p.Difference != nil || p.CoveragePercent != nil || p.ExtraToCover != nil {
		t.Errorf("plan %+v", p)
	}
	g := goalsNamed(t, p, "Japan")[0]
	wantNumber(t, "monthly need", &g.MonthlyNeed, 416.67)
	if g.ThisMonth != nil || g.FinishMonth != nil || g.Late != nil || g.HighestPrice != nil || g.EarliestMonth != nil {
		t.Errorf("goal %+v", g)
	}
	// Extra money alone does not make the real number known.
	p = a.save(map[string]any{"monthlyIncome": 3000, "extraPerMonth": 100})
	wantList(t, "needs with an income", p.Needs, "spending")
	wantText(t, "available with an income", p.Available, "null")
}

func TestPlanLeavesOutAGoalWithoutARate(t *testing.T) {
	a := entered(t, "", 500)
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	body := by("2027-06-30", savingsBody("New York", 3000, 0))
	body["baseCurrency"] = "USD"
	newYork := a.goal(body)
	p := a.plan()
	goalsNamed(t, p, "Japan")
	wantNumber(t, "need", p.Need, 416.67)
	wantList(t, "missing currencies", p.MissingCurrencies, "USD")
	want := goalplanning.LeftOutGoal{ID: newYork, Name: "New York", Reason: "no_exchange_rate"}
	if len(p.LeftOut) != 1 || p.LeftOut[0] != want || p.Approximate {
		t.Errorf("left out %+v, approximate %v", p.LeftOut, p.Approximate)
	}

	// With no other goal there is no need to show, but the user has goals.
	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": goalIDNamed(t, p, "Japan"), "status": "paused"}}})
	wantList(t, "needs", p.Needs)
	if p.Need != nil || p.CoveragePercent != nil {
		t.Errorf("need %s, coverage %s, want null", text(p.Need), text(p.CoveragePercent))
	}

	// A parked goal is not in the sums, so its currency is not missed.
	p = a.preview(map[string]any{"goals": []any{map[string]any{"id": newYork, "status": "paused"}}})
	wantList(t, "missing currencies", p.MissingCurrencies)
}

// Rows from before amounts had a limit, or written by something else than the
// API. 1.7e308 becomes infinite as soon as it is converted or added up.
func TestPlanLeavesOutGoalsWithAnAmountTooLarge(t *testing.T) {
	const card, japan, world = "Card", "Japan", "World"
	for _, tc := range []struct{ name, goal, sql string }{
		{"target", japan, `UPDATE financial_goals SET target_amount = 1.7e308 WHERE id = $1`},
		{"target just above the limit", japan, `UPDATE financial_goals SET target_amount = 1000000000001 WHERE id = $1`},
		{"target that is no number", japan, `UPDATE financial_goals SET target_amount = 'NaN' WHERE id = $1`},
		{"infinite target", japan, `UPDATE financial_goals SET target_amount = 'Infinity' WHERE id = $1`},
		{"starting capital", japan, `UPDATE financial_goals SET starting_capital = 1.7e308 WHERE id = $1`},
		{"contribution of last month", japan, `UPDATE financial_goal_contributions SET amount = 1.7e308, occurred_at = '2026-12-30' WHERE goal_id = $1`},
		{"contribution of the open month", japan, `UPDATE financial_goal_contributions SET amount = 1.7e308 WHERE goal_id = $1`},
		{"debt's first balance", card, `UPDATE financial_goals SET target_amount = 1.7e308 WHERE id = $1`},
		{"debt's balance", card, `UPDATE financial_goals SET debt_balance = 1.7e308 WHERE id = $1`},
		{"debt's minimum", card, `UPDATE financial_goals SET debt_minimum_payment = 1.7e308 WHERE id = $1`},
		{"invested target", world, `UPDATE financial_goals SET target_amount = 1.7e308 WHERE id = $1`},
		{"shares", world, `UPDATE stocks SET shares = 1.7e308 WHERE portfolio_list_id = (SELECT portfolio_list_id FROM financial_goals WHERE id = $1)`},
		{"starting capital without holdings", world, `WITH gone AS (DELETE FROM stocks) UPDATE financial_goals SET starting_capital = 1.7e308 WHERE id = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := entered(t, "1.25", 500)
			a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
			list := a.list("World", "EUR")
			a.holding(list, "VWCE", "EUR")
			a.env.grantPro(a.user)
			ids := map[string]string{
				japan: a.goal(by("2027-12-31", savingsBody(japan, 5000, 0))),
				card:  a.goal(by("2028-02-29", debtBody(card, 2400, 60, 160))),
				world: a.invested(world, 100, list),
			}
			a.atDay("2027-01-08")
			for _, id := range ids {
				a.logged(id, "2027-01-08", 10)
			}
			before := a.plan()
			if len(before.Goals) != 3 || before.Currency != "USD" {
				t.Fatalf("before: %d goals in %s", len(before.Goals), before.Currency)
			}

			a.exec(tc.sql, ids[tc.goal])
			p := a.plan()
			if len(p.LeftOut) != 1 || p.LeftOut[0].Name != tc.goal || p.LeftOut[0].Reason != "amount_too_large" {
				t.Fatalf("left out %+v, want %s", p.LeftOut, tc.goal)
			}
			if len(p.Goals) != 2 || p.Need == nil {
				t.Errorf("%d goals, need %s", len(p.Goals), text(p.Need))
			}
			wantList(t, "missing currencies", p.MissingCurrencies)

			// Paused, it is only listed.
			if tc.name == "target" {
				a.exec(`UPDATE financial_goals SET status = 'paused' WHERE id = $1`, ids[tc.goal])
				if p := a.plan(); len(p.Parked) != 1 || p.Parked[0].TargetAmount != 1.7e308 {
					t.Errorf("parked %+v", p.Parked)
				}
			}
		})
	}
}

func TestPlanCountsAmountsAtTheLimit(t *testing.T) {
	a := entered(t, "1.25", 500)
	a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
	a.goal(by("2027-12-31", savingsBody("Japan", 1e12, 1e12-1200)))
	a.goal(by("2028-02-29", debtBody("Card", 1e12, 1e12, 160)))
	p := a.plan()
	goals := goalsNamed(t, p, "Japan", "Card")
	wantNumber(t, "need", &goals[0].MonthlyNeed, 125)
	wantNumber(t, "need of the debt", &goals[1].MonthlyNeed, 0)
	if len(p.LeftOut) != 0 {
		t.Errorf("left out %+v", p.LeftOut)
	}
}

// sarahsMonths are the finished months sarah has records of.
var sarahsMonths = []string{
	"2025-12", "2026-01", "2026-02", "2026-03", "2026-04", "2026-05",
	"2026-06", "2026-07", "2026-08", "2026-09", "2026-10", "2026-11",
}

// expenseOf stores expenses in month, half of them another person's.
func (a *planAPI) expenseOf(month string, amounts ...string) {
	a.t.Helper()
	for _, amount := range amounts {
		a.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on, split_mode, user_share_percent)
			VALUES (gen_random_uuid(), $1, 'Expense', $2::text::float8, 'fun', $3::date, 'shared', 50)`, a.user, amount, month+"-10")
	}
}

func (a *planAPI) salaryOf(month, salary string) {
	a.t.Helper()
	a.exec(`UPDATE budget_snapshots SET net_salary = $2::text::float8 WHERE user_id = $1 AND month_start = $3::date`, a.user, salary, month+"-01")
}

// A month with an amount the plan cannot calculate with is named and left out.
// The other months count as always.
func TestPlanWithRecordsTooLarge(t *testing.T) {
	const bad = "2026-11"
	eleven := sarahsMonths[:11]
	for _, tc := range []struct {
		name  string
		store func(a *planAPI)
	}{
		{"expenses", func(a *planAPI) { a.expenseOf(bad, "1.7e308", "1.7e308", "1.7e308") }},
		{"expense just above the limit", func(a *planAPI) { a.expenseOf(bad, "2000000000002") }},
		{"expenses that are no number", func(a *planAPI) { a.expenseOf(bad, "NaN") }},
		{"negative expenses", func(a *planAPI) { a.expenseOf(bad, "-1.7e308", "-1.7e308", "-1.7e308") }},
		{"expenses that cancel out", func(a *planAPI) { a.expenseOf(bad, "1.7e308", "-1.7e308") }},
		{"salary", func(a *planAPI) { a.salaryOf(bad, "1.7e308") }},
		{"salary that is no number", func(a *planAPI) { a.salaryOf(bad, "NaN") }},
		{"salary of a month without expenses", func(a *planAPI) {
			a.salaryOf(bad, "1.7e308")
			a.exec(`DELETE FROM expenses WHERE user_id = $1 AND occurred_on BETWEEN '2026-11-01' AND '2026-11-30'`, a.user)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _ := sarah(t)
			tc.store(a)
			// November's is not in the spending that counts, May's is.
			a.cost(costBody("Car", 120, "EUR", 11))
			a.cost(costBody("Holiday", 240, "EUR", 5))
			p := a.plan()
			r := p.RealNumber
			wantNumber(t, "real number", r.Amount, 504)
			wantNumber(t, "spending", r.MonthlySpending, 2746)
			wantNumber(t, "future you", r.FutureYou, 300)
			wantNumber(t, "yearly costs not in spending", r.YearlyCostsNotInSpending, 10)
			wantList(t, "needs", p.Needs)
			wantList(t, "months with an amount too large", r.MonthsWithAmountTooLarge, bad)
			wantList(t, "months used", r.MonthsUsed, eleven...)
			wantList(t, "months without spending", r.MonthsWithoutSpending)
			wantList(t, "months without a rate", r.MonthsWithoutRate)
			wantList(t, "months with a guessed currency", r.MonthsWithGuessedCurrency)
			if p.TypicalMonth == nil {
				t.Error("no typical month, though December's budget is fine")
			}

			p = a.save(map[string]any{"monthlyIncome": 3000})
			r = p.RealNumber
			wantNumber(t, "real number with an income", r.Amount, 244)
			wantNumber(t, "future you with an income", r.FutureYou, 300)
			wantList(t, "months with an amount too large, with an income", r.MonthsWithAmountTooLarge, bad)
			wantList(t, "months used with an income", r.MonthsUsed, eleven...)
		})
	}

	t.Run("salary of every month", func(t *testing.T) {
		a, _, _ := sarah(t)
		a.exec(`UPDATE budget_snapshots SET net_salary = 1.7e308 WHERE user_id = $1`, a.user)
		// December is not finished. Its salary would count for lack of others.
		all := append(slices.Clone(sarahsMonths), "2026-12")
		p := a.plan()
		wantText(t, "real number", p.RealNumber.Amount, "null")
		wantText(t, "available", p.Available, "null")
		wantList(t, "needs", p.Needs, "income", "spending")
		wantList(t, "months used", p.RealNumber.MonthsUsed)
		wantList(t, "months without spending", p.RealNumber.MonthsWithoutSpending)
		wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge, all...)
		wantNumber(t, "need", p.Need, 694.44)

		p = a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2400})
		wantNumber(t, "real number", p.RealNumber.Amount, 600)
		wantText(t, "coverage", p.CoveragePercent, "86")
		// December's budget would be the typical month.
		wantList(t, "months with an amount too large, all entered", p.RealNumber.MonthsWithAmountTooLarge, all...)
		if p.TypicalMonth != nil {
			t.Errorf("typical month %+v", p.TypicalMonth)
		}
	})

	t.Run("expenses of every month", func(t *testing.T) {
		a, _, _ := sarah(t)
		for _, m := range sarahsMonths {
			a.expenseOf(m, "1.7e308")
		}
		p := a.plan()
		wantNumber(t, "income, December's", p.RealNumber.MonthlyIncome, 3260)
		wantList(t, "needs", p.Needs, "spending")
		wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge, sarahsMonths...)
	})
}

// Without a salary in the months used, the newest one that can be used counts.
func TestPlanSkipsALatestSalaryTooLarge(t *testing.T) {
	for _, salary := range []string{"1.7e308", "NaN"} {
		a := newPlanAPI(t, "")
		a.budget("2025-08", 2500)
		a.budget("2025-09", 3000)
		a.budget("2025-10", 0)
		a.budget("2026-11", 0)
		a.budget("2026-12", 0)
		a.budget("2027-01", 0) // still to come
		for _, m := range []string{"2025-08", "2025-10", "2026-12", "2027-01"} {
			a.salaryOf(m, salary)
		}
		a.spent("2026-11-10", "fun", 400)
		p := a.plan()
		wantNumber(t, "income", p.RealNumber.MonthlyIncome, 3000)
		wantNumber(t, "real number", p.RealNumber.Amount, 2600)
		wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge, "2025-10", "2026-12")

		// With an income of the user's own no older salary is looked at.
		p = a.save(map[string]any{"monthlyIncome": 1000})
		wantNumber(t, "real number with an income", p.RealNumber.Amount, 600)
		wantList(t, "months with an amount too large, with an income", p.RealNumber.MonthsWithAmountTooLarge)
	}
}

// What a budget plans does not change the real number, only the typical month.
func TestPlanWithAPlannedAmountTooLarge(t *testing.T) {
	const items = `INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, split_mode, user_share_percent)
		SELECT gen_random_uuid(), id, user_id, 'Item', 1.7e308, 'fun', 'personal', 100 FROM budget_snapshots, generate_series(1, 2)
		WHERE user_id = $1 AND month_start = $2::date`
	a, _, _ := sarah(t)
	a.exec(items, a.user, "2026-12-01")
	p := a.plan()
	wantNumber(t, "real number", p.RealNumber.Amount, 514)
	wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge, "2026-12")
	if p.TypicalMonth != nil {
		t.Errorf("typical month %+v", p.TypicalMonth)
	}

	// The expenses and the salary of such a month still count.
	a, _, _ = sarah(t)
	a.exec(`DELETE FROM budget_snapshots WHERE user_id = $1 AND month_start = '2026-12-01'`, a.user)
	a.exec(items, a.user, "2026-11-01")
	p = a.plan()
	wantNumber(t, "real number", p.RealNumber.Amount, 514)
	wantList(t, "months used", p.RealNumber.MonthsUsed, sarahsMonths...)
	wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge, "2026-11")
	if p.TypicalMonth != nil {
		t.Errorf("typical month %+v", p.TypicalMonth)
	}
}

// Only SQL can store a yearly cost that large. It is listed and not counted.
func TestPlanWithAYearlyCostTooLarge(t *testing.T) {
	a, _, _ := sarah(t)
	a.cost(costBody("Holiday", 240, "EUR", 5))
	a.exec(`INSERT INTO yearly_costs (id, user_id, name, amount, currency, month) VALUES (gen_random_uuid(), $1, 'Cost', 1.7e308, 'EUR', 6)`, a.user)
	p := a.plan()
	wantNumber(t, "real number", p.RealNumber.Amount, 514)
	wantList(t, "months used", p.RealNumber.MonthsUsed, sarahsMonths...)
	wantList(t, "months with an amount too large", p.RealNumber.MonthsWithAmountTooLarge)
	if len(p.YearlyCosts) != 2 || p.TypicalMonth == nil || p.TypicalMonth.YearlyCosts != 20 {
		t.Errorf("yearly costs %+v, typical month %+v", p.YearlyCosts, p.TypicalMonth)
	}
}

// A stored setting that large counts as not set, and a save repairs it.
func TestPlanWithSettingsTooLarge(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
	settings := map[string]any{"currency": "USD", "monthlyIncome": 1000, "monthlySpending": 500, "guess": 400, "extraPerMonth": 100}
	a.save(settings)
	a.exec(`UPDATE money_plan_settings SET currency = 'EUR', income_monthly = 1.7e308, spending_monthly = 1.7e308,
		guess_monthly = 1.7e308, extra_monthly = 1.7e308`)
	p := a.plan()
	wantText(t, "income", p.RealNumber.MonthlyIncome, "null")
	wantText(t, "income confirmed at", p.RealNumber.IncomeConfirmedAt, "null")
	wantText(t, "spending", p.RealNumber.MonthlySpending, "null")
	wantText(t, "guess", p.RealNumber.Guess, "null")
	wantNumber(t, "extra", &p.ExtraPerMonth, 0)
	p = a.save(settings)
	wantNumber(t, "available", p.Available, 600)
	wantText(t, "income confirmed at", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
}

func goalIDNamed(t *testing.T, p goalplanning.Plan, name string) string {
	t.Helper()
	for i := range p.Goals {
		if p.Goals[i].Name == name {
			return p.Goals[i].ID
		}
	}
	t.Fatalf("no goal %s", name)
	return ""
}

func TestPlanGoalInAnotherCurrency(t *testing.T) {
	a := entered(t, "1.13", 500)
	body := by("2027-12-31", savingsBody("New York", 11300, 1130))
	body["baseCurrency"] = "USD"
	id := a.goal(body)
	a.atDay("2027-01-10")
	a.logged(id, "2027-01-10", 113)
	p := a.plan()
	g := goalsNamed(t, p, "New York")[0]
	if !p.Approximate || len(p.MissingCurrencies) != 0 || g.Currency != "USD" || g.TargetAmount != 11300 {
		t.Errorf("approximate %v, missing %v, goal %+v", p.Approximate, p.MissingCurrencies, g)
	}
	wantNumber(t, "target in euros", &g.TargetAmountInPlanCurrency, 10000)
	wantNumber(t, "saved", &g.SavedAtMonthStart, 1000)
	wantNumber(t, "logged", &g.LoggedThisMonth, 100)
	wantNumber(t, "need", &g.MonthlyNeed, 750)
	// 12 payments of 500 and the 1000 saved are 7910 dollars.
	if g.HighestPrice == nil || *g.HighestPrice != 7900 {
		t.Errorf("highest price %s, want exactly 7900", text(g.HighestPrice))
	}
}

// The salaries of the budgets do not matter to a user who entered an income.
func TestPlanEnteredIncomeNeedsNoSalary(t *testing.T) {
	a := newPlanAPI(t, "")
	a.budget("2026-11", 0)
	a.spent("2026-11-10", "fun", 400)
	a.exec(`UPDATE budget_snapshots SET currency_code = 'USD' WHERE id = $1`, a.budget("2026-12", 4000))
	wantList(t, "missing currencies", a.plan().MissingCurrencies, "USD")
	p := a.save(map[string]any{"monthlyIncome": 1000})
	wantList(t, "missing currencies with an income", p.MissingCurrencies)
	wantNumber(t, "real number", p.RealNumber.Amount, 600)
}

func TestPlanInvestGoalIsAnEstimate(t *testing.T) {
	a := entered(t, "", 500)
	portfolio := a.list("World", "EUR")
	a.holding(portfolio, "VWCE", "")
	a.goal(by("2036-12-31", goalBody("Retirement", portfolio, 0.03, 0.02)))
	g := goalsNamed(t, a.plan(), "Retirement")[0]
	wantNumber(t, "value", &g.SavedAtMonthStart, 1500)
	wantText(t, "place", g.SuggestedPlace, "invested")
	if !g.IsEstimate || g.MonthsLeft != 120 || g.Kind != "invest" {
		t.Errorf("goal %+v", g)
	}
	// Ten years at 6%, for 50000 of today's money at 2% inflation.
	grown := math.Pow(1.06, 10)
	need := (50000*math.Pow(1.02, 10) - 1500*grown) / ((grown - 1) / (math.Pow(1.06, 1.0/12) - 1))
	wantNumber(t, "need", &g.MonthlyNeed, need)
}

// list is a portfolio in a currency of its own.
func (a *planAPI) list(name, base string) uuid.UUID {
	a.t.Helper()
	id := a.portfolio(a.user, name)
	a.exec(`UPDATE portfolio_lists SET base_currency = $2 WHERE id = $1`, id, base)
	return id
}

// holding is ten shares bought at 100. currency may be "" for a holding that
// has none stored.
func (a *planAPI) holding(list uuid.UUID, symbol, currency string) {
	a.t.Helper()
	a.exec(`INSERT INTO stocks (id, user_id, portfolio_list_id, symbol, shares, buy_price, buy_date, category, currency, created_at)
		VALUES ($1, $2, $3, $4, 10, 100, '2026-01-01', 'etf', NULLIF($5, ''), '2026-01-01')`, uuid.New(), a.user, list, symbol, currency)
}

func (a *planAPI) closed(symbol, day string, price float64, currency string) {
	a.t.Helper()
	a.exec(`INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ($1, $2::date, $3, $3, $3, $3, $3, $4, 'test')`, symbol, day, price, currency)
}

// invested is a goal in euros with share percent of each list.
func (a *planAPI) invested(name string, share float64, lists ...uuid.UUID) string {
	a.t.Helper()
	body := by("2036-12-31", goalBody(name, uuid.Nil, 0, 0))
	links := []any{}
	for _, list := range lists {
		links = append(links, map[string]any{"id": uuid.NewString(), "portfolioListId": list.String(), "allocationPercentage": share})
	}
	body["portfolioAllocations"] = links
	return a.goal(body)
}

// VWCE has a quote of 150, and a euro buys 1.25 dollars.
func TestPlanValuesInvestedGoals(t *testing.T) {
	type outcome struct {
		saved       float64
		reason      string // the goal is left out
		approximate bool
		missing     []string
		unpriced    []string
	}
	for _, tc := range []struct {
		name  string
		rates string // "": none, "off": conversion is off
		share float64
		setUp func(a *planAPI) []uuid.UUID
		want  outcome
	}{
		{"dollars", "1.25", 100, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "VWCE", "")
			return []uuid.UUID{usd}
		}, outcome{saved: 1200, approximate: true}},
		{"dollars without a rate", "", 100, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "VWCE", "")
			return []uuid.UUID{usd}
		}, outcome{reason: "no_exchange_rate", missing: []string{"USD"}}},
		{"dollars without a price", "1.25", 100, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "NOPE", "")
			return []uuid.UUID{usd}
		}, outcome{reason: "no_price"}},
		{"dollars without a price or a rate", "", 100, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "NOPE", "")
			return []uuid.UUID{usd}
		}, outcome{reason: "no_exchange_rate", missing: []string{"USD"}}},
		{"a dollar holding in a euro list", "1.25", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "USD")
			return []uuid.UUID{eur}
		}, outcome{saved: 1200, approximate: true}},
		{"a dollar holding in a euro list without a rate", "", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "USD")
			a.closed("ACME", "2026-12-29", 90, "EUR")
			a.holding(eur, "ACME", "EUR") // known, but part of the value is never shown
			return []uuid.UUID{eur}
		}, outcome{reason: "no_exchange_rate", missing: []string{"USD"}}},
		{"a stored close", "1.25", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "ACME", "USD")
			a.closed("ACME", "2026-12-28", 90, "USD")
			return []uuid.UUID{eur}
		}, outcome{saved: 720, approximate: true}},
		{"one holding without a price", "", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "EUR")
			a.holding(eur, "NOPE", "EUR")
			return []uuid.UUID{eur}
		}, outcome{saved: 1500, unpriced: []string{"NOPE"}}},
		{"no holding with a price", "", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "NOPE", "EUR")
			a.holding(eur, "NADA", "EUR")
			return []uuid.UUID{eur}
		}, outcome{reason: "no_price"}},
		{"conversion off, one currency", "off", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "EUR")
			return []uuid.UUID{eur}
		}, outcome{saved: 1500}},
		{"conversion off, no price", "off", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "EUR")
			a.holding(eur, "NOPE", "EUR")
			return []uuid.UUID{eur}
		}, outcome{saved: 1500, unpriced: []string{"NOPE"}}},
		{"conversion off, a dollar holding", "off", 100, func(a *planAPI) []uuid.UUID {
			eur := a.list("World", "EUR")
			a.holding(eur, "VWCE", "USD")
			return []uuid.UUID{eur}
		}, outcome{reason: "no_exchange_rate", missing: []string{"USD"}}},
		{"conversion off, a dollar list", "off", 100, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "VWCE", "USD")
			return []uuid.UUID{usd}
		}, outcome{reason: "no_exchange_rate", missing: []string{"USD"}}},
		{"half of a list", "1.25", 50, func(a *planAPI) []uuid.UUID {
			usd := a.list("World", "USD")
			a.holding(usd, "VWCE", "USD")
			return []uuid.UUID{usd}
		}, outcome{saved: 600, approximate: true}},
		{"half of two lists", "1.25", 50, func(a *planAPI) []uuid.UUID {
			usd, eur := a.list("World", "USD"), a.list("Europe", "EUR")
			a.holding(usd, "VWCE", "USD")
			a.holding(eur, "VWCE", "EUR")
			a.holding(eur, "NOPE", "EUR")
			a.holding(usd, "NOPE", "USD")
			a.holding(usd, "NADA", "USD")
			return []uuid.UUID{usd, eur}
		}, outcome{saved: 1350, approximate: true, unpriced: []string{"NADA", "NOPE"}}},
		{"a list without a currency", "1.25", 100, func(a *planAPI) []uuid.UUID {
			none := a.list("World", "")
			a.holding(none, "VWCE", "EUR")
			return []uuid.UUID{none}
		}, outcome{reason: "no_exchange_rate"}},
		// goalBody starts with 10000.
		{"an empty list", "", 100, func(a *planAPI) []uuid.UUID {
			return []uuid.UUID{a.list("World", "USD")}
		}, outcome{saved: 10000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a *planAPI
			if tc.rates == "off" {
				a = newPlanAPIWith(t, fx.Passthrough{})
			} else {
				a = newPlanAPI(t, tc.rates)
			}
			a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
			id := a.invested("Retirement", tc.share, tc.setUp(a)...)
			before := a.fingerprints()
			p := a.plan()
			a.expectNothingWritten(before)
			wantList(t, "missing currencies", p.MissingCurrencies, tc.want.missing...)
			if p.Approximate != tc.want.approximate {
				t.Errorf("approximate %v, want %v", p.Approximate, tc.want.approximate)
			}
			if tc.want.reason != "" {
				goalsNamed(t, p)
				if len(p.LeftOut) != 1 || p.LeftOut[0] != (goalplanning.LeftOutGoal{ID: id, Name: "Retirement", Reason: tc.want.reason}) {
					t.Errorf("left out %+v, want %s", p.LeftOut, tc.want.reason)
				}
				return
			}
			g := goalsNamed(t, p, "Retirement")[0]
			wantNumber(t, "value", &g.SavedAtMonthStart, tc.want.saved)
			wantList(t, "unpriced symbols", g.UnpricedSymbols, tc.want.unpriced...)
			if g.UnpricedSymbols == nil || len(p.LeftOut) != 0 {
				t.Errorf("unpriced symbols %v, left out %+v", g.UnpricedSymbols, p.LeftOut)
			}
		})
	}
}

// Installed apps read the progress of a goal, which adds up as it always has.
func TestProgressKeepsItsValueOfInvestedGoals(t *testing.T) {
	a := entered(t, "1.25", 500)
	usd := a.list("World", "USD")
	a.holding(usd, "NOPE", "")
	p := a.progress(a.token, a.invested("Retirement", 100, usd))
	if p.CurrentValue != 1000 || !slices.Contains(p.Warnings, "Live price unavailable for NOPE; purchase price used.") {
		t.Errorf("progress %+v", p)
	}
}

// A goal that is left out changes nothing for the others, and the list keeps
// the order of the dates.
func TestPlanLeavesOutInvestedGoals(t *testing.T) {
	a := entered(t, "1.25", 500)
	a.grantPro(a.user)
	yen, usd := a.list("Japan", "EUR"), a.list("World", "USD")
	a.holding(yen, "VWCE", "JPY")
	a.holding(usd, "NOPE", "USD")
	a.invested("Yen", 100, yen)
	a.at(setUpDay.Add(time.Minute))
	francs := by("2036-12-31", savingsBody("Francs", 3000, 0))
	francs["baseCurrency"] = "CHF"
	a.goal(francs)
	a.at(setUpDay.Add(2 * time.Minute))
	a.invested("Unpriced", 100, usd)
	a.at(setUpDay.Add(3 * time.Minute))
	a.goal(by("2036-12-31", savingsBody("Japan", 1200, 0)))
	p := a.plan()
	goalsNamed(t, p, "Japan")
	got := []string{}
	for _, g := range p.LeftOut {
		got = append(got, g.Name+": "+g.Reason)
	}
	wantList(t, "left out", got, "Yen: no_exchange_rate", "Francs: no_exchange_rate", "Unpriced: no_price")
	wantList(t, "missing currencies", p.MissingCurrencies, "CHF", "JPY")
	if p.Approximate {
		t.Error("no amount of the plan was converted")
	}
	wantNumber(t, "need", p.Need, 10)
}

// batchQuotes has the batch call of the market data service.
type batchQuotes struct{ stubQuotes }

func (batchQuotes) Quote(context.Context, string) (marketdata.QuoteResponse, error) {
	return marketdata.QuoteResponse{}, errors.New("one symbol at a time")
}

func (q batchQuotes) QuoteBatch(_ context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	var out marketdata.QuoteBatchResponse
	for _, symbol := range symbols {
		out.Quotes = append(out.Quotes, marketdata.QuoteResponse{Symbol: symbol, Currency: "USD", CurrentPrice: q.stubQuotes[symbol]})
	}
	return out, nil
}

func TestPlanAsksForAllQuotesAtOnce(t *testing.T) {
	a := newPlanAPIQuoting(t, batchQuotes{stubQuotes{"VWCE": 150, "ACME": 50}}, euroInDollars("1.25"))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	eur := a.list("World", "EUR")
	a.holding(eur, "VWCE", "")
	a.holding(eur, "ACME", "")
	a.invested("Retirement", 100, eur)
	g := goalsNamed(t, a.plan(), "Retirement")[0]
	wantNumber(t, "value", &g.SavedAtMonthStart, 1600)
}

// strictBatch fails as a whole when one symbol fails, like the batch call of
// the market data service.
type strictBatch struct{ stubQuotes }

func (q strictBatch) QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	var out marketdata.QuoteBatchResponse
	for _, symbol := range symbols {
		quote, err := q.Quote(ctx, symbol)
		if err != nil {
			return marketdata.QuoteBatchResponse{}, err
		}
		quote.Symbol = symbol
		out.Quotes = append(out.Quotes, quote)
	}
	return out, nil
}

// One unknown symbol leaves only its own holding without a price.
func TestPlanPricesHoldingsNextToAnUnknownSymbol(t *testing.T) {
	a := newPlanAPIQuoting(t, strictBatch{stubQuotes{"VWCE": 150, "ACME": 50}}, fx.Static(nil))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	eur := a.list("World", "EUR")
	for _, symbol := range []string{"VWCE", "NOPE", "ACME"} {
		a.holding(eur, symbol, "EUR")
	}
	a.invested("Retirement", 100, eur)
	p := a.plan()
	g := goalsNamed(t, p, "Retirement")[0]
	wantNumber(t, "value", &g.SavedAtMonthStart, 2000)
	wantList(t, "unpriced symbols", g.UnpricedSymbols, "NOPE")
}

// countedQuotes counts how often it is asked for each symbol, in a batch or alone.
type countedQuotes struct {
	strictBatch
	mu    sync.Mutex
	alone map[string]int
	batch map[string]int
}

func (q *countedQuotes) Quote(ctx context.Context, symbol string) (marketdata.QuoteResponse, error) {
	q.mu.Lock()
	q.alone[symbol]++
	q.mu.Unlock()
	return q.strictBatch.Quote(ctx, symbol)
}

func (q *countedQuotes) QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	for _, symbol := range symbols {
		q.batch[symbol]++
	}
	return q.strictBatch.QuoteBatch(ctx, symbols)
}

func TestPlanAsksForAnUnknownSymbolOnce(t *testing.T) {
	quotes := &countedQuotes{strictBatch: strictBatch{stubQuotes{"VWCE": 150, "ACME": 50}}, alone: map[string]int{}, batch: map[string]int{}}
	a := newPlanAPIQuoting(t, quotes, fx.Static(nil))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	a.env.grantPro(a.user)
	for i, name := range []string{"World", "Tech", "Growth"} {
		list := a.list(name, "EUR")
		a.holding(list, "NOPE", "EUR")
		a.holding(list, "VWCE", "EUR")
		if name == "Growth" {
			a.holding(list, "ACME", "EUR")
		}
		a.goal(by(fmt.Sprintf("%d-12-31", 2030+i), goalBody(name, list, 0, 0)))
	}
	for plan := 1; plan <= 2; plan++ { // the next plan tries again
		p := a.plan()
		for _, g := range goalsNamed(t, p, "World", "Tech", "Growth") {
			value := 1500.0
			if g.Name == "Growth" {
				value = 2000
			}
			wantNumber(t, g.Name, &g.SavedAtMonthStart, value)
			wantList(t, g.Name+" unpriced", g.UnpricedSymbols, "NOPE")
		}
		if quotes.alone["NOPE"] != plan || quotes.batch["NOPE"] != plan {
			t.Errorf("after plan %d: asked for NOPE %d times alone and %d in a batch", plan, quotes.alone["NOPE"], quotes.batch["NOPE"])
		}
	}
}

// A portfolio is valued once, however many goals it is for, and each of them
// says what is converted, missing and unpriced in it.
func TestPlanValuesAPortfolioOnce(t *testing.T) {
	quotes := &countedQuotes{strictBatch: strictBatch{stubQuotes{"VWCE": 150, "ACME": 50}}, alone: map[string]int{}, batch: map[string]int{}}
	a := newPlanAPIQuoting(t, quotes, euroInDollars("1.25"))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	a.env.grantPro(a.user)
	usd, yen := a.list("World", "USD"), a.list("Japan", "EUR")
	a.holding(usd, "VWCE", "")
	a.holding(usd, "NOPE", "")
	a.holding(yen, "ACME", "JPY")
	// The first goal is left out, so all the plan has is from a portfolio that
	// was valued before.
	for i, goal := range []struct {
		name  string
		share float64
		lists []uuid.UUID
	}{{"Both", 50, []uuid.UUID{usd, yen}}, {"Yen", 50, []uuid.UUID{yen}}, {"Quarter", 25, []uuid.UUID{usd}}, {"Tenth", 10, []uuid.UUID{usd}}} {
		a.at(setUpDay.Add(time.Duration(i) * time.Minute))
		a.invested(goal.name, goal.share, goal.lists...)
	}

	p := a.plan()
	for i, g := range goalsNamed(t, p, "Quarter", "Tenth") {
		wantNumber(t, g.Name, &g.SavedAtMonthStart, []float64{300, 120}[i])
		wantList(t, g.Name+" unpriced", g.UnpricedSymbols, "NOPE")
	}
	left := []string{}
	for _, g := range p.LeftOut {
		left = append(left, g.Name+": "+g.Reason)
	}
	wantList(t, "left out", left, "Both: no_exchange_rate", "Yen: no_exchange_rate")
	wantList(t, "missing currencies", p.MissingCurrencies, "JPY")
	if !p.Approximate {
		t.Error("the dollars were converted")
	}
	if want := map[string]int{"VWCE": 1, "NOPE": 1, "ACME": 1}; !maps.Equal(quotes.batch, want) {
		t.Errorf("batch calls by symbol %v, want %v", quotes.batch, want)
	}
}

func TestPlanSuggestedPlace(t *testing.T) {
	a := entered(t, "", 500)
	a.goal(by("2031-11-30", savingsBody("59 months", 5000, 0)))
	a.goal(by("2031-12-31", savingsBody("60 months", 5000, 0)))
	goals := goalsNamed(t, a.plan(), "59 months", "60 months")
	wantText(t, "59 months", goals[0].SuggestedPlace, "savings")
	wantText(t, "60 months", goals[1].SuggestedPlace, "invested")
}

func TestPlanGoalDatePassed(t *testing.T) {
	a := entered(t, "", 500)
	a.goal(by("2027-01-31", savingsBody("Japan", 300, 0)))
	a.atDay("2027-02-07")
	if g := goalsNamed(t, a.plan(), "Japan")[0]; g.DatePassed {
		t.Errorf("January is still open: %+v", g)
	}
	a.atDay("2027-02-08")
	p := a.plan()
	g := goalsNamed(t, p, "Japan")[0]
	if p.OpenMonth != "2027-02" || p.OpenUntil != "2027-03-07" || !g.DatePassed || g.MonthsLeft != 1 || g.TargetMonth != "2027-01" {
		t.Errorf("open month %s until %s, goal %+v", p.OpenMonth, p.OpenUntil, g)
	}
	wantNumber(t, "need", &g.MonthlyNeed, 300)
	wantText(t, "finish", g.FinishMonth, "2027-02")
	wantText(t, "late", g.Late, "true")
}

// A plan made on the first days of a month starts with the next one, so a date
// in this month is before the open month without being over.
func TestPlanGoalDateOfThisMonth(t *testing.T) {
	a := newPlanAPI(t, "")
	a.atDay("2027-01-02")
	a.goal(by("2027-01-20", savingsBody("Japan", 300, 0)))
	for day, passed := range map[string]bool{
		"2027-01-02": false, "2027-01-19": false, "2027-01-20": false, "2027-01-21": true, "2027-01-25": true,
	} {
		a.atDay(day)
		p := a.plan()
		g := goalsNamed(t, p, "Japan")[0]
		if p.OpenMonth != "2027-02" || g.DatePassed != passed || g.MonthsLeft != 1 {
			t.Errorf("%s: open month %s, date passed %v, months left %d; want 2027-02, %v, 1", day, p.OpenMonth, g.DatePassed, g.MonthsLeft, passed)
		}
	}
}

// The payment of an open month can still be made after a date in it.
func TestPlanGoalDateOfTheOpenMonth(t *testing.T) {
	a := newPlanAPI(t, "")
	a.save(map[string]any{"firstPaymentMonth": "2026-12"})
	a.goal(by("2026-12-31", savingsBody("Japan", 300, 0)))
	a.atDay("2027-01-02")
	p := a.plan()
	if g := goalsNamed(t, p, "Japan")[0]; p.OpenMonth != "2026-12" || g.DatePassed || g.MonthsLeft != 1 {
		t.Errorf("open month %s, goal %+v", p.OpenMonth, g)
	}
}

func TestPlanNegativeSurplus(t *testing.T) {
	a := entered(t, "", 1100)
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	p := a.plan()
	wantNumber(t, "real number", p.RealNumber.Amount, -100)
	wantText(t, "coverage", p.CoveragePercent, "0")
	wantNumber(t, "extra to cover", p.ExtraToCover, 517)
	g := goalsNamed(t, p, "Japan")[0]
	wantText(t, "finish", g.FinishMonth, "null")
	wantText(t, "late", g.Late, "true")
	wantText(t, "highest price", g.HighestPrice, "null")
	wantText(t, "earliest month", g.EarliestMonth, "null")
	wantNumber(t, "this month", g.ThisMonth, 0)
}

func TestPlanCompleteGoal(t *testing.T) {
	a := entered(t, "", 500)
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 5000)))
	p := a.plan()
	g := goalsNamed(t, p, "Japan")[0]
	if !g.Complete || g.MonthlyNeed != 0 {
		t.Errorf("goal %+v", g)
	}
	wantText(t, "finish", g.FinishMonth, "null")
	wantText(t, "late", g.Late, "false")
	wantNumber(t, "need", p.Need, 0)
	wantText(t, "coverage", p.CoveragePercent, "100")

	// It is as complete while the money available is unknown.
	p = a.save(map[string]any{})
	g = goalsNamed(t, p, "Japan")[0]
	if !g.Complete || p.Available != nil {
		t.Errorf("available %s, goal %+v", text(p.Available), g)
	}
	wantText(t, "finish, money unknown", g.FinishMonth, "null")
	wantText(t, "late, money unknown", g.Late, "false")
}

func TestPlanOrder(t *testing.T) {
	a := entered(t, "", 500)
	a.grantPro(a.user)
	// The same month: the older goal comes first, whatever the day.
	a.goal(by("2027-12-31", savingsBody("Older", 100, 0)))
	a.at(setUpDay.Add(time.Minute))
	a.goal(by("2027-12-01", savingsBody("Newer", 100, 0)))
	a.goal(by("2027-11-30", savingsBody("Nearer", 100, 0)))
	goalsNamed(t, a.plan(), "Nearer", "Older", "Newer")
}

func TestPlanCountsMoneyByMonth(t *testing.T) {
	a := entered(t, "", 500)
	id := a.goal(by("2027-12-31", savingsBody("Japan", 5000, 500)))
	expect := func(day, open string, saved, logged float64, monthsLeft int) {
		t.Helper()
		a.atDay(day)
		p := a.plan()
		g := goalsNamed(t, p, "Japan")[0]
		if p.OpenMonth != open || g.MonthsLeft != monthsLeft {
			t.Errorf("%s: open month %s with %d months left, want %s and %d", day, p.OpenMonth, g.MonthsLeft, open, monthsLeft)
		}
		wantNumber(t, day+": saved", &g.SavedAtMonthStart, saved)
		wantNumber(t, day+": logged", &g.LoggedThisMonth, logged)
		wantNumber(t, day+": need", &g.MonthlyNeed, (5000-saved)/float64(monthsLeft))
	}
	a.logged(id, "2026-12-30", 100)
	expect("2026-12-30", "2027-01", 600, 0, 12)
	a.atDay("2027-01-20")
	a.logged(id, "2027-01-20", 417)
	expect("2027-01-20", "2027-01", 600, 417, 12)
	a.atDay("2027-02-03")
	a.logged(id, "2027-02-03", 50)
	expect("2027-02-03", "2027-01", 600, 417, 12) // the 50 are February's
	expect("2027-02-08", "2027-02", 1017, 50, 11)

	// Only what was recorded since the goal started counting is saved.
	a.exec(`UPDATE financial_goals SET counting_from = '2027-01-25' WHERE id = $1`, id)
	expect("2027-02-08", "2027-02", 500, 50, 11)
}

// A balance given until the 15th has that month's payment still to come.
func TestPlanDebtAtMonthStart(t *testing.T) {
	for _, tc := range []struct {
		name, given, logged string
		january, february   float64
	}{
		{"given on the 15th", "2026-12-15", "2026-12-20", 2400*1.015 - 60 - 100, (2400*1.015-60-100)*1.015 - 60},
		{"given on the 16th", "2026-12-16", "2026-12-20", 2400 - 100, (2400-100)*1.015 - 60},
		{"logged in January", "2026-12-16", "2027-01-05", 2400, 2400*1.015 - 60 - 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newPlanAPI(t, "")
			a.atDay(tc.given)
			id := a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
			a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
			expect := func(day string, balance, logged float64) {
				t.Helper()
				a.atDay(day)
				g := goalsNamed(t, a.plan(), "Card")[0]
				wantNumber(t, day+": balance", &g.Debt.Balance, balance)
				wantNumber(t, day+": paid off", &g.SavedAtMonthStart, 2400-balance)
				wantNumber(t, day+": logged", &g.LoggedThisMonth, logged)
			}
			a.atDay(tc.logged)
			a.logged(id, tc.logged, 100)
			inJanuary := 0.0
			if strings.HasPrefix(tc.logged, "2027-01") {
				inJanuary = 100
			}
			expect("2027-01-08", tc.january, inJanuary)
			expect("2027-02-08", tc.february, 0)
		})
	}
}

// cardAtMonthStart is what the plan says about the only goal, a debt.
func (a *planAPI) cardAtMonthStart(open string) goalplanning.PlanGoal {
	a.t.Helper()
	p := a.plan()
	if p.OpenMonth != open {
		a.t.Fatalf("open month %s, want %s", p.OpenMonth, open)
	}
	return goalsNamed(a.t, p, "Card")[0]
}

// New terms store a new balance with the money logged until then in it.
func TestPlanDebtKeepsItsMoneyWithNewTerms(t *testing.T) {
	a := entered(t, "", 500)
	a.atDay("2027-01-05")
	id := a.goal(by("2028-02-29", debtBody("Card", 2400, 60, 160)))
	a.atDay("2027-02-03")
	a.logged(id, "2027-02-03", 160)
	a.atDay("2027-02-09")
	expect := func(when string, need float64) {
		t.Helper()
		g := a.cardAtMonthStart("2027-02")
		wantNumber(t, when+": balance", &g.Debt.Balance, 2376)
		wantNumber(t, when+": paid off", &g.SavedAtMonthStart, 24)
		wantNumber(t, when+": logged", &g.LoggedThisMonth, 160)
		wantNumber(t, when+": payment", &g.Debt.Payment, need)
	}
	payment := 2376 * 0.015 / (1 - math.Pow(1.015, -13))
	expect("before", payment)
	a.put(a.token, id, by("2028-02-29", debtBody("Card", 2400, 61, 160)))
	expect("after", payment)
	// Once the month is over, its money stays where the new terms put it: off
	// the balance before the interest of February.
	a.atDay("2027-03-08")
	g := a.cardAtMonthStart("2027-03")
	wantNumber(t, "in March", &g.Debt.Balance, (2376-160)*1.015-61)
	wantNumber(t, "logged in March", &g.LoggedThisMonth, 0)
}

// A cent more of minimum changes no month, whatever the day of the balance and
// of the edit, also while the previous month is still open.
func TestPlanDebtEditedOnAnyDay(t *testing.T) {
	for _, given := range []string{"2027-01-05", "2027-01-20", "2027-01-30"} {
		for _, edit := range []struct {
			day, open string
			logged    []string
		}{
			{"2027-03-03", "2027-02", []string{"2027-02-10", "2027-02-26"}},
			{"2027-03-03", "2027-02", []string{"2027-02-26", "2027-03-02"}},
			{"2027-03-03", "2027-03", []string{"2027-03-02"}},
			{"2027-03-09", "2027-03", []string{"2027-03-02", "2027-03-08"}},
			{"2027-03-25", "2027-03", []string{"2027-03-02", "2027-03-24"}},
		} {
			t.Run(fmt.Sprintf("given %s, %s open on %s, logged %s", given, edit.open, edit.day, edit.logged), func(t *testing.T) {
				a := newPlanAPI(t, "")
				a.atDay("2027-01-05")
				a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
				a.atDay(given)
				body := by("2028-12-31", debtBody("Card", 2400, 60, 160))
				id := a.goal(body)
				for _, day := range edit.logged {
					a.atDay(day)
					a.logged(id, day, 80)
				}
				a.atDay(edit.day)
				if edit.open == "2027-03" {
					a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500, "firstPaymentMonth": "2027-03"})
				}
				before := a.cardAtMonthStart(edit.open)
				inOpenMonth := 0.0
				for _, day := range edit.logged {
					if strings.HasPrefix(day, edit.open) {
						inOpenMonth += 80
					}
				}
				wantNumber(t, "logged before", &before.LoggedThisMonth, inOpenMonth)
				balance := 2400.0
				if strings.HasSuffix(given, "05") {
					balance = balance*1.015 - 60
				}
				if edit.open == "2027-03" {
					balance = balance*1.015 - 60
				}
				wantNumber(t, "balance before", &before.Debt.Balance, balance)

				body["debtMinimumPayment"] = 60.01
				a.put(a.token, id, body)
				after := a.cardAtMonthStart(edit.open)
				wantNumber(t, "logged after", &after.LoggedThisMonth, before.LoggedThisMonth)
				if d := after.SavedAtMonthStart - before.SavedAtMonthStart; math.Abs(d) > 0.03 {
					t.Errorf("saved moved by %v, from %v to %v", d, before.SavedAtMonthStart, after.SavedAtMonthStart)
				}
				if d := after.Debt.Balance - before.Debt.Balance; math.Abs(d) > 0.03 {
					t.Errorf("balance moved by %v, from %v to %v", d, before.Debt.Balance, after.Debt.Balance)
				}
			})
		}
	}
}

// The stored balance keeps the old terms, but the start of the open month is
// worked back with the new ones when its payment is already in that balance. It
// is then off by about the change, and what the plan asks for is still right.
func TestPlanDebtWithAMuchHigherMinimum(t *testing.T) {
	const months = 13 // February 2027 to February 2028
	a := entered(t, "", 500)
	a.atDay("2027-01-20")
	body := by("2028-02-29", debtBody("Card", 2400, 60, 160))
	id := a.goal(body)
	a.atDay("2027-02-10")
	a.logged(id, "2027-02-10", 160)
	a.atDay("2027-02-25")
	before := a.cardAtMonthStart("2027-02")
	wantNumber(t, "balance before", &before.Debt.Balance, 2400)
	wantNumber(t, "need before", &before.MonthlyNeed, 2400*0.015/(1-math.Pow(1.015, -months))-60)

	body["debtMinimumPayment"] = 200
	a.put(a.token, id, body)
	after := a.cardAtMonthStart("2027-02")
	wantNumber(t, "logged", &after.LoggedThisMonth, 160)
	wantNumber(t, "balance after", &after.Debt.Balance, 2400+140/1.015)

	// February was still charged on the minimum of 60. With the need on top of
	// each month's minimum, the debt is paid by its date.
	left := 2400.0
	for month := range months {
		minimum := 200.0
		if month == 0 {
			minimum = 60
		}
		left = left*1.015 - minimum - after.MonthlyNeed
	}
	wantNumber(t, "left at its date", &left, 0)

	// March starts as it would have without the change.
	a.atDay("2027-03-08")
	march := a.cardAtMonthStart("2027-03")
	wantNumber(t, "balance in March", &march.Debt.Balance, 2400*1.015-60-160)
}

func TestPlanDebtWithACorrectedBalance(t *testing.T) {
	for _, tc := range []struct {
		name, day    string
		given, start float64
		complete     bool
	}{
		// The minimum of the month is still to come on the 9th, and paid on the 20th.
		{"until the 15th", "2027-02-09", 2000, 2160, false},
		{"after the 15th", "2027-02-20", 2000, (2160 + 60) / 1.015, false},
		{"paid", "2027-02-09", 0, 0, true},
		{"paid, after the 15th", "2027-02-20", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := entered(t, "", 500)
			a.atDay("2027-01-05")
			body := by("2028-02-29", debtBody("Card", 2400, 60, 160))
			id := a.goal(body)
			a.atDay("2027-02-03")
			a.logged(id, "2027-02-03", 160)
			a.atDay(tc.day)
			body["debtBalance"] = tc.given
			a.put(a.token, id, body)
			g := a.cardAtMonthStart("2027-02")
			wantNumber(t, "balance", &g.Debt.Balance, tc.start)
			wantNumber(t, "logged", &g.LoggedThisMonth, 160)
			wantNumber(t, "paid off", &g.SavedAtMonthStart, 2400-tc.start)
			if g.Complete != tc.complete {
				t.Errorf("complete %v, want %v", g.Complete, tc.complete)
			}
		})
	}
}

// Money from before a goal started counting is in no balance. The API sets no
// such moment on a debt, because no goal can become one.
func TestPlanDebtLeavesOutMoneyFromBeforeItCounts(t *testing.T) {
	a := entered(t, "", 500)
	a.atDay("2027-01-05")
	id := a.goal(by("2028-02-29", debtBody("Card", 2400, 60, 160)))
	a.atDay("2027-02-03")
	a.logged(id, "2027-02-03", 160)
	a.exec(`UPDATE financial_goals SET counting_from = '2027-02-05', debt_balance_at = '2027-02-05' WHERE id = $1`, id)
	a.atDay("2027-02-09")
	a.logged(id, "2027-02-09", 40)
	g := a.cardAtMonthStart("2027-02")
	wantNumber(t, "balance", &g.Debt.Balance, 2400)
	wantNumber(t, "logged", &g.LoggedThisMonth, 40)
}

// inLanguage sends a request with an Accept-Language header.
func (a *planAPI) inLanguage(language, method, path string, body any) *testutil.Response {
	a.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		a.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, a.Server.URL+path, bytes.NewReader(raw))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept-Language", language)
	resp, err := a.Server.Client().Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return &testutil.Response{Status: resp.StatusCode, Header: resp.Header, Body: data}
}

// planIn asks for the plan in a language.
func (a *planAPI) planIn(language string) goalplanning.Plan {
	a.t.Helper()
	r := a.inLanguage(language, http.MethodGet, planPath, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	var p goalplanning.Plan
	r.JSON(a.t, &p)
	return p
}

// The first save is in the currency that the same client was shown.
func TestFirstSaveInTheCurrencyShown(t *testing.T) {
	for language, currency := range map[string]string{"en-US": "USD", "pt-PT": "EUR"} {
		a := newPlanAPI(t, "1.25")
		shown := a.planIn(language).Currency
		if shown != currency {
			t.Fatalf("%s: shown %s, want %s", language, shown, currency)
		}
		r := a.inLanguage(language, http.MethodPut, settingsPath, map[string]any{"currency": shown, "monthlyIncome": 3000})
		expectStatus(t, r, http.StatusOK, "")
		p := a.planIn("de-CH")
		wantNumber(t, language+": income", p.RealNumber.MonthlyIncome, 3000)
		if p.Currency != currency {
			t.Errorf("%s: saved in %s", language, p.Currency)
		}
	}
}

// Until something is saved the currency can depend on the request, so the one
// the client was shown and sends back is the plan's. A PUT in another language
// than the GET would be refused every time.
func TestFirstSaveInAnotherLanguage(t *testing.T) {
	a := newPlanAPI(t, "") // without rates nothing could be converted
	shown := a.planIn("en-US").Currency
	settings := map[string]any{"currency": shown, "monthlyIncome": 3000}

	before := a.fingerprints()
	r := a.inLanguage("pt-PT", http.MethodPost, previewPath, map[string]any{"settings": settings})
	expectStatus(t, r, http.StatusOK, "")
	var p goalplanning.Plan
	r.JSON(t, &p)
	wantNumber(t, "previewed income", p.RealNumber.MonthlyIncome, 3000)
	if p.Currency != "USD" || p.Approximate || p.IsSetUp {
		t.Errorf("preview %+v", p)
	}
	// A preview without a currency is still the plan as the request sees it.
	r = a.inLanguage("pt-PT", http.MethodPost, previewPath, map[string]any{"settings": map[string]any{"monthlyIncome": 3000}})
	expectStatus(t, r, http.StatusOK, `"currency":"EUR"`)
	for _, currency := range []string{"TWD", "usd", "dollars", ""} {
		refused := map[string]any{"currency": currency, "monthlyIncome": 3000}
		expectStatus(t, a.inLanguage("pt-PT", http.MethodPut, settingsPath, refused), http.StatusUnprocessableEntity, "This currency is not supported")
		expectStatus(t, a.inLanguage("pt-PT", http.MethodPost, previewPath, map[string]any{"settings": refused}), http.StatusUnprocessableEntity, "This currency is not supported")
	}
	a.expectNothingWritten(before)

	expectStatus(t, a.inLanguage("pt-PT", http.MethodPut, settingsPath, settings), http.StatusOK, `"currency":"USD"`)
	p = a.planIn("pt-PT")
	wantNumber(t, "income", p.RealNumber.MonthlyIncome, 3000)
	if p.Currency != "USD" || !p.IsSetUp {
		t.Errorf("saved in %s, set up %v", p.Currency, p.IsSetUp)
	}
	// From now on another currency is a conflict, supported or not.
	for _, currency := range []string{"EUR", "TWD"} {
		settings["currency"] = currency
		expectStatus(t, a.inLanguage("pt-PT", http.MethodPut, settingsPath, settings), http.StatusConflict, "The plan is now in USD.")
	}
}

// Figures are never read in another currency than the one they were shown in.
func TestSettingsInAnotherCurrency(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	const reason = "The plan is now in USD. Load it again before saving."
	dollars := func() {
		t.Helper()
		before := a.fingerprints()
		settings := map[string]any{"currency": "EUR", "monthlyIncome": 2000}
		expectStatus(t, a.Do(http.MethodPut, settingsPath, a.token, settings), http.StatusConflict, reason)
		expectStatus(t, a.Do(http.MethodPost, previewPath, a.token, map[string]any{"settings": settings}), http.StatusConflict, "The plan is now in USD.")
		// The currency is optional in a preview.
		a.preview(map[string]any{"settings": map[string]any{"monthlyIncome": 2000}})
		a.preview(map[string]any{"settings": map[string]any{"currency": "USD", "monthlyIncome": 2000}})
		a.expectNothingWritten(before)
	}
	a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
	dollars() // before set-up

	a.exec(`UPDATE users SET display_currency = NULL WHERE id = $1`, a.user)
	a.save(map[string]any{"currency": "EUR", "monthlyIncome": 3000})
	a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
	dollars() // chosen between loading and saving
	wantNumber(t, "income", a.plan().RealNumber.MonthlyIncome, 3750)
	wantNumber(t, "income saved in dollars", a.save(map[string]any{"currency": "USD", "monthlyIncome": 4000}).RealNumber.MonthlyIncome, 4000)

	before := a.fingerprints()
	expectStatus(t, a.Do(http.MethodPut, settingsPath, a.token, map[string]any{"monthlyIncome": 2000}), http.StatusBadRequest, "currency")
	expectStatus(t, a.Do(http.MethodPut, settingsPath, a.token, map[string]any{"currency": nil}), http.StatusBadRequest, "currency")
	a.expectNothingWritten(before)
}

func TestPlanCurrency(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	languages := map[string]string{"en-US": "USD", "pt-PT": "EUR"}
	for language, currency := range languages {
		if p := a.planIn(language); p.Currency != currency {
			t.Errorf("before set-up, %s = %s, want %s", language, p.Currency, currency)
		}
	}

	// From set-up on every request answers in the currency of the settings.
	settings := map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000, "guess": 1200, "extraPerMonth": 100}
	if p := a.save(settings); p.Currency != "EUR" {
		t.Fatalf("saved in %s", p.Currency)
	}
	for language := range languages {
		if p := a.planIn(language); p.Currency != "EUR" || p.Approximate {
			t.Errorf("after set-up, %s = %s, approximate %v", language, p.Currency, p.Approximate)
		}
	}

	// The user's own choice comes first, and converts the settings.
	a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
	before := a.fingerprints()
	for language := range languages {
		p := a.planIn(language)
		if p.Currency != "USD" || !p.Approximate {
			t.Errorf("after a choice, %s = %s, approximate %v", language, p.Currency, p.Approximate)
		}
		wantNumber(t, "income", p.RealNumber.MonthlyIncome, 3750)
		wantNumber(t, "spending", p.RealNumber.MonthlySpending, 2500)
		wantNumber(t, "guess", p.RealNumber.Guess, 1500)
		wantNumber(t, "extra", &p.ExtraPerMonth, 125)
		wantNumber(t, "available", p.Available, 1375)
	}
	a.expectNothingWritten(before)

	// Sending back the converted income does not change it.
	a.atDay("2027-01-20")
	p := a.save(map[string]any{"currency": "USD", "monthlyIncome": 3750, "monthlySpending": 2500})
	wantText(t, "income confirmed at", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
	if p.Approximate {
		t.Error("the settings are in dollars now")
	}
	p = a.save(map[string]any{"currency": "USD", "monthlyIncome": 3751, "monthlySpending": 2500})
	wantText(t, "income confirmed at", p.RealNumber.IncomeConfirmedAt, "2027-01-20T12:00:00Z")
}

// Without Feature.Rates the plan reads the stored rates, anew for every request.
func TestPlanReadsTheStoredRates(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newPlanAPIWith(t, nil)
	body := by("2027-12-31", savingsBody("New York", 12500, 0))
	body["baseCurrency"] = "USD"
	a.goal(body)
	goalsNamed(t, a.plan())
	a.exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1, '2026-12-30', 'EUR', 'USD', 1.25)`, uuid.New())
	g := goalsNamed(t, a.plan(), "New York")[0]
	wantNumber(t, "target in euros", &g.TargetAmountInPlanCurrency, 10000)
}

// A chosen currency the settings cannot be converted to never costs the user
// their figures: the plan stays in the currency of the settings.
func TestPlanKeepsItsFiguresWithoutARate(t *testing.T) {
	for name, rates := range map[string]fx.Rates{"no rate": fx.Static(nil), "conversion off": fx.Passthrough{}} {
		t.Run(name, func(t *testing.T) {
			a := newPlanAPIWith(t, rates)
			a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000, "guess": 1200, "extraPerMonth": 100})
			a.exec(`UPDATE users SET display_currency = 'USD' WHERE id = $1`, a.user)
			a.atDay("2027-01-20")
			check := func(what string, p goalplanning.Plan, extra float64) {
				t.Helper()
				if p.Currency != "EUR" || p.Approximate {
					t.Errorf("%s: currency %s, approximate %v", what, p.Currency, p.Approximate)
				}
				wantList(t, what+": missing currencies", p.MissingCurrencies, "USD")
				wantNumber(t, what+": income", p.RealNumber.MonthlyIncome, 3000)
				wantText(t, what+": confirmed", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
				wantNumber(t, what+": spending", p.RealNumber.MonthlySpending, 2000)
				wantNumber(t, what+": guess", p.RealNumber.Guess, 1200)
				wantNumber(t, what+": extra", &p.ExtraPerMonth, extra)
				wantNumber(t, what+": available", p.Available, 1000+extra)
			}
			p := a.plan()
			check("GET", p, 100)
			check("preview", a.preview(map[string]any{"settings": map[string]any{"extraPerMonth": 300}}), 300)
			check("PUT", a.save(map[string]any{
				"currency": p.Currency, "monthlyIncome": p.RealNumber.MonthlyIncome, "monthlySpending": p.RealNumber.MonthlySpending,
				"guess": p.RealNumber.Guess, "extraPerMonth": p.ExtraPerMonth,
			}), 100)
			check("GET after PUT", a.plan(), 100)

			var currency string
			if err := a.Deps.DB.QueryRow(context.Background(), `SELECT currency FROM money_plan_settings WHERE user_id = $1`, a.user).Scan(&currency); err != nil || currency != "EUR" {
				t.Errorf("stored in %q, %v", currency, err)
			}
		})
	}
}

func TestSettings(t *testing.T) {
	a := newPlanAPI(t, "")
	all := map[string]any{
		"monthlyIncome": 3000, "monthlySpending": 2000, "guess": 900, "extraPerMonth": 50,
		"fundingOrder": "side_by_side", "firstPaymentMonth": "2026-12",
	}
	check := func(p goalplanning.Plan) {
		t.Helper()
		wantNumber(t, "income", p.RealNumber.MonthlyIncome, 3000)
		wantText(t, "income source", p.RealNumber.IncomeSource, "entered")
		wantNumber(t, "spending", p.RealNumber.MonthlySpending, 2000)
		wantText(t, "spending source", p.RealNumber.SpendingSource, "entered")
		wantNumber(t, "guess", p.RealNumber.Guess, 900)
		wantNumber(t, "guess difference", p.RealNumber.GuessDifference, 100)
		wantNumber(t, "extra", &p.ExtraPerMonth, 50)
		wantNumber(t, "available", p.Available, 1050)
		wantText(t, "confirmed", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
		if !p.IsSetUp || p.FundingOrder != "side_by_side" || p.FirstPaymentMonth != "2026-12" || p.OpenMonth != "2026-12" || p.RealNumber.AskIncomeAgain {
			t.Errorf("plan %+v", p)
		}
		// Without goals nothing is needed, and all the money is left.
		wantNumber(t, "difference without goals", p.Difference, 1050)
		wantNumber(t, "extra to cover without goals", p.ExtraToCover, 0)
	}
	check(a.save(all))
	check(a.plan())

	// A save that keeps the income keeps its date. The stored first month is
	// accepted when it is neither this month nor the next.
	a.atDay("2027-03-10")
	all["guess"] = 1000
	p := a.save(all)
	wantText(t, "after another save", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
	if p.FirstPaymentMonth != "2026-12" {
		t.Errorf("first payment month %s", p.FirstPaymentMonth)
	}

	// What is absent is cleared, but for the order and the first month.
	p = a.save(map[string]any{"monthlyIncome": 3000})
	if p.FundingOrder != "side_by_side" || p.FirstPaymentMonth != "2026-12" || p.ExtraPerMonth != 0 ||
		p.RealNumber.Guess != nil || p.RealNumber.MonthlySpending != nil {
		t.Errorf("cleared %+v", p)
	}
	wantText(t, "after clearing the rest", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")

	p = a.save(map[string]any{"monthlyIncome": 3000, "confirmIncome": false})
	wantText(t, "after confirmIncome false", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
	p = a.save(map[string]any{"monthlyIncome": 3000, "confirmIncome": true})
	wantText(t, "after confirmIncome", p.RealNumber.IncomeConfirmedAt, "2027-03-10T12:00:00Z")
	a.atDay("2027-03-11")
	p = a.save(map[string]any{"monthlyIncome": 3100})
	wantText(t, "after a new income", p.RealNumber.IncomeConfirmedAt, "2027-03-11T12:00:00Z")

	a.atDay("2028-03-11")
	if a.plan().RealNumber.AskIncomeAgain {
		t.Error("asks again after exactly 12 months")
	}
	a.atDay("2028-04-11")
	if !a.plan().RealNumber.AskIncomeAgain {
		t.Error("does not ask again after 13 months")
	}

	// Without an income of the user's own there is nothing confirmed.
	a.atDay("2028-04-12")
	a.save(map[string]any{"monthlyIncome": 3100, "confirmIncome": true})
	p = a.save(map[string]any{})
	wantText(t, "after clearing the income", p.RealNumber.IncomeConfirmedAt, "null")
	if !p.RealNumber.AskIncomeAgain {
		t.Error("does not ask for a cleared income")
	}

	var created, updated time.Time
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT created_at, updated_at FROM money_plan_settings WHERE user_id = $1`, a.user).Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	if !created.Equal(setUpDay) || !updated.Equal(time.Date(2028, 4, 12, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("created %v, updated %v", created, updated)
	}
}

// Two saves at the same moment each keep what the other one changed. The first
// save of a user has no row to lock yet.
func TestSettingsSavedAtTheSameTime(t *testing.T) {
	// With the stored rates, which are read from the database as well.
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newPlanAPIWith(t, nil)
	save := func(times int) {
		t.Helper()
		var wg sync.WaitGroup
		for range times {
			for _, change := range []map[string]any{{"fundingOrder": "side_by_side"}, {"firstPaymentMonth": "2026-12"}} {
				wg.Go(func() {
					if r := a.Do(http.MethodPut, settingsPath, a.token, inEuros(change)); r.Status != http.StatusOK {
						t.Errorf("%v: %d %s", change, r.Status, r.Body)
					}
				})
			}
		}
		wg.Wait()
		if p := a.plan(); p.FundingOrder != "side_by_side" || p.FirstPaymentMonth != "2026-12" {
			t.Errorf("%s from %s, want side_by_side from 2026-12", p.FundingOrder, p.FirstPaymentMonth)
		}
	}
	for range 15 {
		a.exec(`DELETE FROM money_plan_settings`)
		save(1)
		a.save(map[string]any{"fundingOrder": "nearest_first", "firstPaymentMonth": "2027-01"})
		save(1)
	}
	// More saves than connections: those that wait for the lock must not keep
	// the one that has it from its next query.
	save(int(a.Deps.DB.Config().MaxConns))
}

// The user confirms the figure they saw, so they send it.
func TestConfirmTheBudgetsIncome(t *testing.T) {
	a, _, _ := sarah(t)
	for method, path := range map[string]string{http.MethodPut: settingsPath, http.MethodPost: previewPath} {
		var body any = inEuros(map[string]any{"confirmIncome": true})
		if path == previewPath {
			body = map[string]any{"settings": body}
		}
		expectStatus(t, a.Do(method, path, a.token, body), http.StatusUnprocessableEntity, "Send the monthly income you confirm")
	}
	// Saving something else confirms nothing.
	p := a.save(map[string]any{"guess": 600})
	wantText(t, "source", p.RealNumber.IncomeSource, "budget")
	wantText(t, "confirmed", p.RealNumber.IncomeConfirmedAt, "null")

	p = a.save(map[string]any{"monthlyIncome": 3260, "confirmIncome": true})
	wantText(t, "source", p.RealNumber.IncomeSource, "entered")
	wantText(t, "confirmed", p.RealNumber.IncomeConfirmedAt, "2026-12-30T12:00:00Z")
	if p.RealNumber.AskIncomeAgain {
		t.Error("asks again right after")
	}
}

func TestSettingsRefused(t *testing.T) {
	a := newPlanAPI(t, "")
	for _, field := range []string{"monthlyIncome", "monthlySpending", "guess", "extraPerMonth"} {
		for value, status := range map[float64]int{-1: 422, 1.1e12: 422, 0: 200, 1e12: 200} {
			if r := a.Do(http.MethodPut, settingsPath, a.token, inEuros(map[string]any{field: value})); r.Status != status {
				t.Errorf("%s %v: %d %s, want %d", field, value, r.Status, r.Body, status)
			}
		}
	}
	for month, status := range map[string]int{
		"2026-12": 200, "2027-01": 200, "2026-11": 422, "2027-02": 422, "2027-1": 422, "0000-05": 422, "": 422, "2027-01-01": 422,
	} {
		if r := a.Do(http.MethodPut, settingsPath, a.token, inEuros(map[string]any{"firstPaymentMonth": month})); r.Status != status {
			t.Errorf("first month %q: %d %s, want %d", month, r.Status, r.Body, status)
		}
	}
	expectStatus(t, a.Do(http.MethodPut, settingsPath, a.token, inEuros(map[string]any{"fundingOrder": "smallest"})), http.StatusBadRequest, "FundingOrder")
}

func TestPlanScopes(t *testing.T) {
	a := newPlanAPI(t, "")
	readOnly := a.PersonalToken(a.user, "goals:read")
	cost := map[string]any{"name": "Insurance", "amount": 600, "currency": "EUR", "month": 3}
	id := uuid.NewString()
	for _, tc := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodGet, planPath, nil, 200},
		{http.MethodPost, previewPath, map[string]any{}, 200},
		{http.MethodGet, "/v1/yearly-costs", nil, 200},
		{http.MethodPut, settingsPath, map[string]any{}, 403},
		{http.MethodPost, closePath("2027-01"), closing(417), 403},
		{http.MethodPost, "/v1/yearly-costs", cost, 403},
		{http.MethodPut, "/v1/yearly-costs/" + id, cost, 403},
		{http.MethodDelete, "/v1/yearly-costs/" + id, nil, 403},
	} {
		if r := a.Do(tc.method, tc.path, readOnly, tc.body); r.Status != tc.status {
			t.Errorf("%s %s: %d %s, want %d", tc.method, tc.path, r.Status, r.Body, tc.status)
		}
		if r := a.Do(tc.method, tc.path, "", tc.body); r.Status != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d, want 401", tc.method, tc.path, r.Status)
		}
	}
	expectStatus(t, a.Do(http.MethodGet, planPath, a.PersonalToken(a.user, "expenses:read"), nil), http.StatusForbidden, "")
}

func TestPlanUsesNoReportAllowance(t *testing.T) {
	a, _, _ := sarah(t)
	for range 3 {
		a.plan()
	}
	for _, table := range []string{"usage_counters", "ai_usage_monthly"} {
		var rows int
		if err := a.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("%s has %d rows, %v", table, rows, err)
		}
	}
}

func TestPlanRoutesFollowTheFlag(t *testing.T) {
	t.Setenv("GOAL_PLANNING_ENABLED", "off")
	a := newPlanAPI(t, "")
	for path, method := range maps.All(map[string]string{
		planPath: http.MethodGet, previewPath: http.MethodPost, settingsPath: http.MethodPut, "/v1/yearly-costs": http.MethodGet,
		closePath("2027-01"): http.MethodPost,
	}) {
		var body any
		if method != http.MethodGet {
			body = map[string]any{}
		}
		expectStatus(t, a.Do(method, path, a.token, body), http.StatusNotFound, "")
	}
}
