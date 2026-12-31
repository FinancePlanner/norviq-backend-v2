package expenses

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// planned gives the user a budget for the month with a rent and a subscription.
func (e *env) plannedMonth(token string, month time.Time, salary float64) {
	e.t.Helper()
	snap := rolloverSnapshot(e, token, month, salary, "EUR")
	var cats []ExpenseCategoryResponse
	e.do(http.MethodGet, "/v1/expenses/categories", token, nil, http.StatusOK).JSON(e.t, &cats)
	i := slices.IndexFunc(cats, func(c ExpenseCategoryResponse) bool { return c.Name == "Subscriptions" })
	if i < 0 {
		e.t.Fatal("no Subscriptions category")
	}
	e.createItem(token, map[string]any{"snapshotId": snap.ID, "title": "Rent", "plannedAmount": 900, "pillar": "fundamentals"})
	e.createItem(token, map[string]any{"snapshotId": snap.ID, "title": "Streaming", "plannedAmount": 30, "pillar": "fun", "categoryId": cats[i].ID})
}

func (e *env) spend(token string, day time.Time) {
	e.t.Helper()
	e.do(http.MethodPost, "/v1/expenses", token, map[string]any{
		"title": "Coffee", "amount": 3, "pillar": "fun", "occurredOn": FormatDay(day),
	}, http.StatusCreated)
}

// expectMonth checks the month's one budget: a salary of 4200 and its planned items.
func (e *env) expectMonth(userID uuid.UUID, month time.Time, titles ...string) {
	e.t.Helper()
	ctx := context.Background()
	svc, err := SharedService(e.app.Deps)
	if err != nil {
		e.t.Fatal(err)
	}
	snap, err := svc.FindSnapshot(ctx, e.app.Deps.DB, userID, month)
	if err != nil || snap == nil {
		e.t.Fatalf("%s: budget %v, %v", FormatDay(month), snap, err)
	}
	rows, err := e.app.Deps.DB.Query(ctx, `SELECT title FROM budget_plan_items WHERE snapshot_id = $1 ORDER BY title`, snap.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	if !slices.Equal(got, titles) || snap.NetSalary != 4200 {
		e.t.Errorf("%s: salary %v and items %q, want 4200 and %q", FormatDay(month), snap.NetSalary, got, titles)
	}
}

// An expense logged before the budget is opened creates the month as the
// rollover would, with the whole plan and its settings.
func TestFirstExpenseOfAMonthBringsThePlan(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	e.plannedMonth(token, current.AddDate(0, -2, 0), 4200)

	e.spend(token, current)
	e.expectMonth(userID, current, "Rent", "Streaming")

	svc, err := SharedService(e.app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := svc.FindSnapshot(context.Background(), e.app.Deps.DB, userID, current)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrencyCode != "EUR" || snap.CategoryDriftThreshold != 22 || snap.TotalDriftThreshold != 7 || snap.AlertsEnabled || snap.AlertOnUnbudgeted {
		t.Errorf("settings %+v", snap)
	}

	// Opening the budget afterwards changes nothing.
	e.do(http.MethodGet, "/v1/budget/snapshots", token, nil, http.StatusOK)
	e.spend(token, current)
	e.expectMonth(userID, current, "Rent", "Streaming")
	if n := countRows(t, e, "budget_snapshots", userID); n != 2 {
		t.Errorf("%d budgets, want 2", n)
	}
}

// A late expense for last month must not leave a thin month behind, because
// this month's budget is copied from it.
func TestLateExpenseKeepsThePlanGoing(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	last := current.AddDate(0, -1, 0)
	e.plannedMonth(token, current.AddDate(0, -2, 0), 4200)

	e.spend(token, last)
	e.do(http.MethodGet, "/v1/budget/snapshots", token, nil, http.StatusOK)
	e.expectMonth(userID, last, "Rent", "Streaming")
	e.expectMonth(userID, current, "Rent", "Streaming")
}

// Somewhere it is already the first of next month.
func TestExpenseOfNextMonthBringsThePlan(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	next := current.AddDate(0, 1, 0)
	e.plannedMonth(token, current, 4200)

	e.spend(token, next)
	e.expectMonth(userID, next, "Rent", "Streaming")
}

// The plan comes from the budget before the month, not from one after it.
func TestFirstExpenseSkipsALaterBudget(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	e.plannedMonth(token, current.AddDate(0, -1, 0), 4200)
	rolloverSnapshot(e, token, current.AddDate(0, 2, 0), 9000, "EUR")

	e.spend(token, current)
	e.expectMonth(userID, current, "Rent", "Streaming")
}

// History is not planned afterwards: a month before a later budget still gets
// only the salary and the subscriptions of the newest one.
func TestExpenseOfAnOlderMonthGetsNoPlan(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	e.plannedMonth(token, current.AddDate(0, -4, 0), 3000)
	e.plannedMonth(token, current, 4200)

	for _, months := range []int{-6, -2} {
		month := current.AddDate(0, months, 0)
		e.spend(token, month)
		e.expectMonth(userID, month, "Streaming")
	}
}

// An import may run in a transaction of its caller, and over several months.
func TestImportedMonthsBringThePlan(t *testing.T) {
	e := newEnv(t)
	token, userID := e.user()
	current := MonthStart(time.Now())
	last := current.AddDate(0, -1, 0)
	e.plannedMonth(token, current.AddDate(0, -2, 0), 4200)
	svc, err := SharedService(e.app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = pgx.BeginFunc(ctx, e.app.Deps.DB, func(tx pgx.Tx) error {
		out, err := NewBulkImporter(svc).Insert(ctx, tx, userID, []Candidate{
			{Reference: 1, Request: NewExpenseRequest("Coffee", 3, PillarFun, FormatDay(current), nil)},
			{Reference: 2, Request: NewExpenseRequest("Coffee", 3, PillarFun, FormatDay(last), nil)},
		})
		if err == nil && out.Imported != 2 {
			t.Errorf("import %+v", out)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e.expectMonth(userID, last, "Rent", "Streaming")
	e.expectMonth(userID, current, "Rent", "Streaming")
}

// An expense and an opened budget at the same moment copy the plan once.
func TestFirstExpenseAndRolloverTogether(t *testing.T) {
	e := newEnv(t)
	current := MonthStart(time.Now())
	svc, err := SharedService(e.app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range 5 {
		token, userID := e.user()
		e.plannedMonth(token, current.AddDate(0, -1, 0), 4200)
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Go(func() {
				var err error
				if i%2 == 0 {
					err = svc.EnsureSnapshotExists(ctx, e.app.Deps.DB, userID, current, "")
				} else {
					_, err = svc.EnsureCurrentMonthRollover(ctx, e.app.Deps.DB, userID, midMonth(current))
				}
				if err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		e.expectMonth(userID, current, "Rent", "Streaming")
	}
}
