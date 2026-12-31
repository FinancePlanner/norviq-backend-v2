package goalplanning_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// The amounts a goal has collected carry no currency of their own, so a new
// one would turn 100 euros into 100 dollars.
func TestGoalWithHistoryKeepsItsCurrency(t *testing.T) {
	const refused = "already has history in EUR"
	today := time.Now().UTC().Format("2006-01-02")
	for name, c := range map[string]struct {
		body    func(e *env, user uuid.UUID) map[string]any
		history func(e *env, token, id string, user uuid.UUID)
	}{
		"logged money": {
			func(*env, uuid.UUID) map[string]any { return savingsBody("Japan", 5000, 0) },
			func(e *env, token, id string, _ uuid.UUID) {
				expectStatus(e.t, e.Do(http.MethodPost, "/v1/financial-goals/"+id+"/contributions", token,
					map[string]any{"amount": 100, "occurredAt": today}), http.StatusOK, "")
			},
		},
		"recorded progress": {
			func(e *env, user uuid.UUID) map[string]any { return goalBody("House", e.portfolio(user, "Main"), 0, 0) },
			func(e *env, _, id string, user uuid.UUID) {
				e.exec(`INSERT INTO financial_goal_progress_snapshots
					(id, goal_id, user_id, current_value, planned_value, projected_value, drift_state, is_month_end, calculated_at)
					VALUES ($1, $2, $3, 100, 100, 100, 'onTrack', false, now())`, uuid.New(), id, user)
			},
		},
		"a debt's balance": {
			func(*env, uuid.UUID) map[string]any { return debtBody("Card", 1000, 50, 100) },
			func(*env, string, string, uuid.UUID) {},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			user, token := e.user("currency")
			body := c.body(e, user)
			body["baseCurrency"] = "EUR"
			goal := e.create(token, body)
			path := "/v1/financial-goals/" + goal.ID
			c.history(e, token, goal.ID, user)

			body["baseCurrency"], body["name"] = "USD", "Changed"
			expectStatus(t, e.Do(http.MethodPut, path, token, body), http.StatusUnprocessableEntity, refused)
			expectStatus(t, e.Do(http.MethodGet, path, token, nil), http.StatusOK, `"name":"`+goal.Name+`"`)

			// Every other edit still works, whatever the case of the code.
			body["baseCurrency"] = "eur"
			expectStatus(t, e.Do(http.MethodPut, path, token, body), http.StatusOK, `"name":"Changed"`)
			body["status"] = "paused"
			expectStatus(t, e.Do(http.MethodPut, path, token, body), http.StatusOK, `"baseCurrency":"EUR"`)
		})
	}
}

// A currency picked by mistake can be corrected before anything is recorded.
func TestNewGoalCanChangeItsCurrency(t *testing.T) {
	e := newEnv(t, nil)
	_, token := e.user("currency")
	body := savingsBody("Japan", 5000, 500)
	body["baseCurrency"] = "EUR"
	goal := e.create(token, body)
	body["baseCurrency"] = "USD"
	expectStatus(t, e.Do(http.MethodPut, "/v1/financial-goals/"+goal.ID, token, body), http.StatusOK, `"baseCurrency":"USD"`)
}

// An edit that read the goal before its currency changed can't change it back
// unnoticed.
func TestStaleEditCannotChangeTheCurrency(t *testing.T) {
	e := newEnv(t, nil)
	user, token := e.user("currency")
	body := savingsBody("Japan", 5000, 0)
	body["baseCurrency"] = "EUR"
	goal := e.create(token, body)

	ctx := context.Background()
	tx, err := e.Deps.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE financial_goals SET base_currency = 'USD' WHERE id = $1`, goal.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO financial_goal_contributions (id, goal_id, user_id, amount, occurred_at, created_at)
		VALUES ($1, $2, $3, 100, now(), now())`, uuid.New(), goal.ID, user); err != nil {
		t.Fatal(err)
	}
	edit := make(chan *testutil.Response, 1)
	go func() { edit <- e.Do(http.MethodPut, "/v1/financial-goals/"+goal.ID, token, body) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := e.Deps.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the edit never waited for the goal")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, <-edit, http.StatusUnprocessableEntity, "already has history in USD")
}
