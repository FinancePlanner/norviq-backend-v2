package dataexport_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/dataexport"
	"norviq-api/internal/server"
	"norviq-api/internal/store/dataexportdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

type env struct {
	app  *testutil.App
	dir  string
	done chan uuid.UUID
	user uuid.UUID
	tok  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{dir: t.TempDir(), done: make(chan uuid.UUID, 8)}
	e.app = testutil.NewApp(t, []server.Feature{dataexport.Feature{Dir: e.dir, Generated: func(id uuid.UUID) { e.done <- id }}})
	e.user = e.app.CreateUser("exporter@example.com")
	e.tok = e.app.Token(e.user)
	return e
}

func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.app.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// create posts an export and waits for its background generation.
func (e *env) create(t *testing.T, body map[string]any) string {
	t.Helper()
	r := e.app.Do(http.MethodPost, "/v1/api/v3/export", e.tok, body)
	if r.Status != http.StatusOK {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var out struct {
		ExportID string `json:"exportId"`
		Status   string `json:"status"`
	}
	r.JSON(t, &out)
	if out.Status != "pending" || out.ExportID != strings.ToUpper(out.ExportID) {
		t.Fatalf("create body %s", r.Body)
	}
	select {
	case <-e.done:
	case <-time.After(10 * time.Second):
		t.Fatal("generation did not finish")
	}
	return out.ExportID
}

func (e *env) seedWatchlist(t *testing.T) {
	t.Helper()
	listID := uuid.MustParse("11111111-2222-4333-8444-555555555555")
	itemID := uuid.MustParse("aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	at := time.Date(2026, 10, 1, 12, 30, 45, 0, time.UTC)
	e.exec(t, `INSERT INTO watchlist_lists (id, user_id, name, is_default, created_at) VALUES ($1, $2, 'Main', true, $3)`, listID, e.user, at)
	e.exec(t, `INSERT INTO watchlist_items (id, user_id, symbol, note, status, watchlist_list_id, created_at) VALUES ($1, $2, 'AAPL', 'say "hi", a/b', 'watching', $3, $4)`,
		itemID, e.user, listID, at)
}

func TestExportCSVAndJSONDownload(t *testing.T) {
	e := newEnv(t)
	e.seedWatchlist(t)

	csvID := e.create(t, map[string]any{"type": "watchlist", "format": "csv"})
	r := e.app.Do(http.MethodGet, "/v1/api/v3/export/"+csvID, e.tok, nil)
	var detail struct {
		Status        string            `json:"status"`
		FilePath      string            `json:"filePath"`
		FileSizeBytes int64             `json:"fileSizeBytes"`
		DownloadURL   string            `json:"downloadURL"`
		ExpiresAt     string            `json:"expiresAt"`
		Filters       map[string]string `json:"filters"`
	}
	r.JSON(t, &detail)
	user := strings.ToUpper(e.user.String())
	if detail.Status != "ready" || detail.DownloadURL != "/v1/api/v3/export/file/"+user+"/"+csvID+".csv" ||
		detail.FilePath != filepath.Join(e.dir, user, csvID+".csv") || detail.ExpiresAt == "" || detail.Filters != nil {
		t.Fatalf("detail %s", r.Body)
	}

	// downloadURL is the route that serves the file.
	r = e.app.Do(http.MethodGet, detail.DownloadURL, e.tok, nil)
	wantCSV := "\ufeffid,symbol,note,status,watchlistListId,lastReviewedAt,nextReviewAt,createdAt\n" +
		`"AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE","AAPL","say ""hi"", a/b","watching","11111111-2222-4333-8444-555555555555","","","2026-10-01T12:30:45Z"` + "\n"
	if r.Status != http.StatusOK || string(r.Body) != wantCSV {
		t.Fatalf("csv: %d %q", r.Status, r.Body)
	}
	if r.Header.Get("Content-Type") != "text/csv" || r.Header.Get("Content-Disposition") != `attachment; filename="`+csvID+`.csv"` || int64(len(r.Body)) != detail.FileSizeBytes {
		t.Fatalf("csv headers %v", r.Header)
	}
	etag := r.Header.Get("ETag")
	if etag == "" || r.Header.Get("Last-Modified") == "" {
		t.Fatalf("no cache validators %v", r.Header)
	}

	jsonID := e.create(t, map[string]any{"type": "watchlist", "format": "json", "filters": map[string]any{"dateFrom": "2026-01-01T00:00:00Z"}})
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+jsonID+".json", e.tok, nil)
	wantJSON := "[\n  {\n" +
		`    "createdAt" : "2026-10-01T12:30:45Z",` + "\n" +
		`    "id" : "AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE",` + "\n" +
		`    "note" : "say \"hi\", a\/b",` + "\n" +
		`    "status" : "watching",` + "\n" +
		`    "symbol" : "AAPL",` + "\n" +
		`    "watchlistListId" : "11111111-2222-4333-8444-555555555555"` + "\n" +
		"  }\n]"
	if r.Status != http.StatusOK || string(r.Body) != wantJSON || r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("json: %d %s\n%q", r.Status, r.Header.Get("Content-Type"), r.Body)
	}
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/"+jsonID, e.tok, nil)
	r.JSON(t, &detail)
	if detail.Filters["dateFrom"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("filters %s", r.Body)
	}

	r = e.app.Do(http.MethodGet, "/v1/api/v3/export?limit=1", e.tok, nil)
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	r.JSON(t, &list)
	if len(list.Items) != 1 || list.Items[0].ID != jsonID {
		t.Fatalf("list %s", r.Body)
	}
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export?limit=x&offset=1", e.tok, nil)
	r.JSON(t, &list)
	if len(list.Items) != 1 || list.Items[0].ID != csvID {
		t.Fatalf("list offset %s", r.Body)
	}
	// Negative values take the defaults (a 500 in Vapor).
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export?limit=-1&offset=-5", e.tok, nil)
	r.JSON(t, &list)
	if r.Status != http.StatusOK || len(list.Items) != 2 {
		t.Fatalf("negative %d %s", r.Status, r.Body)
	}
}

// Owner decision (docs/vapor-bugs/social.md): bare dates and fractional
// seconds filter the transactions export; dateTo is inclusive of its day.
// An unparseable value is still ignored.
func TestTransactionsExportDateFilters(t *testing.T) {
	e := newEnv(t)
	user := strings.ToUpper(e.user.String())
	instrument, account := uuid.New(), uuid.New()
	e.exec(t, `INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'c1', 'AAPL', 'NASDAQ', 'USD', now())`, instrument)
	e.exec(t, `INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at) VALUES ($1, $2, 'ext', 'ibkr', 'USD', now())`, account, e.user)
	for _, day := range []string{"2025-12-31", "2026-01-01", "2026-01-31", "2026-02-01"} {
		e.exec(t, `INSERT INTO transactions (id, account_id, instrument_id, type, currency, trade_date, created_at) VALUES ($1, $2, $3, 'buy', 'USD', $4::date, now())`,
			uuid.New(), account, instrument, day)
	}
	dates := func(filters map[string]any) []string {
		t.Helper()
		id := e.create(t, map[string]any{"type": "transactions", "format": "json", "filters": filters})
		r := e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".json", e.tok, nil)
		var rows []struct {
			TradeDate string `json:"tradeDate"`
		}
		r.JSON(t, &rows)
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.TradeDate[:10])
		}
		slices.Sort(out)
		return out
	}
	january := []string{"2026-01-01", "2026-01-31"}
	all := []string{"2025-12-31", "2026-01-01", "2026-01-31", "2026-02-01"}
	for _, c := range []struct {
		name     string
		from, to string
		want     []string
	}{
		{"rfc3339", "2026-01-01T00:00:00Z", "2026-01-31T00:00:00Z", january},
		{"bare dates", "2026-01-01", "2026-01-31", january},
		{"fractional seconds", "2026-01-01T00:00:00.000Z", "2026-01-31T00:00:00.000Z", january},
		{"unparseable is ignored", "Jan 1 2026", "31/01/2026", all},
	} {
		if got := dates(map[string]any{"dateFrom": c.from, "dateTo": c.to}); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEmptyAndAllExports(t *testing.T) {
	e := newEnv(t)
	user := strings.ToUpper(e.user.String())
	id := e.create(t, map[string]any{"type": "insights", "format": "json"})
	r := e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".json", e.tok, nil)
	if string(r.Body) != "[\n\n]" {
		t.Fatalf("empty json %q", r.Body)
	}
	id = e.create(t, map[string]any{"type": "insights", "format": "csv"})
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".csv", e.tok, nil)
	if string(r.Body) != "\ufeff" {
		t.Fatalf("empty csv %q", r.Body)
	}
	e.seedWatchlist(t)
	id = e.create(t, map[string]any{"type": "all", "format": "csv"})
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".csv", e.tok, nil)
	if string(r.Body) != "\ufeffportfolioCount,transactionCount,watchlistCount,insightsCount\n0,0,1,0\n" {
		t.Fatalf("all csv %q", r.Body)
	}
}

func TestFileRouteErrors(t *testing.T) {
	e := newEnv(t)
	user := strings.ToUpper(e.user.String())
	other := e.app.CreateUser("other@example.com")
	pendingID := uuid.New()
	e.exec(t, `INSERT INTO data_exports (id, user_id, type, format, status, created_at) VALUES ($1, $2, 'all', 'csv', 'pending', now())`, pendingID, e.user)
	missingFile := uuid.New()
	e.exec(t, `INSERT INTO data_exports (id, user_id, type, format, status, file_path, expires_at, created_at) VALUES ($1, $2, 'all', 'csv', 'ready', '/nonexistent/x.csv', now() + interval '1 day', now())`, missingFile, e.user)

	cases := []struct {
		path   string
		status int
		reason string
	}{
		{"/v1/api/v3/export/file/nope/x.csv", 400, "Missing parameters"},
		{"/v1/api/v3/export/file/" + other.String() + "/x.csv", 403, "You are not allowed to access this export"},
		{"/v1/api/v3/export/file/" + user + "/x.csv", 400, "Invalid filename format"},
		{"/v1/api/v3/export/file/" + user + "/" + uuid.NewString() + ".csv", 404, "Export not found"},
		{"/v1/api/v3/export/file/" + user + "/" + pendingID.String() + ".csv", 400, "Export is not ready for download"},
		{"/v1/api/v3/export/file/" + user + "/" + missingFile.String() + ".csv", 404, "File not found"},
		{"/v1/api/v3/export/nope", 400, "Missing export ID"},
		{"/v1/api/v3/export/" + uuid.NewString(), 404, "Export not found"},
	}
	for _, c := range cases {
		r := e.app.Do(http.MethodGet, c.path, e.tok, nil)
		if r.Status != c.status || !strings.Contains(string(r.Body), `"reason":"`+c.reason+`"`) {
			t.Errorf("%s: %d %s", c.path, r.Status, r.Body)
		}
	}
	if r := e.app.Do(http.MethodPost, "/v1/api/v3/export", e.tok, map[string]any{"type": "everything", "format": "csv"}); r.Status != 400 {
		t.Errorf("bad type: %d %s", r.Status, r.Body)
	}
	if r := e.app.Do(http.MethodGet, "/v1/api/v3/export", "", nil); r.Status != 401 {
		t.Errorf("anonymous: %d", r.Status)
	}
}

func TestExpiryAndCleanup(t *testing.T) {
	e := newEnv(t)
	user := strings.ToUpper(e.user.String())
	dir := filepath.Join(e.dir, user)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	expiredID, freshID := uuid.New(), uuid.New()
	expiredFile := filepath.Join(dir, strings.ToUpper(expiredID.String())+".csv")
	freshFile := filepath.Join(dir, strings.ToUpper(freshID.String())+".csv")
	for _, f := range []string{expiredFile, freshFile} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.exec(t, `INSERT INTO data_exports (id, user_id, type, format, status, file_path, expires_at, created_at) VALUES
		($1, $2, 'all', 'csv', 'ready', $3, now() - interval '1 minute', now()),
		($4, $2, 'all', 'csv', 'ready', $5, now() + interval '1 day', now())`, expiredID, e.user, expiredFile, freshID, freshFile)

	r := e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+expiredID.String()+".csv", e.tok, nil)
	if r.Status != http.StatusGone || !strings.Contains(string(r.Body), `"reason":"EXPORT_EXPIRED"`) {
		t.Fatalf("expired: %d %s", r.Status, r.Body)
	}

	n, err := dataexport.DeleteExpired(context.Background(), dataexportdb.New(e.app.Deps.DB), time.Now())
	if err != nil || n != 1 {
		t.Fatalf("cleanup %d %v", n, err)
	}
	if _, err := os.Stat(expiredFile); !os.IsNotExist(err) {
		t.Fatal("expired file kept")
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatal("fresh file removed")
	}
	var left int
	_ = e.app.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM data_exports WHERE user_id = $1`, e.user).Scan(&left)
	if left != 1 {
		t.Fatalf("rows left %d", left)
	}
}

// After serve's shutdown hook has run, a handler that outlived Shutdown can
// no longer start an export (the WaitGroup is already being waited on). It
// answers 503 and fails the row it inserted instead of leaving it pending.
func TestCreateAfterShutdownFailsTheExport(t *testing.T) {
	e := newEnv(t)
	e.app.Deps.Health.RunShutdownHooks(context.Background(), e.app.Deps.Logger)
	r := e.app.Do(http.MethodPost, "/v1/api/v3/export", e.tok, map[string]any{"type": "insights", "format": "json"})
	if r.Status != http.StatusServiceUnavailable {
		t.Fatalf("create after shutdown: %d %s", r.Status, r.Body)
	}
	var statuses []string
	rows, err := e.app.Deps.DB.Query(context.Background(), `SELECT status FROM data_exports WHERE user_id = $1`, e.user)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, s)
	}
	if rows.Err() != nil || !slices.Equal(statuses, []string{"failed"}) {
		t.Fatalf("export rows %v (err %v), want one failed", statuses, rows.Err())
	}
	select {
	case <-e.done:
		t.Fatal("an export ran after shutdown")
	default:
	}
}

// A generator that finishes after the row was failed cannot flip it to ready.
func TestLateReadyDoesNotOverwriteFailed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	q := dataexportdb.New(e.app.Deps.DB)
	id := uuid.New()
	if err := q.InsertExport(ctx, dataexportdb.InsertExportParams{
		ID: id, UserID: e.user, Type: "insights", Format: "json", Status: "pending", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := q.MarkExportFailed(ctx, dataexportdb.MarkExportFailedParams{UpdatedAt: &now, ID: id}); err != nil {
		t.Fatal(err)
	}
	path, size, expires := "/tmp/late.json", int64(1), now.Add(time.Hour)
	if err := q.MarkExportReady(ctx, dataexportdb.MarkExportReadyParams{
		FilePath: &path, FileSizeBytes: &size, ExpiresAt: &expires, UpdatedAt: &now, ID: id,
	}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := e.app.Deps.DB.QueryRow(ctx, `SELECT status FROM data_exports WHERE id = $1`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed" {
		t.Fatalf("status %q, want failed", status)
	}
}

// The onboarding answers are personal data, so the export carries them: no
// row before the questionnaire, one row after.
func TestOnboardingAnswersExport(t *testing.T) {
	e := newEnv(t)
	user := strings.ToUpper(e.user.String())
	id := e.create(t, map[string]any{"type": "onboardingAnswers", "format": "json"})
	r := e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".json", e.tok, nil)
	if string(r.Body) != "[\n\n]" {
		t.Fatalf("no answers yet: %q", r.Body)
	}

	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	e.exec(t, `INSERT INTO onboarding_answers (user_id, goal, pain_points, holdings_preference, spending_preference, created_at, updated_at)
		VALUES ($1, 'seeWhereMoneyGoes', '{scattered,notOnTrack}', '{indexFunds}', '{}', $2, $2)`, e.user, at)
	// Another user's answers never appear.
	other := e.app.CreateUser("other-exporter@example.com")
	e.exec(t, `INSERT INTO onboarding_answers (user_id, goal) VALUES ($1, 'justLooking')`, other)

	id = e.create(t, map[string]any{"type": "onboardingAnswers", "format": "csv"})
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".csv", e.tok, nil)
	want := "\ufeffgoal,painPoints,holdingsPreference,spendingPreference,createdAt,updatedAt\n" +
		`"seeWhereMoneyGoes","scattered;notOnTrack","indexFunds","","2026-12-01T09:00:00Z","2026-12-01T09:00:00Z"` + "\n"
	if string(r.Body) != want {
		t.Fatalf("csv %q", r.Body)
	}

	id = e.create(t, map[string]any{"type": "onboardingAnswers", "format": "json"})
	r = e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+user+"/"+id+".json", e.tok, nil)
	var got []struct {
		Goal               string   `json:"goal"`
		PainPoints         []string `json:"painPoints"`
		HoldingsPreference []string `json:"holdingsPreference"`
		SpendingPreference []string `json:"spendingPreference"`
		CreatedAt          string   `json:"createdAt"`
	}
	r.JSON(t, &got)
	if len(got) != 1 || got[0].Goal != "seeWhereMoneyGoes" || !slices.Equal(got[0].PainPoints, []string{"scattered", "notOnTrack"}) ||
		!slices.Equal(got[0].HoldingsPreference, []string{"indexFunds"}) || got[0].SpendingPreference == nil || len(got[0].SpendingPreference) != 0 ||
		got[0].CreatedAt != "2026-12-01T09:00:00Z" {
		t.Fatalf("json %s", r.Body)
	}
}

// download creates an export and returns the file's content.
func (e *env) download(t *testing.T, kind, format string) string {
	t.Helper()
	// The date and portfolio filters do not apply to these types.
	id := e.create(t, map[string]any{"type": kind, "format": format, "filters": map[string]any{
		"dateFrom": "2030-01-01", "dateTo": "2030-01-02", "portfolioListId": uuid.NewString(),
	}})
	r := e.app.Do(http.MethodGet, "/v1/api/v3/export/file/"+strings.ToUpper(e.user.String())+"/"+id+"."+format, e.tok, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("%s %s: %d %s", kind, format, r.Status, r.Body)
	}
	return string(r.Body)
}

// jsonArray spells an export's JSON file from each object's members.
func jsonArray(objects ...[]string) string {
	out := make([]string, len(objects))
	for i, members := range objects {
		out[i] = "  {\n    " + strings.Join(members, ",\n    ") + "\n  }"
	}
	return "[\n" + strings.Join(out, ",\n") + "\n]"
}

const (
	savingsGoalID = "aaaaaaaa-0000-4000-8000-000000000001"
	debtGoalID    = "aaaaaaaa-0000-4000-8000-000000000002"
	otherGoalID   = "bbbbbbbb-0000-4000-8000-000000000001"
)

// seedMoney stores goals, contributions and a money plan for the user and for
// another user, whose rows must not appear in the user's exports.
func (e *env) seedMoney(t *testing.T) {
	t.Helper()
	other := e.app.CreateUser("other-saver@example.com")

	// The debt is inserted first and is the newer goal: the export is ordered
	// by creation, not by insertion or id.
	e.exec(t, `INSERT INTO financial_goals (id, user_id, name, kind, status, goal_type, risk_profile, target_amount, base_currency, target_date,
		starting_capital, monthly_contribution, expected_annual_return, inflation_assumption, annual_contribution_growth,
		debt_annual_rate, debt_minimum_payment, debt_balance, debt_balance_at, created_at, updated_at)
		VALUES ($1, $2, $3, 'debt', 'paused', 'custom', 'moderate', 3000, 'USD', '2027-06-01T00:00:00Z', 0, 0, 0, 0, 0,
		0.199, 90, 2500.25, '2026-10-05T08:00:00Z', '2026-10-02T10:00:00Z', '2026-10-05T08:00:00Z')`,
		debtGoalID, e.user, "Card, \"old\"\nline two")
	e.exec(t, `INSERT INTO financial_goals (id, user_id, name, kind, goal_type, risk_profile, target_amount, base_currency, target_date,
		starting_capital, monthly_contribution, expected_annual_return, inflation_assumption, annual_contribution_growth, created_at, updated_at)
		VALUES ($1, $2, '=1+1', 'savings', 'emergency_fund', 'conservative', 5000.5, 'EUR', '2027-12-31T00:00:00Z',
		250, 100, 0.02, 0, 0, '2026-10-01T09:00:00Z', '2026-10-01T09:00:00Z')`,
		savingsGoalID, e.user)
	e.exec(t, `INSERT INTO financial_goals (id, user_id, name, kind, target_amount, base_currency, target_date,
		monthly_contribution, annual_contribution_growth, inflation_assumption)
		VALUES ($1, $2, 'Not yours', 'savings', 1, 'EUR', '2027-01-01T00:00:00Z', 1, 0, 0)`, otherGoalID, other)

	contribution := func(id string, goal string, user uuid.UUID, amount float64, occurred string, note any) {
		t.Helper()
		e.exec(t, `INSERT INTO financial_goal_contributions (id, goal_id, user_id, amount, occurred_at, note, created_at)
			VALUES ($1, $2, $3, $4, $5::timestamptz, $6, '2026-11-01T00:00:00Z')`, id, goal, user, amount, occurred, note)
	}
	contribution("cccccccc-0000-4000-8000-000000000003", debtGoalID, e.user, -1, "2026-10-20T00:00:00Z", "-1")
	contribution("cccccccc-0000-4000-8000-000000000002", savingsGoalID, e.user, 40.5, "2026-10-10T00:00:00Z", "+1")
	contribution("cccccccc-0000-4000-8000-000000000001", savingsGoalID, e.user, 25, "2026-10-10T00:00:00Z", nil)
	contribution("cccccccc-0000-4000-8000-000000000004", otherGoalID, other, 7, "2026-10-01T00:00:00Z", "other's")
	// Rows whose user does not match the goal's: neither side may see them.
	contribution("cccccccc-0000-4000-8000-000000000005", savingsGoalID, other, 8, "2026-10-01T00:00:00Z", "stray")
	contribution("cccccccc-0000-4000-8000-000000000006", otherGoalID, e.user, 9, "2026-10-01T00:00:00Z", "stray")

	e.exec(t, `INSERT INTO money_plan_settings (user_id, currency, income_monthly, income_confirmed_at, spending_monthly, guess_monthly, extra_monthly, funding_order, first_month, created_at, updated_at)
		VALUES ($1, 'EUR', 2400, '2026-10-02T12:00:00Z', 1450.25, 300.5, 50, 'side_by_side', '2026-11-01', '2026-10-02T12:00:00Z', '2026-10-03T12:00:00Z')`, e.user)
	e.exec(t, `INSERT INTO money_plan_settings (user_id, currency, first_month) VALUES ($1, 'GBP', '2026-11-01')`, other)

	cost := func(id string, user uuid.UUID, name string, month int) {
		t.Helper()
		e.exec(t, `INSERT INTO yearly_costs (id, user_id, name, amount, currency, month, created_at, updated_at)
			VALUES ($1, $2, $3, 120, 'EUR', $4, '2026-10-04T00:00:00Z', '2026-10-04T00:00:00Z')`, id, user, name, month)
	}
	cost("dddddddd-0000-4000-8000-000000000001", e.user, "\tTax", 9)
	cost("dddddddd-0000-4000-8000-000000000005", e.user, "=fee", 3)
	cost("dddddddd-0000-4000-8000-000000000003", e.user, "@x", 3)
	cost("dddddddd-0000-4000-8000-000000000002", e.user, "@x", 3)
	cost("dddddddd-0000-4000-8000-000000000004", other, "Not yours", 1)

	month := func(user uuid.UUID, month string, amount float64) {
		t.Helper()
		e.exec(t, `INSERT INTO money_plan_months (user_id, month, transfers_done, spending_normal, yearly_costs_known, amount, currency, unallocated, closed_at)
			VALUES ($1, $2::date, true, false, true, $3, 'EUR', 0, '2026-12-01T07:00:00Z')`, user, month, amount)
	}
	month(e.user, "2026-11-01", 200)
	month(e.user, "2026-10-01", 150.75)
	month(other, "2026-09-01", 999)
}

func TestFinancialGoalsExport(t *testing.T) {
	e := newEnv(t)
	e.seedMoney(t)

	want := "\ufeffid,name,kind,status,targetAmount,baseCurrency,targetDate,startingCapital,monthlyContribution,expectedAnnualReturn," +
		"inflationAssumption,annualContributionGrowth,debtAnnualRate,debtMinimumPayment,debtBalance,debtBalanceAt,goalType,riskProfile,createdAt,updatedAt\n" +
		`"AAAAAAAA-0000-4000-8000-000000000001","'=1+1","savings","active","5000.5","EUR","2027-12-31T00:00:00Z","250.0","100.0","0.02",` +
		`"0.0","0.0","","","","","emergency_fund","conservative","2026-10-01T09:00:00Z","2026-10-01T09:00:00Z"` + "\n" +
		`"AAAAAAAA-0000-4000-8000-000000000002","Card, ""old""` + "\n" + `line two","debt","paused","3000.0","USD","2027-06-01T00:00:00Z","0.0","0.0","0.0",` +
		`"0.0","0.0","0.199","90.0","2500.25","2026-10-05T08:00:00Z","custom","moderate","2026-10-02T10:00:00Z","2026-10-05T08:00:00Z"` + "\n"
	if got := e.download(t, "financialGoals", "csv"); got != want {
		t.Errorf("csv %q", got)
	}

	want = jsonArray([]string{
		`"annualContributionGrowth" : 0`,
		`"baseCurrency" : "EUR"`,
		`"createdAt" : "2026-10-01T09:00:00Z"`,
		`"expectedAnnualReturn" : 0.02`,
		`"goalType" : "emergency_fund"`,
		`"id" : "AAAAAAAA-0000-4000-8000-000000000001"`,
		`"inflationAssumption" : 0`,
		`"kind" : "savings"`,
		`"monthlyContribution" : 100`,
		`"name" : "=1+1"`,
		`"riskProfile" : "conservative"`,
		`"startingCapital" : 250`,
		`"status" : "active"`,
		`"targetAmount" : 5000.5`,
		`"targetDate" : "2027-12-31T00:00:00Z"`,
		`"updatedAt" : "2026-10-01T09:00:00Z"`,
	}, []string{
		`"annualContributionGrowth" : 0`,
		`"baseCurrency" : "USD"`,
		`"createdAt" : "2026-10-02T10:00:00Z"`,
		`"debtAnnualRate" : 0.199`,
		`"debtBalance" : 2500.25`,
		`"debtBalanceAt" : "2026-10-05T08:00:00Z"`,
		`"debtMinimumPayment" : 90`,
		`"expectedAnnualReturn" : 0`,
		`"goalType" : "custom"`,
		`"id" : "AAAAAAAA-0000-4000-8000-000000000002"`,
		`"inflationAssumption" : 0`,
		`"kind" : "debt"`,
		`"monthlyContribution" : 0`,
		`"name" : "Card, \"old\"\nline two"`,
		`"riskProfile" : "moderate"`,
		`"startingCapital" : 0`,
		`"status" : "paused"`,
		`"targetAmount" : 3000`,
		`"targetDate" : "2027-06-01T00:00:00Z"`,
		`"updatedAt" : "2026-10-05T08:00:00Z"`,
	})
	if got := e.download(t, "financialGoals", "json"); got != want {
		t.Errorf("json %s", got)
	}
}

func TestGoalContributionsExport(t *testing.T) {
	e := newEnv(t)
	e.seedMoney(t)

	want := "\ufeffid,goalId,goalName,amount,currency,occurredAt,note,createdAt\n" +
		`"CCCCCCCC-0000-4000-8000-000000000001","AAAAAAAA-0000-4000-8000-000000000001","'=1+1","25.0","EUR","2026-10-10T00:00:00Z","","2026-11-01T00:00:00Z"` + "\n" +
		`"CCCCCCCC-0000-4000-8000-000000000002","AAAAAAAA-0000-4000-8000-000000000001","'=1+1","40.5","EUR","2026-10-10T00:00:00Z","'+1","2026-11-01T00:00:00Z"` + "\n" +
		`"CCCCCCCC-0000-4000-8000-000000000003","AAAAAAAA-0000-4000-8000-000000000002","Card, ""old""` + "\n" + `line two","-1.0","USD","2026-10-20T00:00:00Z","'-1","2026-11-01T00:00:00Z"` + "\n"
	if got := e.download(t, "goalContributions", "csv"); got != want {
		t.Errorf("csv %q", got)
	}

	object := func(id, goal, name, amount, currency, occurred string, note ...string) []string {
		out := []string{
			`"amount" : ` + amount,
			`"createdAt" : "2026-11-01T00:00:00Z"`,
			`"currency" : "` + currency + `"`,
			`"goalId" : "AAAAAAAA-0000-4000-8000-00000000000` + goal + `"`,
			`"goalName" : "` + name + `"`,
			`"id" : "CCCCCCCC-0000-4000-8000-00000000000` + id + `"`,
		}
		for _, n := range note {
			out = append(out, `"note" : "`+n+`"`)
		}
		return append(out, `"occurredAt" : "`+occurred+`"`)
	}
	want = jsonArray(
		object("1", "1", "=1+1", "25", "EUR", "2026-10-10T00:00:00Z"),
		object("2", "1", "=1+1", "40.5", "EUR", "2026-10-10T00:00:00Z", "+1"),
		object("3", "2", `Card, \"old\"\nline two`, "-1", "USD", "2026-10-20T00:00:00Z", "-1"),
	)
	if got := e.download(t, "goalContributions", "json"); got != want {
		t.Errorf("json %s", got)
	}
}

func TestMoneyPlanExport(t *testing.T) {
	e := newEnv(t)
	e.seedMoney(t)

	cost := func(id, name, month string) string {
		return `"yearly_cost","EUR","","","","","","","","DDDDDDDD-0000-4000-8000-00000000000` + id + `","` + name + `","120.0","","` + month +
			`","","","","","","2026-10-04T00:00:00Z","2026-10-04T00:00:00Z"` + "\n"
	}
	want := "\ufeffrecord,currency,monthlyIncome,incomeConfirmedAt,monthlySpending,guess,extraPerMonth,fundingOrder,firstPaymentMonth," +
		"id,name,amount,month,monthOfYear,transfersDone,spendingNormal,yearlyCostsKnown,unallocated,closedAt,createdAt,updatedAt\n" +
		`"settings","EUR","2400.0","2026-10-02T12:00:00Z","1450.25","300.5","50.0","side_by_side","2026-11",` +
		`"","","","","","","","","","","2026-10-02T12:00:00Z","2026-10-03T12:00:00Z"` + "\n" +
		cost("5", "'=fee", "3") + cost("2", "'@x", "3") + cost("3", "'@x", "3") + cost("1", "'\tTax", "9") +
		`"closed_month","EUR","","","","","","","","","","150.75","2026-10","","true","false","true","0.0","2026-12-01T07:00:00Z","",""` + "\n" +
		`"closed_month","EUR","","","","","","","","","","200.0","2026-11","","true","false","true","0.0","2026-12-01T07:00:00Z","",""` + "\n"
	if got := e.download(t, "moneyPlan", "csv"); got != want {
		t.Errorf("csv %q", got)
	}

	costJSON := func(id, name, month string) []string {
		return []string{
			`"amount" : 120`,
			`"createdAt" : "2026-10-04T00:00:00Z"`,
			`"currency" : "EUR"`,
			`"id" : "DDDDDDDD-0000-4000-8000-00000000000` + id + `"`,
			`"monthOfYear" : ` + month,
			`"name" : "` + name + `"`,
			`"record" : "yearly_cost"`,
			`"updatedAt" : "2026-10-04T00:00:00Z"`,
		}
	}
	closedJSON := func(amount, month string) []string {
		return []string{
			`"amount" : ` + amount,
			`"closedAt" : "2026-12-01T07:00:00Z"`,
			`"currency" : "EUR"`,
			`"month" : "` + month + `"`,
			`"record" : "closed_month"`,
			`"spendingNormal" : false`,
			`"transfersDone" : true`,
			`"unallocated" : 0`,
			`"yearlyCostsKnown" : true`,
		}
	}
	want = jsonArray(
		[]string{
			`"createdAt" : "2026-10-02T12:00:00Z"`,
			`"currency" : "EUR"`,
			`"extraPerMonth" : 50`,
			`"firstPaymentMonth" : "2026-11"`,
			`"fundingOrder" : "side_by_side"`,
			`"guess" : 300.5`,
			`"incomeConfirmedAt" : "2026-10-02T12:00:00Z"`,
			`"monthlyIncome" : 2400`,
			`"monthlySpending" : 1450.25`,
			`"record" : "settings"`,
			`"updatedAt" : "2026-10-03T12:00:00Z"`,
		},
		costJSON("5", "=fee", "3"), costJSON("2", "@x", "3"), costJSON("3", "@x", "3"), costJSON("1", `\tTax`, "9"),
		closedJSON("150.75", "2026-10"), closedJSON("200", "2026-11"),
	)
	if got := e.download(t, "moneyPlan", "json"); got != want {
		t.Errorf("json %s", got)
	}
}

// No currency can run as a formula either. The JSON keeps it as stored.
func TestMoneyExportsGuardCurrencies(t *testing.T) {
	e := newEnv(t)
	e.seedMoney(t)
	e.exec(t, `UPDATE financial_goals SET base_currency = '+EU'`)
	for _, table := range []string{"money_plan_settings", "yearly_costs", "money_plan_months"} {
		e.exec(t, `UPDATE `+table+` SET currency = '+EU'`)
	}
	for kind, records := range map[string]int{"financialGoals": 2, "goalContributions": 3, "moneyPlan": 7} {
		got := e.download(t, kind, "csv")
		if guarded, all := strings.Count(got, `"'+EU"`), strings.Count(got, "+EU"); guarded != records || all != records {
			t.Errorf("%s: %d of %d currencies are guarded, want %d: %q", kind, guarded, all, records, got)
		}
		if got := e.download(t, kind, "json"); strings.Count(got, `urrency" : "+EU"`) != records {
			t.Errorf("%s json %s", kind, got)
		}
	}
}

// An account without goals or a plan gets what the other types give.
func TestMoneyExportsOfAnEmptyAccount(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{"financialGoals", "goalContributions", "moneyPlan"} {
		if got := e.download(t, kind, "csv"); got != "\ufeff" {
			t.Errorf("%s csv %q", kind, got)
		}
		if got := e.download(t, kind, "json"); got != "[\n\n]" {
			t.Errorf("%s json %q", kind, got)
		}
	}
}
