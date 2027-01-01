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

// Budget asks for the month summaries and the suggestions each time it opens.
// Neither uses up the free plan's reports, and both answer when none are left.
func TestBudgetDoesNotUseTheFreeReports(t *testing.T) {
	e := &env{app: testutil.NewApp(t, []server.Feature{Feature{Entitlements: &entitlements.Config{}}}), t: t}
	token, userID := e.user()
	budget := []string{
		"/v1/reports/expenses",
		"/v1/reports/expenses?granularity=month&from=2027-01-01&to=2027-01-31",
		"/v1/reports/suggestions",
	}
	for _, path := range budget {
		e.do(http.MethodGet, path, token, nil, http.StatusOK)
	}
	if n := reportsUsed(t, e, userID); n != 0 {
		t.Fatalf("opening Budget used %d reports, want 0", n)
	}

	limit := *entitlements.FreeLimits.Limit(entitlements.FeatureReportGenerations)
	for i := range limit {
		e.do(http.MethodGet, "/v1/reports/expenses?granularity=year", token, nil, http.StatusOK)
		if n := reportsUsed(t, e, userID); n != i+1 {
			t.Fatalf("after %d yearly reports the count is %d", i+1, n)
		}
	}
	if r := e.app.Do(http.MethodGet, "/v1/reports/expenses?granularity=year", token, nil); r.Status < 400 {
		t.Fatalf("yearly report %d: status %d, want a refusal", limit+1, r.Status)
	}
	for _, path := range budget {
		e.do(http.MethodGet, path, token, nil, http.StatusOK)
	}
	if n := reportsUsed(t, e, userID); n != limit {
		t.Fatalf("the count is %d, want %d", n, limit)
	}
}
