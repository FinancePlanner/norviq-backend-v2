package marketshare

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/redis/go-redis/v9"
)

const publicPath = "/v1/public/comparisons/"

func makeComparison(t *testing.T, app *testutil.App, token, symbols string) response {
	t.Helper()
	r := get(t, app, "/v1/market/share/comparison?symbols="+symbols, token, "")
	if r.status != http.StatusOK {
		t.Fatalf("%s: %d %s", symbols, r.status, r.body)
	}
	return r
}

// kept gives an app a cache, which the public images take their logos from.
func kept(d *server.Deps) { d.Redis = exRedis{testutil.NewMemRedis()} }

type exRedis struct{ *testutil.MemRedis }

func (r exRedis) SetEx(ctx context.Context, key string, value any, ttl time.Duration) *redis.StatusCmd {
	return r.Set(ctx, key, string(value.([]byte)), ttl)
}

func TestPublicComparison(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f, kept)
	made := makeComparison(t, app, app.Token(app.CreateUser("public-comparison@example.com")), "AAA,CC-B")
	asked := f.asked.Load() + f.logos.Load()

	r := get(t, app, publicPath+"AAA,CC.B?lang=pt-PT", "", "")
	var page publicComparison
	if err := json.Unmarshal(r.body, &page); err != nil || r.status != http.StatusOK || r.header.Get("Cache-Control") != "public, max-age=300" {
		t.Fatalf("%d %s %v", r.status, r.body, err)
	}
	if !slices.Equal(page.Symbols, []string{"AAA", "CC.B"}) || page.Date != "Fecho de 28 de dezembro de 2026" || len(page.Companies) != 2 ||
		page.Companies[1] != (publicCompany{Symbol: "CC.B", Name: "Gamma", Period: "até 30 set. 2026"}) {
		t.Errorf("%+v", page)
	}
	if len(page.Rows) != 6 || page.Rows[0].Label != "Valor de mercado" || !slices.Equal(page.Rows[1].Values, []string{"$361,81 mil M", "$203,15 mil M"}) {
		t.Errorf("%+v", page.Rows)
	}

	// The image is the one the member saw, byte for byte.
	post := get(t, app, publicPath+"AAA,CC.B/image", "", "")
	if post.status != http.StatusOK || !bytes.Equal(post.body, made.body) || post.header.Get("Cache-Control") != "public, max-age=300" {
		t.Errorf("post: %d, same bytes %v", post.status, bytes.Equal(post.body, made.body))
	}
	preview := get(t, app, publicPath+"AAA,CC.B/image?format=preview", "", "")
	if preview.status != http.StatusOK || !bytes.HasPrefix(preview.body, pngMagic) || preview.header.Get("ETag") == post.header.Get("ETag") {
		t.Errorf("preview: %d %s", preview.status, preview.header.Get("ETag"))
	}
	if again := get(t, app, publicPath+"AAA,CC.B/image?format=preview", "", preview.header.Get("ETag")); again.status != http.StatusNotModified {
		t.Errorf("preview again: %d", again.status)
	}
	if got := get(t, app, publicPath+"AAA,CC.B/image?format=story", "", ""); got.status != http.StatusBadRequest {
		t.Errorf("unknown format: %d", got.status)
	}
	// JavaScript escapes the comma, and any order is the same comparison.
	for path, first := range map[string]string{"AAA%2CCC%2EB": "Alpha", "CC.B,AAA": "Gamma", "cc-b%2Caaa": "Gamma"} {
		var page publicComparison
		r := get(t, app, publicPath+path, "", "")
		if _ = json.Unmarshal(r.body, &page); r.status != http.StatusOK || page.Companies[0].Name != first {
			t.Errorf("%s: %d %s", path, r.status, r.body)
		}
		if r := get(t, app, publicPath+path+"/image", "", ""); r.status != http.StatusOK || bytes.Equal(r.body, made.body) != (first == "Alpha") {
			t.Errorf("%s: image %d", path, r.status)
		}
	}
	if n := f.asked.Load() + f.logos.Load(); n != asked {
		t.Errorf("visitors asked the provider %d questions", n-asked)
	}
}

// Without the cache a visitor sees initials; no logo is read for them.
func TestPublicImageReadsNoLogo(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f)
	makeComparison(t, app, app.Token(app.CreateUser("public-logo@example.com")), "AAA,BBB")
	f.logos.Store(0)
	if r := get(t, app, publicPath+"AAA,BBB/image", "", ""); r.status != http.StatusOK || f.logos.Load() != 0 {
		t.Errorf("%d, %d logos read", r.status, f.logos.Load())
	}
}

// A visitor's address must not make the server look anything up.
func TestPublicComparisonNotMade(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f)
	makeComparison(t, app, app.Token(app.CreateUser("public-not-made@example.com")), "AAA,BBB")
	f.asked.Store(0)
	for _, symbols := range []string{"AAA,CC.B", "AAA%2CCC.B", "AAA", "%25zz", "ZZZ,AAA", "%20", "AAA,BBB,CC.B,DDD", strings.Repeat("A", 300)} {
		for _, rest := range []string{"", "/image", "/image?format=preview"} {
			if r := get(t, app, publicPath+symbols+rest, "", ""); r.status != http.StatusNotFound {
				t.Errorf("%s%s: %d", symbols, rest, r.status)
			}
		}
	}
	if n := f.asked.Load(); n != 0 {
		t.Errorf("visitors asked the provider %d questions", n)
	}
}

type comparisonRow struct {
	day    string
	final  bool
	value  float64
	viewed bool
	tried  bool
}

func storedRow(t *testing.T, d *server.Deps, symbols string) (r comparisonRow) {
	t.Helper()
	var raw []byte
	if err := d.DB.QueryRow(t.Context(),
		`SELECT to_char(priced_on, 'YYYY-MM-DD'), figures, final, viewed_on IS NOT NULL, tried_at IS NOT NULL FROM market_comparisons WHERE symbols = $1`, symbols,
	).Scan(&r.day, &raw, &r.final, &r.viewed, &r.tried); err != nil {
		t.Fatal(err)
	}
	data, err := readComparison(raw, strings.Split(symbols, ","))
	if err != nil {
		t.Fatal(err)
	}
	r.value = data.columns[0].revenue
	return r
}

func TestRefreshComparisons(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	app := comparisonApp(t, f, func(d *server.Deps) { deps = d })
	token := app.Token(app.CreateUser("public-refresh@example.com"))
	for _, symbols := range []string{"AAA,BBB", "BBB,CC.B", "AAA,CC.B"} {
		makeComparison(t, app, token, symbols)
	}
	for _, symbols := range []string{"AAA,BBB", "BBB,CC.B"} {
		if r := get(t, app, publicPath+symbols, "", ""); r.status != http.StatusOK {
			t.Fatal(r.status)
		}
	}
	refresh := refresher(t, deps, f)

	// The same evening nothing is due.
	f.asked.Store(0)
	refresh(ny(t, "2026-12-28 20:00"))
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d questions on the same day", n)
	}

	// The next day's close, and a new annual report from one company. Another
	// one's prices have not arrived.
	next := ny(t, "2026-12-29 16:00")
	for _, s := range []string{"AAA", "BBB"} {
		f.firms[s].quote.Timestamp = float64(next.Unix())
	}
	f.firms["AAA"].report.Revenue[0].Value = 370e9
	refresh(ny(t, "2026-12-29 18:00"))
	if r := storedRow(t, deps, "AAA,BBB"); r.day != "2026-12-29" || r.value != 370e9 {
		t.Errorf("refreshed: %+v", r)
	}
	if r := storedRow(t, deps, "BBB,CC.B"); r.day != "2026-12-28" || !r.tried {
		t.Errorf("failed: %+v", r)
	}
	if r := storedRow(t, deps, "AAA,CC.B"); r.day != "2026-12-28" || r.tried {
		t.Errorf("never opened: %+v", r)
	}

	// A failure is not repeated at once, but later.
	f.firms["CC.B"].quote.Timestamp = float64(next.Unix())
	refresh(ny(t, "2026-12-29 18:30"))
	if r := storedRow(t, deps, "BBB,CC.B"); r.day != "2026-12-28" {
		t.Errorf("tried again too soon: %+v", r)
	}
	refresh(ny(t, "2026-12-29 19:30"))
	if r := storedRow(t, deps, "BBB,CC.B"); r.day != "2026-12-29" {
		t.Errorf("not tried again: %+v", r)
	}

	// Nobody has opened them for a month.
	f.asked.Store(0)
	refresh(ny(t, "2027-02-10 18:00"))
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d questions for forgotten comparisons", n)
	}
}

func refresher(t *testing.T, d *server.Deps, f *fakeFirms) func(now time.Time) {
	l := newLogos(transport(func(*http.Request) (*http.Response, error) { return answer(200, pngOf(64, 64)), nil }), newStore(d), d.Logger)
	return func(now time.Time) {
		refreshComparisons(t.Context(), d, sources{f, f}, l, func() time.Time { return now }, time.Microsecond)
	}
}

// Prices from during the day become the close the same evening, and the job
// itself never stores any from during the day.
func TestRefreshAfterTheClose(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	clock := ny(t, "2026-12-28 11:01")
	priced := func(at string) {
		for _, s := range []string{"AAA", "BBB"} {
			f.firms[s].quote.Timestamp = float64(ny(t, at).Unix())
		}
	}
	priced("2026-12-28 11:00")
	app := testutil.NewApp(t, []server.Feature{Feature{
		Prices: &fakePrices{}, Companies: f, Reports: f,
		LogoTransport: transport(func(*http.Request) (*http.Response, error) { return answer(200, pngOf(64, 64)), nil }),
		Now:           func() time.Time { return clock },
	}}, func(d *server.Deps) { deps = d })
	makeComparison(t, app, app.Token(app.CreateUser("public-close@example.com")), "BBB,AAA")
	if r := get(t, app, publicPath+"BBB,AAA", "", ""); !strings.Contains(string(r.body), "11:00 New York, market open") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	refresh := refresher(t, deps, f)

	f.asked.Store(0)
	refresh(ny(t, "2026-12-28 14:00"))
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d questions during the session", n)
	}
	priced("2026-12-28 16:00")
	refresh(ny(t, "2026-12-28 16:30"))
	if r := storedRow(t, deps, "AAA,BBB"); !r.final || r.day != "2026-12-28" {
		t.Errorf("after the close: %+v", r)
	}
	if r := get(t, app, publicPath+"BBB,AAA", "", ""); !strings.Contains(string(r.body), "Close of 28 December 2026") {
		t.Errorf("%s", r.body)
	}
	f.asked.Store(0)
	refresh(ny(t, "2026-12-28 23:00"))
	refresh(ny(t, "2026-12-29 09:00"))
	if n := f.asked.Load(); n != 0 {
		t.Errorf("%d questions about closing prices it has", n)
	}
}

// A price that never comes near the close is asked for less and less often.
func TestRefreshBacksOff(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	app := comparisonApp(t, f, func(d *server.Deps) { deps = d })
	makeComparison(t, app, app.Token(app.CreateUser("public-backoff@example.com")), "AAA,BBB")
	if r := get(t, app, publicPath+"AAA,BBB", "", ""); r.status != http.StatusOK {
		t.Fatal(r.status)
	}
	for _, s := range []string{"AAA", "BBB"} {
		f.firms[s].quote.Timestamp = float64(ny(t, "2026-12-29 12:00").Unix())
	}
	refresh := refresher(t, deps, f)
	f.asked.Store(0)
	for m := range 16 * 4 { // every quarter of an hour until the next morning
		refresh(ny(t, "2026-12-29 16:30").Add(time.Duration(m) * 15 * time.Minute))
	}
	// At 0, 1, 3, 7 and 15 hours, with two quotes each.
	if n := f.asked.Load(); n != 10 {
		t.Errorf("%d questions, want 10", n)
	}
	if r := storedRow(t, deps, "AAA,BBB"); r.day != "2026-12-29" || r.final {
		t.Errorf("%+v", r)
	}
}

// The same for a price that stays on an older day, as a halted stock's does.
func TestRefreshBacksOffFromAnOldClose(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	app := comparisonApp(t, f, func(d *server.Deps) { deps = d })
	makeComparison(t, app, app.Token(app.CreateUser("public-halted@example.com")), "AAA,BBB")
	if r := get(t, app, publicPath+"AAA,BBB", "", ""); r.status != http.StatusOK {
		t.Fatal(r.status)
	}
	refresh := refresher(t, deps, f)
	f.asked.Store(0)
	for m := range 16 * 4 {
		refresh(ny(t, "2026-12-29 16:30").Add(time.Duration(m) * 15 * time.Minute))
	}
	if n := f.asked.Load(); n != 10 {
		t.Errorf("%d questions, want 10", n)
	}
}

// Comparisons that keep failing must not hold up one that would not.
func TestRefreshFailuresDoNotStarve(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	app := comparisonApp(t, f, func(d *server.Deps) { deps = d })
	makeComparison(t, app, app.Token(app.CreateUser("public-starve@example.com")), "AAA,BBB")
	if _, err := deps.DB.Exec(t.Context(), `
		INSERT INTO market_comparisons (symbols, figures, priced_on, final, viewed_on)
		SELECT 'ZZ' || chr(65 + i / 26) || chr(65 + i % 26) || ',ZZZZ', '{}', '2026-12-24', true, '2026-12-29' FROM generate_series(0, 59) i`); err != nil {
		t.Fatal(err)
	}
	if r := get(t, app, publicPath+"AAA,BBB", "", ""); r.status != http.StatusOK {
		t.Fatal(r.status)
	}
	for _, s := range []string{"AAA", "BBB"} {
		f.firms[s].quote.Timestamp = float64(ny(t, "2026-12-29 16:00").Unix())
	}
	refresh := refresher(t, deps, f)
	for m := range 4 {
		refresh(ny(t, "2026-12-29 16:30").Add(time.Duration(m) * 15 * time.Minute))
	}
	if r := storedRow(t, deps, "AAA,BBB"); r.day != "2026-12-29" {
		t.Errorf("held up: %+v", r)
	}
}

// What is stored only ever gets newer.
func TestSaveComparison(t *testing.T) {
	db := testutil.DB(t)
	symbols := []string{"AAA", "BBB"}
	save := func(day, fetched, now string, revenue float64) {
		t.Helper()
		data := comparisonData{
			columns: []figures{{symbol: "AAA", revenue: revenue}, {symbol: "BBB"}},
			session: session{day: day, fetched: ny(t, fetched)},
		}
		if err := saveComparison(t.Context(), db, symbols, data, ny(t, now)); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct {
		day, fetched, now string
		kept              bool
		why               string
	}{
		{"2026-12-28", "2026-12-28 11:00", "2026-12-28 11:00", true, "the first"},
		{"2026-12-28", "2026-12-28 11:03", "2026-12-28 11:03", false, "three minutes newer"},
		{"2026-12-28", "2026-12-28 11:10", "2026-12-28 11:10", true, "ten minutes newer"},
		{"2026-12-28", "2026-12-28 16:30", "2026-12-28 11:11", true, "the close, a minute later"},
		{"2026-12-28", "2026-12-28 12:00", "2026-12-28 17:00", false, "earlier prices after the close"},
		{"2026-12-29", "2026-12-29 10:00", "2026-12-28 11:12", true, "the next day, a minute later"},
		{"2026-12-28", "2026-12-28 18:00", "2026-12-30 18:00", false, "the day before"},
	} {
		save(c.day, c.fetched, c.now, float64(i+1))
		if got := storedRow(t, &server.Deps{DB: db}, "AAA,BBB").value == float64(i+1); got != c.kept {
			t.Errorf("%s: stored %v, want %v", c.why, got, c.kept)
		}
	}
}

func TestRefreshJobRunsAndStops(t *testing.T) {
	f := threeFirms(t)
	var deps *server.Deps
	app := comparisonApp(t, f, func(d *server.Deps) { deps = d })
	makeComparison(t, app, app.Token(app.CreateUser("public-job@example.com")), "AAA,BBB")
	if r := get(t, app, publicPath+"AAA,BBB", "", ""); r.status != http.StatusOK {
		t.Fatal(r.status)
	}
	for _, s := range []string{"AAA", "BBB"} {
		f.firms[s].quote.Timestamp = float64(ny(t, "2026-12-29 16:00").Unix())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RefreshJob{
			Feature:      Feature{Companies: f, Reports: f, Now: func() time.Time { return ny(t, "2026-12-29 18:00") }},
			InitialDelay: time.Millisecond, Interval: time.Millisecond, Pause: time.Millisecond,
		}.Run(ctx, deps)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for storedRow(t, deps, "AAA,BBB").day != "2026-12-29" {
		if time.Now().After(deadline) {
			t.Fatal("the job did not refresh the comparison")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not stop")
	}
}
