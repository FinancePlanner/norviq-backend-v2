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

func TestPublicComparison(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f)
	made := makeComparison(t, app, app.Token(app.CreateUser("public-comparison@example.com")), "AAA,CC-B")
	asked := f.asked.Load()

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
	if n := f.asked.Load(); n != asked {
		t.Errorf("visitors asked the provider %d questions", n-asked)
	}
}

// A visitor's address must not make the server look anything up.
func TestPublicComparisonNotMade(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f)
	makeComparison(t, app, app.Token(app.CreateUser("public-not-made@example.com")), "AAA,BBB")
	f.asked.Store(0)
	for _, symbols := range []string{"AAA,CC.B", "BBB,AAA", "AAA", "ZZZ,AAA", "%20", "AAA,BBB,CC.B,DDD", strings.Repeat("A", 300)} {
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
	value  float64
	viewed bool
	tried  bool
}

func storedRow(t *testing.T, d *server.Deps, symbols string) (r comparisonRow) {
	t.Helper()
	var raw []byte
	if err := d.DB.QueryRow(t.Context(),
		`SELECT to_char(priced_on, 'YYYY-MM-DD'), figures, viewed_on IS NOT NULL, tried_at IS NOT NULL FROM market_comparisons WHERE symbols = $1`, symbols,
	).Scan(&r.day, &raw, &r.viewed, &r.tried); err != nil {
		t.Fatal(err)
	}
	data, err := readComparison(raw)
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
	refresh := func(now time.Time) {
		refreshComparisons(t.Context(), deps, sources{f, f}, func() time.Time { return now }, time.Microsecond)
	}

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
