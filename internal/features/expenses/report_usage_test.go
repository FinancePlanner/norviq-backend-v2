package expenses

import (
	"net/http"
	"testing"

	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// reportsUsed is the user's count of reports this month.
func reportsUsed(t *testing.T, e *env, userID uuid.UUID) int {
	t.Helper()
	var n int
	if err := e.app.Deps.DB.QueryRow(t.Context(),
		`SELECT COALESCE(MAX(report_generation_count), 0) FROM usage_counters WHERE user_id = $1`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Budget asks for the month summaries, the year summaries and the suggestions
// each time it opens. None of them uses up the free plan's reports, and all
// answer when none are left. The reports overview still counts.
func TestBudgetDoesNotUseTheFreeReports(t *testing.T) {
	e := &env{app: testutil.NewApp(t, []server.Feature{Feature{
		Entitlements: &entitlements.Config{},
		Overview:     func(*server.Deps) OverviewSource { return StatisticsOverview{} },
	}}), t: t}
	token, userID := e.user()
	openBudget := func() {
		t.Helper()
		for _, path := range []string{
			"/v1/reports/expenses",
			"/v1/reports/expenses?granularity=month&from=2027-01-01&to=2027-01-31",
			"/v1/reports/expenses?granularity=year",
			"/v1/reports/suggestions",
		} {
			e.do(http.MethodGet, path, token, nil, http.StatusOK)
		}
	}
	openBudget()
	if n := reportsUsed(t, e, userID); n != 0 {
		t.Fatalf("opening Budget used %d reports, want 0", n)
	}

	e.do(http.MethodGet, "/v1/reports/overview", token, nil, http.StatusOK)
	if n := reportsUsed(t, e, userID); n != 1 {
		t.Fatalf("the overview used %d reports, want 1", n)
	}

	limit := *entitlements.FreeLimits.Limit(entitlements.FeatureReportGenerations)
	if _, err := e.app.Deps.DB.Exec(t.Context(),
		`UPDATE usage_counters SET report_generation_count = $2 WHERE user_id = $1`, userID, limit); err != nil {
		t.Fatal(err)
	}
	e.do(http.MethodGet, "/v1/reports/overview", token, nil, http.StatusForbidden)
	openBudget()
	if n := reportsUsed(t, e, userID); n != limit {
		t.Fatalf("the count is %d, want %d", n, limit)
	}
}
