package goalplanning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/goalplanning"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/testutil"
)

func closePath(month string) string { return planPath + "/months/" + month + "/close" }

// closing is the body that closes a month with an amount in euros. Each change
// replaces a field, or removes it when it is nil.
func closing(amount float64, changes ...map[string]any) map[string]any {
	body := map[string]any{
		"transfersDone": true, "spendingNormal": true, "yearlyCostsKnown": true, "amount": amount, "currency": "EUR",
	}
	for _, change := range changes {
		maps.Copy(body, change)
	}
	maps.DeleteFunc(body, func(_ string, value any) bool { return value == nil })
	return body
}

func (a *planAPI) tryClose(month string, body map[string]any) *testutil.Response {
	a.t.Helper()
	return a.Do(http.MethodPost, closePath(month), a.token, body)
}

func (a *planAPI) close(month string, amount float64) goalplanning.ClosedMonth {
	a.t.Helper()
	r := a.tryClose(month, closing(amount))
	expectStatus(a.t, r, http.StatusOK, "")
	var out goalplanning.ClosedMonth
	r.JSON(a.t, &out)
	return out
}

// money lists what was logged to a goal, oldest first, like "2027-01-25 417".
func (a *planAPI) money(goalID string) []string {
	a.t.Helper()
	r := a.Do(http.MethodGet, "/v1/financial-goals/"+goalID+"/contributions", a.token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	var rows []goalplanning.Contribution
	r.JSON(a.t, &rows)
	out := []string{}
	for _, row := range slices.Backward(rows) {
		out = append(out, fmt.Sprintf("%s %v", row.OccurredAt, row.Amount))
	}
	return out
}

// closedMonths lists the stored months, like "2027-01 417 EUR, 0 left".
func (a *planAPI) closedMonths() []string {
	a.t.Helper()
	rows, err := a.Deps.DB.Query(context.Background(), `SELECT to_char(month, 'YYYY-MM') || ' ' || amount || ' ' || currency || ', ' || unallocated || ' left'
		FROM money_plan_months WHERE user_id = $1 ORDER BY month`, a.user)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		a.t.Fatal(err)
	}
	return out
}

// wantLogged checks the shares of a closed month, like "Japan 417 EUR".
func wantLogged(t *testing.T, closed goalplanning.ClosedMonth, want ...string) {
	t.Helper()
	names := map[string]string{}
	for i := range closed.Plan.Goals {
		names[closed.Plan.Goals[i].ID] = closed.Plan.Goals[i].Name
	}
	got := []string{}
	for _, l := range closed.Logged {
		got = append(got, fmt.Sprintf("%s %v %s", names[l.GoalID], l.Amount, l.Currency))
	}
	wantList(t, "logged", got, want...)
}

func TestCloseMonth(t *testing.T) {
	a, holiday, kitchen := sarah(t)
	a.atDay("2027-01-25")
	closed := a.close("2027-01", 417)
	if closed.Month != "2027-01" || closed.Unallocated != 0 {
		t.Errorf("closed %+v", closed)
	}
	wantLogged(t, closed, "Japan 417 EUR")
	if closed.Logged[0].GoalID != holiday {
		t.Errorf("logged to %s, want %s", closed.Logged[0].GoalID, holiday)
	}
	wantList(t, "Japan's money", a.money(holiday), "2027-01-25 417")
	wantList(t, "the kitchen's money", a.money(kitchen))
	wantList(t, "closed months", a.closedMonths(), "2027-01 417 EUR, 0 left")

	// February is open at once, for every answer that has a plan.
	for name, p := range map[string]goalplanning.Plan{
		"the answer": closed.Plan, "the plan": a.plan(), "a preview": a.preview(map[string]any{}),
		"the settings": a.save(map[string]any{"guess": 700}),
	} {
		if p.OpenMonth != "2027-02" || p.OpenUntil != "2027-03-07" {
			t.Errorf("%s: %s is open until %s", name, p.OpenMonth, p.OpenUntil)
		}
		g := goalsNamed(t, p, "Japan", "Kitchen")[0]
		if g.MonthsLeft != 11 || math.Abs(g.MonthlyNeed-416.6) > 0.1 {
			t.Errorf("%s: %d months left at %v a month, want 11 at 416.6", name, g.MonthsLeft, g.MonthlyNeed)
		}
		wantNumber(t, name+": saved", &g.SavedAtMonthStart, 417)
		wantNumber(t, name+": logged", &g.LoggedThisMonth, 0)
	}

	a.atDay("2027-02-10")
	closed = a.close("2027-02", 400)
	if closed.Plan.OpenMonth != "2027-03" {
		t.Errorf("open month %s after February", closed.Plan.OpenMonth)
	}
	wantList(t, "Japan's money", a.money(holiday), "2027-01-25 417", "2027-02-10 400")
	wantList(t, "closed months", a.closedMonths(), "2027-01 417 EUR, 0 left", "2027-02 400 EUR, 0 left")
}

// A month closed with nothing is like one that was never closed.
func TestCloseMonthWithNothing(t *testing.T) {
	expect := func(name string, p goalplanning.Plan) {
		t.Helper()
		g := goalsNamed(t, p, "Japan", "Kitchen")[0]
		if p.OpenMonth != "2027-02" || g.MonthsLeft != 11 {
			t.Errorf("%s: %s is open, with %d months left", name, p.OpenMonth, g.MonthsLeft)
		}
		wantNumber(t, name+": need", &g.MonthlyNeed, 454.55)
	}
	a, holiday, _ := sarah(t)
	a.atDay("2027-01-25")
	r := a.tryClose("2027-01", closing(0, map[string]any{"transfersDone": false, "spendingNormal": false}))
	expectStatus(t, r, http.StatusOK, `"logged":[],"unallocated":0,`)
	var closed goalplanning.ClosedMonth
	r.JSON(t, &closed)
	expect("closed", closed.Plan)
	wantList(t, "money", a.money(holiday))
	var transfers, normal, known bool
	var at time.Time
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT transfers_done, spending_normal, yearly_costs_known, closed_at
		FROM money_plan_months WHERE user_id = $1`, a.user).Scan(&transfers, &normal, &known, &at); err != nil {
		t.Fatal(err)
	}
	if transfers || normal || !known || !at.Equal(*a.now.Load()) {
		t.Errorf("stored %v, %v, %v at %v", transfers, normal, known, at)
	}

	unclosed, _, _ := sarah(t)
	unclosed.atDay("2027-02-08")
	expect("not closed", unclosed.plan())
}

// Money for a month is dated in it.
func TestCloseMonthDatesItsMoney(t *testing.T) {
	for day, want := range map[string]string{
		"2027-01-01": "2027-01-01", "2027-01-25": "2027-01-25", "2027-01-31": "2027-01-31",
		"2027-02-01": "2027-01-31", "2027-02-07": "2027-01-31",
	} {
		a, holiday, _ := sarah(t)
		a.atDay(day)
		a.close("2027-01", 417)
		wantList(t, "closed on "+day, a.money(holiday), want+" 417")
		var at time.Time
		if err := a.Deps.DB.QueryRow(context.Background(), `SELECT created_at FROM financial_goal_contributions`).Scan(&at); err != nil || !at.Equal(*a.now.Load()) {
			t.Errorf("closed on %s: recorded at %v, %v", day, at, err)
		}
	}
}

func TestCloseMonthTwice(t *testing.T) {
	a, holiday, _ := sarah(t)
	a.atDay("2027-01-25")
	a.close("2027-01", 417)
	expectStatus(t, a.tryClose("2027-01", closing(417)), http.StatusConflict, closedAlready)
	wantList(t, "money", a.money(holiday), "2027-01-25 417")
}

// closedAlready tells a client that lost the first answer that it worked.
const closedAlready = "2027-01 is closed already, with the amount you confirmed then. Load the plan again."

// Only a month that was closed is called closed, not one that was skipped.
func TestCloseMonthInThePast(t *testing.T) {
	a, _, _ := sarah(t)
	a.atDay("2027-01-25")
	a.close("2027-01", 417)
	a.atDay("2027-06-20")
	const onJune = "The plan is on 2027-06 now. Load it again."
	expect := func() {
		t.Helper()
		for month, reason := range map[string]string{"2026-12": onJune, "2027-01": closedAlready, "2027-02": onJune} {
			expectStatus(t, a.tryClose(month, closing(417)), http.StatusConflict, reason)
		}
	}
	expect()
	a.close("2027-06", 417)
	a.atDay("2027-07-02")
	expectStatus(t, a.tryClose("2027-02", closing(417)), http.StatusConflict, "The plan is on 2027-07 now. Load it again.")
	expectStatus(t, a.tryClose("2027-01", closing(417)), http.StatusConflict, closedAlready)
}

func TestCloseMonthAtTheSameTime(t *testing.T) {
	// With the stored rates, which are read from the database as well.
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newPlanAPIWith(t, nil)
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	holiday := a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	a.atDay("2027-01-25")
	// Those that wait for the lock must not keep the one that has it from its
	// next query, so there are more of them than connections.
	requests := max(8, int(a.Deps.DB.Config().MaxConns)+1)
	statuses := make([]int, requests)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Go(func() { statuses[i] = a.tryClose("2027-01", closing(417)).Status })
	}
	wg.Wait()
	slices.Sort(statuses)
	want := append([]int{http.StatusOK}, slices.Repeat([]int{http.StatusConflict}, requests-1)...)
	if !slices.Equal(statuses, want) {
		t.Errorf("statuses %v, want one 200", statuses)
	}
	wantList(t, "money", a.money(holiday), "2027-01-25 417")
	wantList(t, "closed months", a.closedMonths(), "2027-01 417 EUR, 0 left")
	if n := a.checks.Load(); n != 1 {
		t.Errorf("%d achievement checks, want 1", n)
	}
}

func TestCloseMonthRefused(t *testing.T) {
	a, _, _ := sarah(t)
	before := a.fingerprints()
	expectStatus(t, a.tryClose("2027-01", closing(417)), http.StatusConflict, "2027-01 has not started yet. Close it from its first day on.")
	a.atDay("2027-01-25")
	for name, tc := range map[string]struct {
		month  string
		body   map[string]any
		status int
		reason string
	}{
		"the month before": {"2026-12", closing(417), 409, "The plan is on 2027-01 now. Load it again."},
		"the month after":  {"2027-02", closing(417), 409, "The plan is on 2027-01 now. Load it again."},
		"another currency": {"2027-01", closing(417, map[string]any{"currency": "USD"}), 409, "The plan is now in EUR. Load it again before closing the month."},
		"not a month":      {"2027-1", closing(417), 422, "Write the month like 2027-01"},
		"a day":            {"2027-01-25", closing(417), 422, "Write the month like 2027-01"},
		"less than 0":      {"2027-01", closing(-1), 422, "The amount is out of range"},
		"too much":         {"2027-01", closing(1.1e12), 422, "The amount is out of range"},
		"no transfers":     {"2027-01", closing(417, map[string]any{"transfersDone": nil}), 400, "transfersDone"},
		"no spending":      {"2027-01", closing(417, map[string]any{"spendingNormal": nil}), 400, "spendingNormal"},
		"no yearly costs":  {"2027-01", closing(417, map[string]any{"yearlyCostsKnown": nil}), 400, "yearlyCostsKnown"},
		"no amount":        {"2027-01", closing(417, map[string]any{"amount": nil}), 400, "amount"},
		"no currency":      {"2027-01", closing(417, map[string]any{"currency": nil}), 400, "currency"},
	} {
		t.Run(name, func(t *testing.T) {
			expectStatus(t, a.tryClose(tc.month, tc.body), tc.status, tc.reason)
		})
	}
	a.expectNothingWritten(before)
	if n := a.checks.Load(); n != 0 {
		t.Errorf("%d achievement checks for months that stay open", n)
	}
}

func TestCloseMonthNeedsSettings(t *testing.T) {
	a := newPlanAPI(t, "")
	a.atDay("2027-01-25")
	for _, month := range []string{"2027-01", "2027-02"} {
		expectStatus(t, a.tryClose(month, closing(417)), http.StatusConflict, "Save the settings of the plan before you close a month.")
	}
	wantList(t, "closed months", a.closedMonths())
}

// changingQuotes changes something else while a plan waits for its quotes.
type changingQuotes struct {
	stubQuotes
	change func()
}

func (q *changingQuotes) Quote(ctx context.Context, symbol string) (marketdata.QuoteResponse, error) {
	if change := q.change; change != nil {
		q.change = nil
		change()
	}
	return q.stubQuotes.Quote(ctx, symbol)
}

func TestCloseMonthWhileThePlanChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(a *planAPI)
		reason string
	}{
		"another currency": {func(a *planAPI) {
			a.exec(`UPDATE money_plan_settings SET currency = 'USD' WHERE user_id = $1`, a.user)
		}, "The plan is now in USD."},
		"another first month": {func(a *planAPI) {
			a.exec(`UPDATE money_plan_settings SET first_month = '2027-02-01' WHERE user_id = $1`, a.user)
		}, "The plan is on 2027-02 now."},
		"closed elsewhere": {func(a *planAPI) {
			a.exec(`INSERT INTO money_plan_months (user_id, month, transfers_done, spending_normal, yearly_costs_known, amount, currency, unallocated)
				VALUES ($1, '2027-01-01', true, true, true, 5, 'EUR', 5)`, a.user)
		}, closedAlready},
		"too late": {func(a *planAPI) { a.atDay("2027-02-08") }, "The plan is on 2027-02 now."},
	} {
		t.Run(name, func(t *testing.T) {
			quotes := &changingQuotes{stubQuotes: stubQuotes{"VWCE": 150}}
			a := newPlanAPIQuoting(t, quotes, fx.Static(nil))
			a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
			world := a.list("World", "EUR")
			a.holding(world, "VWCE", "EUR")
			goal := a.invested("Retirement", 100, world)
			a.atDay("2027-02-03")
			quotes.change = func() { tc.change(a) }
			expectStatus(t, a.tryClose("2027-01", closing(400)), http.StatusConflict, tc.reason)
			wantList(t, "money", a.money(goal))
		})
	}
}

// A goal that is deleted during a close is the only fault of the contributions
// that loading the plan again helps with.
func TestCloseMonthThatCannotBeLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		change string
		status int
		reason string
	}{
		"the goal is deleted": {`DELETE FROM financial_goals`, http.StatusConflict, "A goal was deleted in the meantime. Load the plan again."},
		"another fault": {
			`ALTER TABLE financial_goal_contributions ADD CONSTRAINT small CHECK (amount < 1)`, http.StatusInternalServerError, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			quotes := &changingQuotes{stubQuotes: stubQuotes{"VWCE": 150}}
			a := newPlanAPIQuoting(t, quotes, fx.Static(nil))
			a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
			world := a.list("World", "EUR")
			a.holding(world, "VWCE", "EUR")
			a.invested("Retirement", 100, world)
			a.atDay("2027-01-25")
			quotes.change = func() { a.exec(tc.change) }
			expectStatus(t, a.tryClose("2027-01", closing(400)), tc.status, tc.reason)
			wantList(t, "closed months", a.closedMonths())
			var contributions int
			if err := a.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM financial_goal_contributions`).Scan(&contributions); err != nil || contributions != 0 {
				t.Errorf("%d contributions, %v", contributions, err)
			}
			if n := a.checks.Load(); n != 0 {
				t.Errorf("%d achievement checks", n)
			}
		})
	}
}

// The split needs the goals and the amount, not what is left in a month.
func TestCloseMonthWithUnknownMoney(t *testing.T) {
	a := newPlanAPI(t, "")
	a.save(map[string]any{})
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	a.atDay("2027-01-25")
	closed := a.close("2027-01", 417)
	wantLogged(t, closed, "Japan 417 EUR")
	if closed.Plan.Available != nil {
		t.Errorf("available %v", *closed.Plan.Available)
	}
}

func TestCloseMonthSplits(t *testing.T) {
	type goal struct {
		name   string
		body   map[string]any
		logged float64 // already, in January
	}
	savings := func(name, date string, target, starting, logged float64) goal {
		return goal{name, by(date, savingsBody(name, target, starting)), logged}
	}
	card := func(logged float64) goal {
		return goal{"Card", by("2027-12-31", debtBody("Card", 2400, 60, 160)), logged}
	}
	japan := savings("Japan", "2027-12-31", 5000, 0, 0)
	kitchen := savings("Kitchen", "2029-12-31", 20000, 0, 0)
	for name, tc := range map[string]struct {
		sideBySide  bool
		goals       []goal
		amount      float64
		want        []string
		unallocated float64
	}{
		"more than the goal needs":  {false, []goal{japan}, 6000, []string{"Japan 5000 EUR"}, 1000},
		"no goals":                  {false, nil, 500, nil, 500},
		"on to the next goal":       {false, []goal{japan, kitchen}, 5100.55, []string{"Japan 5000 EUR", "Kitchen 100.55 EUR"}, 0},
		"side by side":              {true, []goal{japan, kitchen}, 700, []string{"Japan 300 EUR", "Kitchen 400 EUR"}, 0},
		"part of a cent":            {false, []goal{japan}, 417.004, []string{"Japan 417 EUR"}, 0},
		"only what is still needed": {false, []goal{savings("Bike", "2027-12-31", 5000, 4850, 100)}, 500, []string{"Bike 50 EUR"}, 450},
		"full already":              {false, []goal{savings("Bike", "2027-12-31", 5000, 4850, 200), japan}, 500, []string{"Japan 500 EUR"}, 0},
		// 300 and 400 of 700 in all, as if the 100 had come with the rest.
		"side by side, with money already logged": {true, []goal{savings("Japan", "2027-12-31", 5000, 0, 100), kitchen}, 600, []string{"Japan 200 EUR", "Kitchen 400 EUR"}, 0},
		"a debt's new money":                      {false, []goal{card(0), japan}, 500, []string{"Card 160.03 EUR", "Japan 339.97 EUR"}, 0},
		"the rest of a debt's new money":          {false, []goal{card(100), japan}, 500, []string{"Card 60.03 EUR", "Japan 439.97 EUR"}, 0},
		"a debt's payment was logged already":     {false, []goal{card(200)}, 500, nil, 500},
		"not enough for a debt":                   {false, []goal{card(0), japan}, 100, []string{"Card 100 EUR"}, 0},
		// The last one paid takes the cent that rounding leaves.
		"thirds": {true, []goal{
			savings("One", "2027-12-31", 900, 0, 0), savings("Two", "2027-12-31", 900, 0, 0), savings("Three", "2027-12-31", 900, 0, 0),
		}, 100, []string{"One 33.33 EUR", "Two 33.33 EUR", "Three 33.34 EUR"}, 0},
		"two thirds": {true, []goal{
			savings("One", "2027-12-31", 900, 0, 0), savings("Two", "2027-12-31", 900, 0, 0), savings("Three", "2027-12-31", 900, 0, 0),
		}, 200, []string{"One 66.67 EUR", "Two 66.67 EUR", "Three 66.66 EUR"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			a := newPlanAPI(t, "")
			a.grantPro(a.user)
			settings := map[string]any{"monthlyIncome": 1000, "monthlySpending": 500}
			if tc.sideBySide {
				settings["fundingOrder"] = "side_by_side"
			}
			a.save(settings)
			ids := map[string]string{}
			for i, g := range tc.goals {
				a.at(setUpDay.Add(time.Duration(i) * time.Minute)) // the older one comes first
				ids[g.name] = a.goal(maps.Clone(g.body))
			}
			a.atDay("2027-01-20")
			for _, g := range tc.goals {
				if g.logged > 0 {
					a.logged(ids[g.name], "2027-01-10", g.logged)
				}
			}
			a.atDay("2027-01-25")
			closed := a.close("2027-01", tc.amount)
			wantLogged(t, closed, tc.want...)
			if closed.Unallocated != tc.unallocated {
				t.Errorf("unallocated %v, want %v", closed.Unallocated, tc.unallocated)
			}
			for _, l := range closed.Logged {
				if rows := a.money(l.GoalID); rows[len(rows)-1] != fmt.Sprintf("2027-01-25 %v", l.Amount) {
					t.Errorf("stored %v, answered %v", rows, l.Amount)
				}
			}
			if want := fmt.Sprintf("2027-01 %v EUR, %v left", math.Round(tc.amount*100)/100, tc.unallocated); !slices.Equal(a.closedMonths(), []string{want}) {
				t.Errorf("stored %v, want %s", a.closedMonths(), want)
			}
		})
	}
}

// Money dated in February belongs to February, but the goal has it, so it
// never gets more than it needs.
func TestCloseMonthNextToMoneyOfTheNextOne(t *testing.T) {
	a := entered(t, "", 500)
	bike := a.goal(by("2027-12-31", savingsBody("Bike", 5000, 4850)))
	a.atDay("2027-02-03")
	a.logged(bike, "2027-01-20", 30)
	a.logged(bike, "2027-02-02", 100)
	g := goalsNamed(t, a.plan(), "Bike")[0]
	wantNumber(t, "logged in January", &g.LoggedThisMonth, 30)
	closed := a.close("2027-01", 500)
	wantLogged(t, closed, "Bike 20 EUR")
	wantNumber(t, "unallocated", &closed.Unallocated, 480)
	g = closed.Plan.Goals[0]
	wantNumber(t, "saved in January", &g.SavedAtMonthStart, 4900)
	wantNumber(t, "logged in February", &g.LoggedThisMonth, 100)
}

func TestCloseMonthInOtherCurrencies(t *testing.T) {
	var rates []fx.DailyRate
	for quote, rate := range map[string]string{"USD": "1.25", "JPY": "160"} {
		rates = append(rates, fx.DailyRate{Date: setUpDay.AddDate(0, 0, 26), Quote: quote, Rate: rate})
	}
	for name, tc := range map[string]struct {
		currency            string
		target, amount      float64
		logged, unallocated float64
	}{
		"dollars":            {"USD", 1000, 80, 100, 0},
		"dollars, filled up": {"USD", 1000, 1000, 1000, 200},
		"yen have no cents":  {"JPY", 100_000, 10.01, 1602, 0},
		"no rate":            {"SEK", 1000, 80, 0, 80},
	} {
		t.Run(name, func(t *testing.T) {
			a := newPlanAPIWith(t, fx.Static(rates))
			a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
			body := by("2027-12-31", savingsBody("Trip", tc.target, 0))
			body["baseCurrency"] = tc.currency
			id := a.goal(body)
			a.atDay("2027-01-25")
			closed := a.close("2027-01", tc.amount)
			wantNumber(t, "unallocated", &closed.Unallocated, tc.unallocated)
			if tc.logged == 0 {
				wantLogged(t, closed)
				wantList(t, "money", a.money(id))
				return
			}
			wantLogged(t, closed, fmt.Sprintf("Trip %v %s", tc.logged, tc.currency))
			wantList(t, "money", a.money(id), fmt.Sprintf("2027-01-25 %v", tc.logged))
		})
	}
}

// A forint is less than half a cent, so in whole cents one is missing.
func TestCloseMonthReachesAGoalInSmallMoney(t *testing.T) {
	a := newPlanAPIWith(t, fx.Static([]fx.DailyRate{{Date: setUpDay.AddDate(0, 0, 26), Quote: "HUF", Rate: "400"}}))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	body := by("2027-12-31", savingsBody("Budapest", 1_000_001, 0))
	body["baseCurrency"] = "HUF"
	id := a.goal(body)
	a.atDay("2027-01-25")
	closed := a.close("2027-01", 9000)
	wantLogged(t, closed, "Budapest 1.000001e+06 HUF")
	wantNumber(t, "unallocated", &closed.Unallocated, 6500)
	if !closed.Plan.Goals[0].Complete {
		t.Error("the plan does not call the goal complete")
	}
	if p := a.progress(a.token, id); p.CurrentValue < p.TargetAmount || p.PercentComplete != 1 {
		t.Errorf("progress %v of %v, %v", p.CurrentValue, p.TargetAmount, p.PercentComplete)
	}
}

// In yen there is nothing smaller than one.
func TestCloseMonthOfAPlanInYen(t *testing.T) {
	a := newPlanAPI(t, "")
	a.grantPro(a.user)
	a.exec(`INSERT INTO money_plan_settings (user_id, currency, first_month, funding_order) VALUES ($1, 'JPY', '2027-01-01', 'side_by_side')`, a.user)
	for i, name := range []string{"One", "Two", "Three"} {
		a.at(setUpDay.Add(time.Duration(i) * time.Minute))
		body := by("2027-12-31", savingsBody(name, 90_000, 0))
		body["baseCurrency"] = "JPY"
		a.goal(body)
	}
	a.atDay("2027-01-25")
	r := a.tryClose("2027-01", closing(1000, map[string]any{"currency": "JPY"}))
	expectStatus(t, r, http.StatusOK, "")
	var closed goalplanning.ClosedMonth
	r.JSON(t, &closed)
	wantLogged(t, closed, "One 333 JPY", "Two 333 JPY", "Three 334 JPY")
}

// The next month starts where the plan said it would: with a month of interest,
// the minimum payment and the money of the close.
func TestCloseMonthOfADebt(t *testing.T) {
	for _, tc := range []struct {
		given, closed string
		january       float64 // what was owed when it began
	}{
		{"2026-12-30", "2027-01-25", 2400},
		{"2026-12-30", "2027-02-03", 2400},
		{"2027-01-05", "2027-01-25", 2400},
		{"2027-01-05", "2027-02-03", 2400},
		// After the 15th the balance has the payment of January behind it.
		{"2027-01-20", "2027-01-25", (2400 + 60) / 1.015},
		{"2027-01-20", "2027-02-03", (2400 + 60) / 1.015},
	} {
		t.Run("given "+tc.given+", closed "+tc.closed, func(t *testing.T) {
			a := entered(t, "", 500)
			a.atDay(tc.given)
			a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
			a.atDay(tc.closed)
			january := a.cardAtMonthStart("2027-01")
			wantNumber(t, "balance in January", &january.Debt.Balance, tc.january)
			need := tc.january*0.015/(1-math.Pow(1.015, -12)) - 60
			closed := a.close("2027-01", 500)
			wantLogged(t, closed, fmt.Sprintf("Card %v EUR", math.Round(need*100)/100))
			wantNumber(t, "unallocated", &closed.Unallocated, 500-math.Round(need*100)/100)
			february := a.cardAtMonthStart("2027-02")
			if want := tc.january*1.015 - 60 - need; math.Abs(february.Debt.Balance-want) > 0.01 {
				t.Errorf("balance in February %v, want %v", february.Debt.Balance, want)
			}
			if math.Abs(february.MonthlyNeed-need) > 0.01 {
				t.Errorf("need in February %v, want the %v of January", february.MonthlyNeed, need)
			}
		})
	}
}

// A balance has everything in it that was logged before it was given. So a debt
// is corrected after the close, and the money of the close counts once.
func TestCloseMonthThenCorrectTheBalance(t *testing.T) {
	a := entered(t, "", 500)
	a.atDay("2027-01-05")
	body := by("2027-12-31", debtBody("Card", 2400, 60, 160))
	id := a.goal(body)
	a.atDay("2027-02-03")
	wantLogged(t, a.close("2027-01", 160), "Card 160 EUR")
	// Interest and minimum of January are not in the estimate of 2240 yet.
	p := a.progress(a.token, id)
	wantNumber(t, "paid off before the correction", &p.CurrentValue, 2400-2240)

	a.at(a.now.Load().Add(time.Minute))
	const february = 2400*1.015 - 60 - 160 // 2216
	body["debtBalance"] = february
	a.put(a.token, id, body)
	wantNumber(t, "balance in February", &a.cardAtMonthStart("2027-02").Debt.Balance, february)
	p = a.progress(a.token, id)
	wantNumber(t, "paid off", &p.CurrentValue, 2400-february)
	wantProjected(t, p, "2027-02", 2400-february)
}

func TestCloseMonthOfAnInvestedGoal(t *testing.T) {
	a := entered(t, "", 500)
	world := a.list("World", "EUR")
	a.holding(world, "VWCE", "EUR")
	goal := a.invested("Retirement", 100, world)
	a.atDay("2027-01-25")
	before := goalsNamed(t, a.plan(), "Retirement")[0]
	cents := func(v float64) float64 { return math.Round(v*100) / 100 }
	need := cents(before.MonthlyNeed)
	if !(need > 60) {
		t.Fatalf("need %v", need)
	}
	// What was logged is part of this month's payment.
	a.logged(goal, "2027-01-10", 50)
	closed := a.close("2027-01", 100_000)
	wantLogged(t, closed, fmt.Sprintf("Retirement %v EUR", cents(need-50)))
	wantNumber(t, "unallocated", &closed.Unallocated, 100_000-need+50)
	wantNumber(t, "value", &closed.Plan.Goals[0].SavedAtMonthStart, before.SavedAtMonthStart)
}

func TestCloseMonthChecksAchievementsOnce(t *testing.T) {
	a, _, _ := sarah(t)
	a.atDay("2027-01-25")
	closed := a.close("2027-01", 5100)
	if n := a.checks.Load(); len(closed.Logged) != 2 || n != 1 {
		t.Errorf("%d achievement checks for %d contributions, want 1 for 2", n, len(closed.Logged))
	}
}

// What a client reads, field by field.
func TestClosedMonthAsJSON(t *testing.T) {
	a, holiday, _ := sarah(t)
	a.atDay("2027-01-25")
	r := a.tryClose("2027-01", closing(417))
	expectStatus(t, r, http.StatusOK, `{"month":"2027-01","logged":[{"goalId":"`+holiday+`","amount":417,"currency":"EUR"}],"unallocated":0,"plan":{`)
	var raw struct{ Plan json.RawMessage }
	r.JSON(t, &raw)
	if plan := a.Do(http.MethodGet, planPath, a.token, nil); string(raw.Plan) != string(plan.Body) {
		t.Errorf("the plan in the answer = %s, want %s", raw.Plan, plan.Body)
	}
}

func TestDeletingAUserEmptiesThePlan(t *testing.T) {
	a, _, _ := sarah(t)
	stranger, strangerToken := a.env.user("stranger")
	a.atDay("2027-01-25")
	for _, token := range []string{strangerToken, a.token} {
		a.token = token
		a.save(map[string]any{})
		expectStatus(t, a.Do(http.MethodPost, "/v1/yearly-costs", a.token,
			map[string]any{"name": "Insurance", "amount": 600, "currency": "EUR", "month": 3}), http.StatusOK, "")
		month := a.plan().OpenMonth
		if token == strangerToken {
			a.exec(`UPDATE money_plan_settings SET first_month = '2027-01-01' WHERE user_id = $1`, stranger)
			month = "2027-01"
		}
		a.close(month, 417)
	}
	rows := func(table string) (own, others int) {
		t.Helper()
		if err := a.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE user_id = $1), count(*) FILTER (WHERE user_id = $2) FROM `+table,
			a.user, stranger).Scan(&own, &others); err != nil {
			t.Fatal(err)
		}
		return own, others
	}
	tables := []string{"money_plan_settings", "yearly_costs", "money_plan_months"}
	for _, table := range tables {
		if own, others := rows(table); own != 1 || others != 1 {
			t.Fatalf("%s: %d and %d rows, want 1 each", table, own, others)
		}
	}
	a.exec(`DELETE FROM users WHERE id = $1`, a.user)
	for _, table := range tables {
		if own, others := rows(table); own != 0 || others != 1 {
			t.Errorf("%s: %d rows of the deleted user and %d of another, want 0 and 1", table, own, others)
		}
	}
}
