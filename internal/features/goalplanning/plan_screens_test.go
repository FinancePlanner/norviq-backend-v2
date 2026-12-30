package goalplanning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/goalplanning"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/inbox"
	"norviq-api/internal/server"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// queryLog counts the queries of an app, in total and by name.
type queryLog struct {
	mu     sync.Mutex
	counts map[string]int
	total  int
	before func(name string) // called before a query runs, if set
}

var queryName = regexp.MustCompile(`-- name: (\w+)`)

func (l *queryLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	name := ""
	if m := queryName.FindStringSubmatch(q.SQL); m != nil {
		name = m[1]
	}
	l.mu.Lock()
	l.total++
	if name != "" {
		l.counts[name]++
	}
	before := l.before
	l.mu.Unlock()
	if before != nil {
		before(name)
	}
	return ctx
}

func (l *queryLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// during is the number of queries of fn, in total and by name.
func (l *queryLog) during(fn func()) (total int, counts map[string]int) {
	l.mu.Lock()
	l.total, l.counts = 0, map[string]int{}
	l.mu.Unlock()
	fn()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, l.counts
}

// newLoggedPlanAPI is newPlanAPI with a log of its queries.
func newLoggedPlanAPI(t *testing.T) (*planAPI, *queryLog) {
	t.Helper()
	log := &queryLog{counts: map[string]int{}}
	return newPlanAPIQuoting(t, stubQuotes{"VWCE": 150}, euroInDollars(""), func(d *server.Deps) {
		cfg := d.DB.Config().Copy()
		cfg.ConnConfig.Tracer = log
		pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		d.DB = pool
	}), log
}

func (a *planAPI) overview() goalplanning.Overview {
	a.t.Helper()
	r := a.Do(http.MethodGet, "/v1/financial-goals/overview", a.token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	var o goalplanning.Overview
	r.JSON(a.t, &o)
	return o
}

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

// inboxLog is the messages the daily job sends.
type inboxLog struct{ messages []inbox.Message }

func (l *inboxLog) PublishAndPush(_ context.Context, m inbox.Message) (inbox.Event, error) {
	l.messages = append(l.messages, m)
	return inbox.Event{}, nil
}

func (l *inboxLog) titles() []string {
	out := []string{}
	for i := range l.messages {
		out = append(out, l.messages[i].Title)
	}
	return out
}

// runJob is a run of the daily job at the time of a.
func (a *planAPI) runJob(ctx context.Context) (*inboxLog, error) {
	a.t.Helper()
	log := &inboxLog{}
	return log, goalplanning.RunDailyJob(ctx, a.Deps, a.feature, log)
}

func (a *planAPI) mustRunJob() *inboxLog {
	a.t.Helper()
	log, err := a.runJob(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	return log
}

// snapshot is what the last run of the daily job stored for a goal.
func (a *planAPI) snapshot(goalID string) (state string, projected float64) {
	a.t.Helper()
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT drift_state, projected_value FROM financial_goal_progress_snapshots
		WHERE goal_id = $1 ORDER BY calculated_at DESC LIMIT 1`, uuid.MustParse(goalID)).Scan(&state, &projected); err != nil {
		a.t.Fatal(err)
	}
	return state, projected
}

func (a *planAPI) suggestions(goalID string) []goalplanning.Suggestion {
	a.t.Helper()
	r := a.Do(http.MethodGet, a.goalPath(goalID)+"/suggestions", a.token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	var out []goalplanning.Suggestion
	r.JSON(a.t, &out)
	return out
}

func kindsOf(suggestions []goalplanning.Suggestion) []string {
	out := []string{}
	for i := range suggestions {
		out = append(out, suggestions[i].Kind)
	}
	return out
}

func (a *planAPI) whatIf(goalID string, body map[string]any) goalplanning.WhatIfResponse {
	a.t.Helper()
	r := a.Do(http.MethodPost, a.goalPath(goalID)+"/what-if", a.token, body)
	expectStatus(a.t, r, http.StatusOK, "")
	var out goalplanning.WhatIfResponse
	r.JSON(a.t, &out)
	return out
}

// body is an answer as it is sent.
func (a *planAPI) body(path string) string {
	a.t.Helper()
	r := a.Do(http.MethodGet, path, a.token, nil)
	expectStatus(a.t, r, http.StatusOK, "")
	return string(r.Body)
}

// sarahInJanuary keeps her 514 when December, an expensive month, counts too.
func sarahInJanuary(t *testing.T) (a *planAPI, holiday, kitchen string) {
	t.Helper()
	a, holiday, kitchen = sarah(t)
	a.save(map[string]any{"monthlyIncome": 3260, "monthlySpending": 2746})
	return a, holiday, kitchen
}

const overviewPath = "/v1/financial-goals/overview"

// pointOf is the point of a line in month, or fails.
func pointOf(t *testing.T, p goalplanning.Progress, month string) goalplanning.TrajectoryPoint {
	t.Helper()
	for _, point := range p.Trajectory {
		if strings.HasPrefix(point.Date, month) {
			return point
		}
	}
	t.Fatalf("no point in %s: %+v", month, p.Trajectory)
	return goalplanning.TrajectoryPoint{}
}

func wantProjected(t *testing.T, p goalplanning.Progress, month string, want float64) {
	t.Helper()
	got := pointOf(t, p, month).ProjectedValue
	wantNumber(t, "projected in "+month, &got, want)
}

func wantState(t *testing.T, name string, p goalplanning.Progress, state, completion, months string) {
	t.Helper()
	if p.DriftState != state {
		t.Errorf("%s is %s, want %s", name, p.DriftState, state)
	}
	wantText(t, name+" completes", p.ProjectedCompletionDate, completion)
	wantText(t, name+" is late by", p.DriftMonths, months)
}

// expectAgreement compares the overview, /progress and the plan.
func (a *planAPI) expectAgreement() {
	a.t.Helper()
	screens := map[string]goalplanning.Progress{}
	items := a.overview().Items
	for i := range items {
		screens[items[i].ID] = items[i].Progress
	}
	today, compared, goals := a.now.Load().Format(time.DateOnly), 0, a.plan().Goals
	for i := range goals {
		g := &goals[i]
		p := screens[g.ID]
		if single := a.progress(a.token, g.ID); fmt.Sprint(single.DriftState, text(single.DriftMonths), text(single.ProjectedCompletionDate), single.ProjectedValueAtTarget) !=
			fmt.Sprint(p.DriftState, text(p.DriftMonths), text(p.ProjectedCompletionDate), p.ProjectedValueAtTarget) {
			a.t.Errorf("%s: /progress %+v, /overview %+v", g.Name, single, p)
		}
		if g.Kind == "invest" || p.DriftState == "complete" {
			continue
		}
		compared++
		state, completion := "insufficient_data", "null"
		if g.FinishMonth != nil {
			finish, err := time.Parse("2006-01", *g.FinishMonth)
			if err != nil {
				a.t.Fatal(err)
			}
			completion = max(finish.AddDate(0, 1, -1).Format(time.DateOnly), today)
			switch {
			case *g.Late:
				state = "behind"
			case *g.FinishMonth < g.TargetMonth:
				state = "ahead"
			default:
				state = "on_track"
			}
		}
		if p.DriftState != state || text(p.ProjectedCompletionDate) != completion {
			a.t.Errorf("%s: the screens say %s, %s; the plan %s, %s", g.Name, p.DriftState, text(p.ProjectedCompletionDate), state, completion)
		}
		if g.TargetMonth > today[:7] {
			if point := pointOf(a.t, p, g.TargetMonth); p.ProjectedValueAtTarget != point.ProjectedValue {
				a.t.Errorf("%s: %v at its date, and the line has %v", g.Name, p.ProjectedValueAtTarget, point.ProjectedValue)
			}
		}
		expectNoContradiction(a.t, g.Name, p)
		if p.DriftAmount != p.ProjectedValueAtTarget-p.TargetAmount {
			a.t.Errorf("%s: drift %v of %v", g.Name, p.DriftAmount, p.ProjectedValueAtTarget)
		}
	}
	if compared == 0 {
		a.t.Error("no goal was compared")
	}
}

// expectNoContradiction compares the state, the months and the amount of a drift.
func expectNoContradiction(t *testing.T, name string, p goalplanning.Progress) {
	t.Helper()
	months := 0
	if p.DriftMonths != nil {
		months = *p.DriftMonths
	}
	var ok bool
	switch p.DriftState {
	case "behind":
		ok = months > 0 && p.DriftAmount < 0
	case "on_track":
		ok = p.DriftMonths != nil && months == 0 && p.DriftAmount >= 0
	case "ahead":
		ok = months < 0 && p.DriftAmount >= 0
	case "complete":
		ok = p.DriftAmount >= 0
	case "insufficient_data":
		ok = p.DriftMonths == nil && p.DriftAmount < 0
	}
	if !ok {
		t.Errorf("%s: %s by %s months and %v", name, p.DriftState, text(p.DriftMonths), p.DriftAmount)
	}
}

// expectJobAgreement runs the daily job as if it had not run today, and compares
// what it stores with /progress, which expectAgreement compares with the plan.
func (a *planAPI) expectJobAgreement() {
	a.t.Helper()
	a.exec(`DELETE FROM financial_goal_progress_snapshots`)
	a.mustRunJob()
	goals := a.plan().Goals
	for i := range goals {
		g := &goals[i]
		p := a.progress(a.token, g.ID)
		if state, projected := a.snapshot(g.ID); state != p.DriftState || projected != p.ProjectedValueAtTarget {
			a.t.Errorf("%s: the job stored %s, %v; /progress %s, %v", g.Name, state, projected, p.DriftState, p.ProjectedValueAtTarget)
		}
	}
}

func TestOverviewAgreesWithThePlan(t *testing.T) {
	a, holiday, kitchen := sarah(t)
	items := a.overview().Items
	if len(items) != 2 || items[0].ID != holiday || items[1].ID != kitchen {
		t.Fatalf("items %+v", items)
	}
	a.mustRunJob()
	for i, want := range []struct {
		name, state, completion, months string
		atDate                          float64
	}{
		{"Japan", "ahead", "2027-10-31", "-2", 5000},
		{"the kitchen", "behind", "2031-01-31", "13", 36*514 - 5000},
	} {
		for screen, p := range map[string]goalplanning.Progress{"overview": items[i].Progress, "progress": a.progress(a.token, items[i].ID)} {
			wantState(t, screen+": "+want.name, p, want.state, want.completion, want.months)
			wantNumber(t, screen+": "+want.name+" at its date", &p.ProjectedValueAtTarget, want.atDate)
			wantNumber(t, screen+": "+want.name+" misses", &p.DriftAmount, want.atDate-p.TargetAmount)
		}
		state, projected := a.snapshot(items[i].ID)
		if state != want.state {
			t.Errorf("the job says %s is %s, want %s", want.name, state, want.state)
		}
		wantNumber(t, "the job: "+want.name+" at its date", &projected, want.atDate)
	}

	japan := items[0].Progress
	wantProjected(t, japan, "2026-12", 0)
	wantProjected(t, japan, "2027-01", 514)
	wantProjected(t, japan, "2027-09", 9*514)
	if done := pointOf(t, japan, "2027-10").ProjectedValue; done != 5000 {
		t.Errorf("Japan when it is complete: %v", done)
	}
	k := items[1].Progress
	wantProjected(t, k, "2027-09", 0)
	wantProjected(t, k, "2027-10", 140)
	wantProjected(t, k, "2027-11", 654)

	// The line keeps its points, and what was planned.
	alone := a.whatIf(kitchen, map[string]any{}).Baseline
	if len(k.Trajectory) != 37 || len(alone.Trajectory) != 37 {
		t.Fatalf("%d points, %d alone", len(k.Trajectory), len(alone.Trajectory))
	}
	for i := range k.Trajectory {
		if k.Trajectory[i].Date != alone.Trajectory[i].Date || k.Trajectory[i].PlannedValue != alone.Trajectory[i].PlannedValue {
			t.Errorf("point %d: %+v, alone %+v", i, k.Trajectory[i], alone.Trajectory[i])
		}
	}
	a.expectAgreement()
}

// The invested goal takes its payment first, the debt has interest, and the
// plan moves with the days, the money and the way it is shared.
func TestScreensAgreeWithThePlanOnAnyDay(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	a.grantPro(a.user)
	main := a.list("Main", "EUR")
	a.holding(main, "VWCE", "EUR")
	a.invested("Fund", 100, main)
	a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	a.goal(by("2028-06-30", savingsBody("Japan", 5000, 0)))
	a.goal(by("2027-02-28", savingsBody("Bike", 400, 0)))
	a.goal(by("2027-04-30", savingsBody("Tent", 80, 0)))
	// In the first days of a month these dates are in the one that is just over.
	a.goal(by("2026-12-31", savingsBody("Gifts", 10, 0)))
	a.goal(by("2027-01-31", savingsBody("Skis", 20, 0)))
	a.goal(by("2027-01-31", savingsBody("Trip", 220, 0)))
	dollars := by("2027-06-30", savingsBody("New York", 3000, 200))
	dollars["baseCurrency"] = "USD"
	a.goal(dollars)
	rate := by("2028-12-31", savingsBody("Deposit", 8000, 500))
	rate["expectedAnnualReturn"] = 0.03
	deposit := a.goal(rate)
	states := map[string]bool{}
	check := func() {
		t.Helper()
		a.expectAgreement()
		a.expectJobAgreement()
		items := a.overview().Items // the invested goal too
		for i := range items {
			expectNoContradiction(t, items[i].Goal.Name, items[i].Progress)
			states[items[i].Progress.DriftState] = true
		}
	}
	for _, order := range []string{"nearest_first", "side_by_side"} {
		a.at(setUpDay)
		a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000, "fundingOrder": order, "firstPaymentMonth": "2027-01"})
		for _, day := range []string{"2026-12-30", "2027-01-02", "2027-01-31", "2027-02-03", "2027-02-08"} {
			a.atDay(day)
			check()
			if t.Failed() {
				t.Fatalf("on %s, %s", day, order)
			}
		}
		a.logged(deposit, "2027-02-08", 300)
		check()
	}
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 900})
	check()
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 1000})
	check()
	if len(states) != 4 {
		t.Errorf("states %v, want all but complete", states)
	}
}

// On 2 January the plan counts January as a payment, and the screens without a
// plan do not.
func TestGoalsThatAreNotOnThePlan(t *testing.T) {
	a := newPlanAPI(t, "")
	a.grantPro(a.user)
	japan := a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0)))
	a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	parked := a.goal(with(by("2027-12-31", savingsBody("Bike", 900, 0)), "status", "paused"))
	leftOut := a.goal(with(by("2027-12-31", savingsBody("New York", 3000, 0)), "baseCurrency", "USD"))
	invested := a.goal(goalBody("Fund", a.portfolio(a.user, "Main"), 0, 0))
	a.atDay("2027-01-02")

	paths := []string{overviewPath}
	for _, id := range []string{japan, parked, leftOut, invested} {
		paths = append(paths, a.goalPath(id)+"/progress")
	}
	read := func() (bodies []string) {
		for _, path := range paths {
			bodies = append(bodies, a.body(path))
		}
		return bodies
	}
	before := read()
	unchanged := func(when string, from int) {
		t.Helper()
		for i, body := range read() {
			if i >= from && body != before[i] {
				t.Errorf("%s: %s\n%s\nwas\n%s", when, paths[i], body, before[i])
			}
		}
	}
	a.save(map[string]any{"firstPaymentMonth": "2027-01", "monthlySpending": 2000})
	unchanged("settings without an income", 0)

	a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000})
	if p := a.plan(); p.OpenMonth != "2027-01" || len(p.LeftOut) != 1 || len(p.Parked) != 1 {
		t.Fatalf("plan %+v", p)
	}
	unchanged("with a plan", 2)
	if a.body(paths[1]) == before[1] {
		t.Error("Japan is on the plan and did not change")
	}
}

func TestMonthsLeftOnTheScreens(t *testing.T) {
	a, japan, _ := sarahInJanuary(t)
	months := func(targetDate string) int {
		t.Helper()
		p := a.whatIf(japan, map[string]any{"targetDate": targetDate, "monthlyContribution": 10}).Scenario
		return int(math.Round(p.ProjectedValueAtTarget / 10))
	}
	a.atDay("2027-01-02")
	wantState(t, "Japan", a.progress(a.token, japan), "ahead", "2027-10-31", "-2")
	if got := a.whatIf(japan, map[string]any{}).Baseline.ProjectedValueAtTarget; got != 12*417 {
		t.Errorf("a what-if's baseline has %v, want 12 payments of 417", got)
	}
	for date, want := range map[string]int{"2027-12-31": 12, "2028-01-01": 13, "2027-01-31": 1} {
		if got := months(date); got != want {
			t.Errorf("%d payments to %s, want %d", got, date, want)
		}
	}
	a.atDay("2027-02-03") // January is still open
	if got := months("2027-12-31"); got != 12 {
		t.Errorf("%d payments in February, want 12", got)
	}

	// Without a plan the running month does not count, unless it is the last.
	b := newPlanAPI(t, "")
	b.atDay("2027-01-02")
	saving := b.goal(by("2027-01-31", savingsBody("Soon", 5000, 1000)))
	debt := b.goal(by("2027-01-31", debtBody("Card", 2400, 60, 160)))
	for _, day := range []string{"2027-01-02", "2027-03-10"} {
		b.atDay(day)
		p := b.progress(b.token, saving)
		wantNumber(t, "savings on "+day, &p.ProjectedValueAtTarget, 1417)
		wantText(t, "savings late on "+day, p.DriftMonths, "9") // ten payments of 417
	}
	b.atDay("2027-01-02")
	p := b.progress(b.token, debt)
	wantNumber(t, "the debt", &p.ProjectedValueAtTarget, 2400-(2400*1.015-220))
	if got := b.whatIf(saving, map[string]any{"targetDate": "2027-12-31"}).Scenario.ProjectedValueAtTarget; got != 1000+11*417 {
		t.Errorf("a year without a plan has %v", got)
	}
}

func TestWhatIfStaysOutsideThePlan(t *testing.T) {
	a, _, kitchen := sarah(t)
	w := a.whatIf(kitchen, map[string]any{"monthlyContribution": 600})
	// 48 months of 417 and 34 of 600, from today.
	wantState(t, "baseline", w.Baseline, "behind", "2030-12-30", "12")
	wantState(t, "scenario", w.Scenario, "ahead", "2029-10-30", "-2")
	wantNumber(t, "the baseline at its date", &w.Baseline.ProjectedValueAtTarget, 36*417)
	wantNumber(t, "the scenario at its date", &w.Scenario.ProjectedValueAtTarget, 36*600)
}

func TestScreensInTheGoalsCurrency(t *testing.T) {
	a := newPlanAPI(t, "1.25")
	id := a.goal(with(by("2027-12-31", savingsBody("New York", 1250, 0)), "baseCurrency", "USD"))
	card := a.goal(with(by("2028-12-31", debtBody("Card", 2400, 60, 0)), "baseCurrency", "USD"))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 800})
	owed := a.plan().Goals[1]
	p := a.progress(a.token, id)
	// The card takes its fixed payment of about 58 dollars first.
	each := (200 - *owed.ThisMonth) * 1.25
	if p.Currency != "USD" || each < 180 || each > 200 {
		t.Fatalf("%v dollars a month: %+v", each, p)
	}
	wantState(t, "New York", p, "ahead", "2027-07-31", "-5")
	wantProjected(t, p, "2027-01", each)
	wantProjected(t, p, "2027-06", 6*each)
	if p.ProjectedValueAtTarget != 1250 || p.DriftAmount != 0 {
		t.Errorf("New York at its date: %v, %v", p.ProjectedValueAtTarget, p.DriftAmount)
	}
	debt := a.progress(a.token, card)
	wantState(t, "the card", debt, "on_track", "2028-12-31", "0")
	wantProjected(t, debt, "2027-01", 2400-(2400*1.015-60-*owed.ThisMonth*1.25))
	wantNumber(t, "the card at its date", &debt.ProjectedValueAtTarget, 2400)
}

func TestScreensWithLoggedMoney(t *testing.T) {
	a, japan, kitchen := sarahInJanuary(t)
	a.atDay("2027-01-10")
	a.logged(japan, "2027-01-10", 600)
	p := a.progress(a.token, japan)
	wantNumber(t, "Japan today", &p.CurrentValue, 600)
	wantState(t, "Japan", p, "ahead", "2027-10-31", "-2")
	wantProjected(t, p, "2027-01", 600)
	wantProjected(t, p, "2027-02", 2*514)
	a.logged(japan, "2027-01-10", 600)
	p = a.progress(a.token, japan)
	wantProjected(t, p, "2027-01", 1200)
	wantProjected(t, p, "2027-02", 1200) // the plan is at 1028
	wantProjected(t, p, "2027-03", 3*514)

	// Money of the month after counts today as well.
	a.atDay("2027-02-03")
	a.logged(kitchen, "2027-02-03", 1000)
	p = a.progress(a.token, kitchen)
	wantProjected(t, p, "2027-02", 1000)
	wantProjected(t, p, "2027-10", 1000)
	a.expectAgreement()

	// Complete today: the plan has nothing to add.
	a.logged(japan, "2027-02-03", 3800)
	p = a.progress(a.token, japan)
	wantState(t, "Japan", p, "complete", "2027-02-03", "-12")
	if got := a.suggestions(japan); len(got) != 0 {
		t.Errorf("suggestions for a complete goal %+v", got)
	}
}

func TestScreensOfADebt(t *testing.T) {
	a := newPlanAPI(t, "")
	card := a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	p := a.progress(a.token, card)
	wantState(t, "a covered card", p, "on_track", "2027-12-31", "0")
	wantProjected(t, p, "2026-12", 0)
	wantProjected(t, p, "2027-01", 2400-2215.97)
	wantNumber(t, "a covered card at its date", &p.ProjectedValueAtTarget, 2400)

	// The minimum alone takes 62 months.
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 1000})
	p = a.progress(a.token, card)
	wantState(t, "a card on its minimum", p, "behind", "2032-02-29", "50")
	balance := 2400.0
	for range 12 {
		balance = balance*1.015 - 60
	}
	wantNumber(t, "a card on its minimum at its date", &p.ProjectedValueAtTarget, 2400-balance)
	wantList(t, "warnings", p.Warnings)

	// Money is short in the plan, which is no fault of the monthly payment.
	a.put(a.token, card, by("2027-12-31", debtBody("Card", 2400, 30, 0)))
	p = a.progress(a.token, card)
	wantState(t, "a card nobody pays", p, "insufficient_data", "null", "null")
	wantNumber(t, "a card nobody pays at its date", &p.ProjectedValueAtTarget, 0)
	wantList(t, "warnings of the plan", p.Warnings)
	wantList(t, "warnings of a what-if", a.whatIf(card, map[string]any{}).Baseline.Warnings, neverClears)
	if got := a.suggestions(card); len(got) != 0 {
		t.Errorf("suggestions %+v", got)
	}
	a.expectAgreement()
}

func TestScreensOfAGoalWhoseDateIsOver(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.goal(by("2027-01-20", savingsBody("Late", 5000, 1000)))
	a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000})
	a.atDay("2027-03-10")
	p := a.progress(a.token, id)
	wantState(t, "the goal", p, "behind", "2027-06-30", "5")
	// Its line ended in January, so it has what is there today.
	wantNumber(t, "the goal at its date", &p.ProjectedValueAtTarget, 1000)
	wantNumber(t, "the goal misses", &p.DriftAmount, -4000)
	got := a.suggestions(id)
	if len(got) != 1 || got[0].Kind != "extend_target_date" || text(got[0].EstimatedMonthsChanged) != "5" || !strings.Contains(got[0].Explanation, "by 5 months") {
		t.Errorf("suggestions %+v", got)
	}
	a.expectAgreement()

	// One payment is enough, and it still comes two months late.
	a.save(map[string]any{"monthlyIncome": 9000, "monthlySpending": 2000})
	wantState(t, "with more money", a.progress(a.token, id), "behind", "2027-03-31", "2")
	a.expectAgreement()
}

// The line of a debt goes down when its interest is more than what is paid.
func TestLineOfADebtThatGrows(t *testing.T) {
	a := newPlanAPI(t, "")
	card := a.goal(by("2027-12-31", with(debtBody("Card", 2400, 10, 160), "debtBalance", 2000)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 1000})
	p := a.progress(a.token, card)
	wantState(t, "the card", p, "insufficient_data", "null", "null")
	wantProjected(t, p, "2026-12", 400)
	wantProjected(t, p, "2027-01", 400-20)
	wantProjected(t, p, "2027-02", 400-20-2020*0.015+10)

	a.atDay("2027-01-10")
	a.logged(card, "2027-01-10", 100)
	p = a.progress(a.token, card)
	wantProjected(t, p, "2027-01", 500)
	wantProjected(t, p, "2027-02", 500)
	a.expectAgreement()
}

// December's payment clears the rest before the plan starts.
func TestScreensOfADebtClearedBeforeThePlan(t *testing.T) {
	a := newPlanAPI(t, "")
	a.atDay("2026-12-10")
	card := a.goal(by("2027-12-31", with(debtBody("Card", 2400, 60, 0), "debtBalance", 40)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	if g := a.plan().Goals[0]; !g.Complete {
		t.Fatalf("goal %+v", g)
	}
	p := a.progress(a.token, card)
	wantNumber(t, "paid off today", &p.CurrentValue, 2360)
	wantState(t, "the card", p, "complete", "2026-12-31", "-12")
	wantNumber(t, "the card at its date", &p.ProjectedValueAtTarget, 2400)
}

// The line of a goal made in the month of its date goes on for one more month.
func TestLineOfAGoalForThisMonth(t *testing.T) {
	a := newPlanAPI(t, "")
	a.atDay("2027-01-10")
	id := a.goal(by("2027-01-31", savingsBody("Soon", 5000, 0)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500, "firstPaymentMonth": "2027-01"})
	p := a.progress(a.token, id)
	if len(p.Trajectory) != 2 {
		t.Fatalf("line %+v", p.Trajectory)
	}
	wantProjected(t, p, "2027-01", 0)
	wantProjected(t, p, "2027-02", 1000)
	wantState(t, "the goal", p, "behind", "2027-10-31", "9")
	wantNumber(t, "the goal at its date", &p.ProjectedValueAtTarget, 500)
	a.expectAgreement()
}

// The point of the running month is what the goal has today, also when it is the
// last one and this month's payment completes the goal.
func TestLineThatEndsThisMonth(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.goal(by("2027-01-31", savingsBody("Soon", 5000, 4600)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	a.atDay("2027-01-10")
	p := a.progress(a.token, id)
	wantState(t, "the goal", p, "on_track", "2027-01-31", "0")
	wantProjected(t, p, "2027-01", 4600)
	wantNumber(t, "the goal at its date", &p.ProjectedValueAtTarget, 5000)
	wantNumber(t, "the goal misses", &p.DriftAmount, 0)
	a.expectAgreement()
}

// The date is in December, and the plan starts in January.
func TestDateBeforeTheFirstPayment(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.goal(by("2026-12-31", savingsBody("Soon", 5000, 4600)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	p := a.progress(a.token, id)
	wantState(t, "the goal", p, "behind", "2027-01-31", "1")
	wantNumber(t, "the goal at its date", &p.ProjectedValueAtTarget, 4600)
	a.expectAgreement()
}

// On 3 January December is still open. A goal that its payment completes is not
// complete yet, so it cannot have been complete in December.
func TestCompletionIsNeverBeforeToday(t *testing.T) {
	a := newPlanAPI(t, "")
	a.atDay("2026-12-10")
	id := a.goal(by("2027-06-30", savingsBody("Bike", 5000, 4800)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500, "firstPaymentMonth": "2026-12"})
	wantState(t, "in December", a.progress(a.token, id), "ahead", "2026-12-31", "-6")
	a.atDay("2027-01-03")
	if p := a.plan(); p.OpenMonth != "2026-12" || text(p.Goals[0].FinishMonth) != "2026-12" {
		t.Fatalf("plan %+v", p)
	}
	wantState(t, "in January", a.progress(a.token, id), "ahead", "2027-01-03", "-6")
	a.expectAgreement()
}

// The date is over, but its month is still open in the plan, or the plan has the
// goal as complete. So it has what it needs at its date.
func TestDateThatIsOverInAnOpenMonth(t *testing.T) {
	a := newPlanAPI(t, "")
	id := a.goal(by("2027-01-31", savingsBody("Soon", 5000, 4600)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	a.atDay("2027-02-03")
	p := a.progress(a.token, id)
	wantState(t, "the goal", p, "on_track", "2027-02-03", "0")
	wantNumber(t, "the goal at its date", &p.ProjectedValueAtTarget, 5000)
	wantNumber(t, "the goal misses", &p.DriftAmount, 0)
	a.expectAgreement()

	// December's payment clears this debt, but it counts from the 10th on.
	b := newPlanAPI(t, "")
	b.atDay("2026-12-10")
	card := b.goal(by("2026-12-31", with(debtBody("Card", 2400, 60, 0), "debtBalance", 40)))
	b.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	b.atDay("2027-01-03")
	p = b.progress(b.token, card)
	wantState(t, "the debt", p, "complete", "2027-01-03", "0")
	wantNumber(t, "the debt misses", &p.DriftAmount, 0)
}

// With the nearest date first, Japan is ahead and the kitchen behind. Paying
// less into Japan would not help anybody.
func TestSuggestionsOnThePlan(t *testing.T) {
	a, japan, kitchen := sarah(t)
	category := a.category(a.user)
	a.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on, category_id, created_at)
		VALUES ($1, $2, 'Dinner', 900, 'fun', '2026-12-20', $3, '2026-12-20')`, uuid.New(), a.user, category)
	body := by("2029-12-31", savingsBody("Kitchen", 20000, 0))
	body["expenseCategoryLinks"] = []any{map[string]any{"id": uuid.NewString(), "categoryId": category.String(), "role": "reduction_candidate"}}
	a.put(a.token, kitchen, body)
	// What was proposed before the plan was set up.
	a.suggested(japan, "reduce_contribution", "proposed")
	a.suggested(kitchen, "increase_contribution", "proposed")
	a.suggested(kitchen, "extend_target_date", "proposed")
	a.suggested(kitchen, "rebalance_allocation", "dismissed")

	if got := a.suggestions(japan); len(got) != 0 {
		t.Errorf("Japan: %+v", got)
	}
	wantList(t, "stored for Japan", a.stored(japan))
	got := a.suggestions(kitchen)
	wantList(t, "the kitchen", kindsOf(got), "reduce_spending", "extend_target_date")
	if len(got) == 2 && (text(got[1].EstimatedMonthsChanged) != "13" || !strings.Contains(got[1].Explanation, "by 13 months") || text(got[0].MonthlyAmount) != "60") {
		t.Errorf("the kitchen: %+v", got)
	}
	stored := a.stored(kitchen)
	wantList(t, "stored for the kitchen", stored, "extend_target_date proposed", "rebalance_allocation dismissed", "reduce_spending proposed")

	// What is stored is shown again, and what is dismissed stays away.
	expectStatus(t, a.Do(http.MethodPost, a.goalPath(kitchen)+"/suggestions/"+got[1].ID+"/dismiss", a.token, nil), http.StatusNoContent, "")
	if again := a.suggestions(kitchen); len(again) != 1 || again[0].ID != got[0].ID {
		t.Errorf("the second time %+v", again)
	}
}

// A kind the user answered is not offered for a week, counted from the day it was
// proposed.
func TestAnsweredSuggestionsStayAway(t *testing.T) {
	for _, onPlan := range []bool{true, false} {
		for _, answer := range []string{"dismiss", "accept"} {
			t.Run(fmt.Sprintf("%s, on the plan: %v", answer, onPlan), func(t *testing.T) {
				a := newPlanAPI(t, "")
				id := a.goal(by("2029-12-31", savingsBody("Kitchen", 20000, 0)))
				kinds := []string{"increase_contribution", "extend_target_date"}
				if onPlan {
					a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 600})
					kinds = kinds[1:]
				}
				got := a.suggestions(id)
				wantList(t, "at first", kindsOf(got), kinds...)
				for i := range got {
					s := &got[i]
					if r := a.Do(http.MethodPost, a.goalPath(id)+"/suggestions/"+s.ID+"/"+answer, a.token, nil); r.Status >= 300 {
						t.Fatalf("%s: %d %s", answer, r.Status, r.Body)
					}
				}
				nothing := func(when string) {
					t.Helper()
					wantList(t, when, kindsOf(a.suggestions(id)))
				}
				nothing("once answered")
				a.mustRunJob()
				nothing("after the job")
				if onPlan {
					a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 700})
					nothing("with another number of months")
				}
				a.at(setUpDay.AddDate(0, 0, 7).Add(-time.Minute))
				nothing("after almost a week")

				r := a.Do(http.MethodGet, a.goalPath(id)+"/adjustment-drafts", a.token, nil)
				expectStatus(t, r, http.StatusOK, "")
				var drafts []goalplanning.AdjustmentDraft
				r.JSON(t, &drafts)
				want := 0
				if answer == "accept" {
					want = len(kinds)
				}
				if len(drafts) != want {
					t.Errorf("%d drafts, want %d", len(drafts), want)
				}
				a.at(setUpDay.AddDate(0, 0, 7))
				wantList(t, "after a week", kindsOf(a.suggestions(id)), kinds...)
			})
		}
	}
}

// What is stored for a goal on the plan fits what the plan does today.
func TestStoredSuggestionsFollowThePlan(t *testing.T) {
	a := newPlanAPI(t, "")
	category := a.category(a.user)
	a.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on, category_id, created_at)
		VALUES ($1, $2, 'Dinner', 900, 'fun', '2026-12-20', $3, '2026-12-20')`, uuid.New(), a.user, category)
	body := by("2029-12-31", savingsBody("Kitchen", 20000, 0))
	body["expenseCategoryLinks"] = []any{map[string]any{"id": uuid.NewString(), "categoryId": category.String(), "role": "reduction_candidate"}}
	id := a.goal(body)
	settings := func(spending int) {
		a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": spending})
	}
	settings(600) // 50 months of 400, and there are 36
	first := a.suggestions(id)
	wantList(t, "at first", kindsOf(first), "reduce_spending", "extend_target_date")
	if again := a.suggestions(id); len(again) != 2 || again[0].ID != first[0].ID || again[1].ID != first[1].ID {
		t.Errorf("without a change %+v, want %+v", again, first)
	}

	settings(500) // 40 months
	second := a.suggestions(id)
	if len(second) != 2 || second[0].ID != first[0].ID || second[1].ID == first[1].ID || text(second[1].EstimatedMonthsChanged) != "4" {
		t.Errorf("with 40 months %+v, before %+v", second, first)
	}
	wantList(t, "stored", a.stored(id), "extend_target_date proposed", "reduce_spending proposed")

	settings(200) // 25 months
	wantState(t, "the kitchen", a.progress(a.token, id), "ahead", "2029-01-31", "-11")
	wantList(t, "when it is ahead", kindsOf(a.suggestions(id)))
	wantList(t, "stored when it is ahead", a.stored(id))
}

// Two requests at once: what the other one stored since this one read is not
// this one's to delete.
func TestSuggestionsOfAnotherRequestStay(t *testing.T) {
	a, log := newLoggedPlanAPI(t)
	id := a.goal(by("2029-12-31", savingsBody("Kitchen", 20000, 0)))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 600})
	a.suggested(id, "reduce_contribution", "proposed")
	var once sync.Once
	log.before = func(name string) {
		if strings.HasPrefix(name, "DeleteProposedSuggestions") {
			once.Do(func() { a.suggested(id, "rebalance_allocation", "proposed") })
		}
	}
	wantList(t, "answer", kindsOf(a.suggestions(id)), "extend_target_date")
	wantList(t, "stored", a.stored(id), "extend_target_date proposed", "rebalance_allocation proposed")
}

func TestDailyJobFollowsThePlan(t *testing.T) {
	a, japan, kitchen := sarahInJanuary(t)
	a.suggested(japan, "reduce_contribution", "proposed")
	var needsAttention []string
	for day := range 3 {
		a.at(setUpDay.AddDate(0, 0, 2+day))
		log := a.mustRunJob()
		for i := range log.messages {
			needsAttention = append(needsAttention, log.messages[i].Title+" "+log.messages[i].DeduplicationKey)
		}
		for id, want := range map[string]string{japan: "ahead", kitchen: "behind"} {
			if state, _ := a.snapshot(id); state != want || a.progress(a.token, id).DriftState != want {
				t.Errorf("day %d: the job stored %s, want %s", day, state, want)
			}
		}
	}
	key := "Kitchen needs attention financial-goal:" + strings.ToUpper(kitchen) + ":drift:behind:2027-01"
	wantList(t, "messages", needsAttention, key, key) // one key, so one message a month
	wantList(t, "stored for Japan", a.stored(japan))
	wantList(t, "stored for the kitchen", a.stored(kitchen), "extend_target_date proposed")
}

func TestDailyJobLoadsAPlanOncePerUser(t *testing.T) {
	a, log := newLoggedPlanAPI(t)
	settings := func(user uuid.UUID) {
		a.exec(`INSERT INTO money_plan_settings (user_id, currency, income_monthly, spending_monthly, extra_monthly, funding_order, first_month, created_at, updated_at)
			VALUES ($1, 'EUR', 3000, 2000, 0, 'nearest_first', '2027-01-01', $2, $2)`, user, setUpDay)
	}
	other, otherToken := a.env.user("other")
	investor, investorToken := a.env.user("investor")
	for _, user := range []uuid.UUID{a.user, other, investor} {
		settings(user)
		a.grantPro(user)
	}
	for i := range 3 {
		a.goal(by("2027-12-31", savingsBody(fmt.Sprint("Goal ", i), 5000, 0)))
		a.create(otherToken, by("2027-12-31", savingsBody(fmt.Sprint("Goal ", i), 5000, 0)))
	}
	a.create(investorToken, goalBody("Fund", a.portfolio(investor, "Main"), 0, 0))

	_, counts := log.during(func() { a.mustRunJob() })
	if counts["GetMoneyPlanSettings"] != 2 || counts["InsertSnapshot"] != 7 {
		t.Errorf("%d plans and %d snapshots, want 2 and 7", counts["GetMoneyPlanSettings"], counts["InsertSnapshot"])
	}
	// Every goal has its snapshot of today.
	if _, counts = log.during(func() { a.mustRunJob() }); counts["GetMoneyPlanSettings"] != 0 {
		t.Errorf("%d plans for no goal", counts["GetMoneyPlanSettings"])
	}
}

func TestOverviewLoadsThePlanOnce(t *testing.T) {
	a, log := newLoggedPlanAPI(t)
	a.grantPro(a.user)
	invested := a.goal(goalBody("Fund", a.portfolio(a.user, "Main"), 0, 0))
	a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000})
	_, counts := log.during(func() {
		a.overview()
		a.progress(a.token, invested)
	})
	if counts["GetMoneyPlanSettings"] != 0 {
		t.Errorf("%d plans for an invested goal", counts["GetMoneyPlanSettings"])
	}
	a.exec(`DELETE FROM financial_goals WHERE id = $1`, uuid.MustParse(invested))

	for i := range 10 {
		a.goal(by("2027-12-31", savingsBody(fmt.Sprint("Goal ", i), 5000, 0)))
	}
	total, counts := log.during(func() { a.overview() })
	if counts["GetMoneyPlanSettings"] != 1 || counts["ListPlanContributions"] != 1 || counts["GetTypicalBudget"] != 0 {
		t.Errorf("queries %v", counts)
	}
	// 73 of them are the goals' own.
	if total > 73+10 {
		t.Errorf("%d queries for 10 goals: %v", total, counts)
	}
	t.Logf("%d queries for 10 goals", total)
}

// brokenRates answer err for every pair once it is set. fail is called first.
type brokenRates struct {
	mu   sync.Mutex
	err  error
	fail func()
}

func (r *brokenRates) Rate(ctx context.Context, from, to string, day time.Time) (fx.Rate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		return euroInDollars("1.25").Rate(ctx, from, to, day)
	}
	if r.fail != nil {
		r.fail()
	}
	return fx.Rate{}, r.err
}

func (r *brokenRates) breakWith(err error, fail func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err, r.fail = err, fail
}

// newBrokenPlanAPI is a user with a plan that needs rates, and what is logged.
func newBrokenPlanAPI(t *testing.T) (a *planAPI, rates *brokenRates, warnings func() int, goals []string) {
	t.Helper()
	rates = &brokenRates{}
	out := &lockedBuffer{}
	a = newPlanAPIQuoting(t, stubQuotes{}, rates, func(d *server.Deps) {
		d.Logger = slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelWarn}))
	})
	goals = []string{
		a.goal(by("2027-12-31", savingsBody("Japan", 5000, 0))),
		a.goal(with(by("2029-12-31", savingsBody("New York", 20000, 0)), "baseCurrency", "USD")),
	}
	a.save(map[string]any{"monthlyIncome": 3000, "monthlySpending": 2000})
	return a, rates, func() int { return strings.Count(out.String(), "money plan") }, goals
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestScreensWithoutAPlanThatFails(t *testing.T) {
	a, rates, warnings, goals := newBrokenPlanAPI(t)
	onPlan := a.progress(a.token, goals[0])
	wantState(t, "Japan", onPlan, "ahead", "2027-05-31", "-7")

	rates.breakWith(errors.New("rates are down"), nil)
	expectStatus(t, a.Do(http.MethodGet, planPath, a.token, nil), http.StatusInternalServerError, "")
	logged := warnings()
	expectLogged := func(what string, want int) {
		t.Helper()
		if got := warnings() - logged; got != want {
			t.Errorf("%s logged the plan %d times, want %d", what, got, want)
		}
		logged = warnings()
	}
	items := a.overview().Items
	expectLogged("the overview", 1)
	wantState(t, "Japan alone", items[0].Progress, "on_track", "2027-12-30", "0") // 12 payments of 417
	wantState(t, "Japan alone", a.progress(a.token, goals[0]), "on_track", "2027-12-30", "0")
	expectLogged("/progress", 1)
	wantList(t, "New York alone", kindsOf(a.suggestions(goals[1])), "increase_contribution", "extend_target_date")
	expectLogged("suggestions", 1)

	a.mustRunJob()
	expectLogged("the job", 1)
	if state, _ := a.snapshot(goals[0]); state != "on_track" {
		t.Errorf("the job stored %s", state)
	}
}

// A goal alone can be ahead where the plan has it behind, so while the plan fails
// nobody is told to pay less.
func TestNoAheadMessageWhenThePlanFails(t *testing.T) {
	ahead := by("2028-12-31", savingsBody("Bike", 5000, 0)) // 12 payments of 417, and 24 months
	twoDays := func(a *planAPI) (titles []string) {
		for day := range 2 {
			a.at(setUpDay.AddDate(0, 0, day))
			titles = append(titles, a.mustRunJob().titles()...)
		}
		return titles
	}
	a, rates, _, _ := newBrokenPlanAPI(t)
	a.grantPro(a.user)
	a.goal(ahead)
	rates.breakWith(errors.New("rates are down"), nil)
	wantList(t, "without the plan that fails", twoDays(a), "New York needs attention")

	b := newPlanAPI(t, "")
	b.goal(ahead)
	wantList(t, "without a plan", twoDays(b), "Bike is ahead")
}

func TestACanceledPlanIsAnError(t *testing.T) {
	a, rates, warnings, goals := newBrokenPlanAPI(t)
	reader, err := a.feature.Reader(a.Deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rates.breakWith(context.Canceled, cancel)
	if _, err := reader.Overview(ctx, a.user); !errors.Is(err, context.Canceled) {
		t.Errorf("overview: %v", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	rates.breakWith(context.Canceled, cancel)
	if _, err := a.runJob(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("job: %v", err)
	}
	if got := warnings(); got != 0 {
		t.Errorf("logged %d times", got)
	}
	var stored int
	if err := a.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM financial_goal_progress_snapshots WHERE goal_id = ANY($1::uuid[])`, goals).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d snapshots, %v", stored, err)
	}
}

// Installed iPhones read the same fields, of the same types, with and without a
// plan.
func TestScreensKeepTheirShapeOnThePlan(t *testing.T) {
	a := newPlanAPI(t, "")
	a.grantPro(a.user)
	a.goal(by("2027-12-31", savingsBody("Japan", 5000, 100)))
	a.goal(by("2027-12-31", debtBody("Card", 2400, 60, 160)))
	a.goal(goalBody("Fund", a.portfolio(a.user, "Main"), 0, 0))
	before := shapeOf(t, a.body(overviewPath))
	a.save(map[string]any{"monthlyIncome": 1000, "monthlySpending": 500})
	a.expectAgreement()
	after := shapeOf(t, a.body(overviewPath))
	if len(before) < 40 || !maps.Equal(before, after) {
		t.Errorf("fields\n%v\nwere\n%v", after, before)
	}
}

// shapeOf is the type of every field in a JSON body, by path.
func shapeOf(t *testing.T, body string) map[string]string {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch v := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				walk(path+"."+key, v[key])
			}
		case []any:
			out[path] = "list"
			for _, item := range v {
				walk(path+"[]", item)
			}
		default:
			out[path] = fmt.Sprintf("%T", v)
		}
	}
	walk("", root)
	return out
}
