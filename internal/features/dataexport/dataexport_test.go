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
