package goalplanning_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (a *planAPI) goalPath(id string) string { return "/v1/financial-goals/" + id }

// suggested stores a suggestion for a goal, made now.
func (a *planAPI) suggested(goalID, kind, status string) {
	a.t.Helper()
	a.exec(`INSERT INTO financial_goal_suggestions (id, goal_id, user_id, kind, title, explanation, status, created_at)
		VALUES ($1, $2, $3, $4, 'Stored', 'Stored', $5, $6)`, uuid.New(), uuid.MustParse(goalID), a.user, kind, status, *a.now.Load())
}

// stored is the suggestions of a goal as "kind status", sorted.
func (a *planAPI) stored(goalID string) []string {
	a.t.Helper()
	rows, err := a.Deps.DB.Query(context.Background(),
		`SELECT kind || ' ' || status FROM financial_goal_suggestions WHERE goal_id = $1 ORDER BY 1`, uuid.MustParse(goalID))
	if err != nil {
		a.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		a.t.Fatal(err)
	}
	return out
}

// The amount a converted goal starts from is that of the day it was converted.
func TestPlannedLineStartsWhenAGoalBecomesSavings(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.goal(goalBody("Fund", a.portfolio(a.user, "Main"), 0, 0))
	a.atDay("2027-03-10")
	a.put(a.token, id, by("2027-12-31", savingsBody("Fund", 5000, 1200)))

	p := a.progress(a.token, id)
	wantNumber(t, "planned on the day", &p.PlannedValueToday, 1200)
	if len(p.Trajectory) != 10 || p.Trajectory[0].Date != "2027-03-10" || p.Trajectory[0].PlannedValue != 1200 || p.Trajectory[9].Date != "2027-12-10" {
		t.Errorf("the line %+v", p.Trajectory)
	}
	a.atDay("2027-05-20")
	p = a.progress(a.token, id)
	wantNumber(t, "planned two months on", &p.PlannedValueToday, 1200+2*417)
	wantNumber(t, "planned at the end", &p.Trajectory[9].PlannedValue, 1200+9*417)
}

func TestKindChangeDeletesProposedSuggestions(t *testing.T) {
	a := newPlanAPI(t, "")
	main := a.portfolio(a.user, "Main")
	body := goalBody("Fund", main, 0, 0)
	id := a.goal(body)
	other := a.goal(savingsBody("Japan", 5000, 0))
	a.suggested(other, "extend_target_date", "proposed")
	a.suggested(id, "rebalance_allocation", "proposed")
	a.suggested(id, "increase_contribution", "accepted")
	a.suggested(id, "extend_target_date", "dismissed")

	a.put(a.token, id, body)
	wantList(t, "after an edit", a.stored(id), "extend_target_date dismissed", "increase_contribution accepted", "rebalance_allocation proposed")

	a.put(a.token, id, savingsBody("Fund", 5000, 1200))
	wantList(t, "after a change of kind", a.stored(id), "extend_target_date dismissed", "increase_contribution accepted")
	wantList(t, "another goal", a.stored(other), "extend_target_date proposed")

	// A change that is not stored deletes nothing.
	a.suggested(id, "extend_target_date", "proposed")
	a.exec(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	a.exec(`CREATE TRIGGER refuse BEFORE INSERT ON financial_goal_portfolio_allocations FOR EACH ROW EXECUTE FUNCTION refuse()`)
	body["kind"] = "invest"
	expectStatus(t, a.Do(http.MethodPut, a.goalPath(id), a.token, body), http.StatusInternalServerError, "")
	wantList(t, "after a change that failed", a.stored(id), "extend_target_date dismissed", "extend_target_date proposed", "increase_contribution accepted")
}

func TestWhatIfReturnOfSavings(t *testing.T) {
	a := newPlanAPI(t, "")
	a.grantPro(a.user)
	savings := savingsBody("Japan", 5000, 1000)
	savings["expectedAnnualReturn"] = 0.02
	saving, debt := a.goal(savings), a.goal(debtBody("Card", 2400, 60, 160))
	invested := a.goal(goalBody("Fund", a.portfolio(a.user, "Main"), 0, 0)) // at 6%
	for _, tc := range []struct {
		goal string
		rate float64
		want int
	}{
		{saving, 0, 200},
		{saving, 0.05, 200},
		{saving, 0.10, 200},
		{saving, 0.101, 400},
		{saving, -0.01, 400},
		{debt, 0.01, 200},
		{debt, 0.05, 400},
		{invested, 0.07, 200},
		{invested, 0.10, 400},
	} {
		r := a.Do(http.MethodPost, a.goalPath(tc.goal)+"/what-if", a.token, map[string]any{"expectedAnnualReturn": tc.rate})
		if r.Status != tc.want {
			t.Errorf("a return of %v: %d, want %d: %s", tc.rate, r.Status, tc.want, r.Body)
		}
	}
}

const neverClears = "The monthly payment doesn't cover the interest, so this debt never clears."

func TestDebtThatNeverClearsSaysWhy(t *testing.T) {
	a := newPlanAPI(t, "")
	a.grantPro(a.user)
	withoutInterest := debtBody("Loan", 2400, 0, 0)
	withoutInterest["debtAnnualRate"] = 0
	for name, tc := range map[string]struct {
		body map[string]any
		want []string
	}{
		"less than the interest":               {debtBody("Card", 2400, 30, 0), []string{neverClears}},
		"the interest":                         {debtBody("Card", 2400, 30, 6), []string{neverClears}},
		"more than the interest":               {debtBody("Card", 2400, 30, 7), nil},
		"hardly more, for more than a century": {debtBody("Card", 2400, 36.000_000_01, 0), nil},
		"nothing, without interest":            {withoutInterest, nil},
		"nothing left to pay":                  {with(debtBody("Card", 2400, 30, 0), "debtBalance", 0), nil},
	} {
		t.Run(name, func(t *testing.T) {
			wantList(t, "warnings", a.progress(a.token, a.goal(tc.body)).Warnings, tc.want...)
		})
	}
}

// with is body with one field changed.
func with(body map[string]any, field string, value any) map[string]any {
	body[field] = value
	return body
}
