package dips_test

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/dips"
	"norviq-api/internal/server"
	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

var (
	// now is a Monday; lastClose is the Friday before it.
	now       = time.Date(2026, time.December, 21, 10, 0, 0, 0, time.UTC)
	lastClose = time.Date(2026, time.December, 18, 0, 0, 0, 0, time.UTC)
)

const lastDay = "2026-12-18"

var distanceKeys = []string{"d1", "high52w", "m1", "m3", "m6", "sma10", "sma100", "sma200", "sma50", "w1", "y1"}

// dipsApp mounts the feature with Cadence off.
func dipsApp(t *testing.T) *testutil.App {
	t.Helper()
	t.Setenv("CADENCE_ENABLED", "")
	t.Setenv("CADENCE_USER_ALLOWLIST", "")
	t.Setenv("BYPASS_BILLING", "")
	return mount(t)
}

func mount(t *testing.T) *testutil.App {
	t.Helper()
	return testutil.NewApp(t, []server.Feature{dips.Feature{Now: func() time.Time { return now }}})
}

func newUser(app *testutil.App) uuid.UUID { return app.CreateUser(uuid.NewString() + "@example.com") }

func mustExec(t *testing.T, app *testutil.App, sql string, args ...any) {
	t.Helper()
	if _, err := app.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// holdIn adds a stock row in a portfolio of its own and returns its id.
func holdIn(t *testing.T, app *testutil.App, user uuid.UUID, symbol string, shares float64, archived bool, created time.Time) uuid.UUID {
	t.Helper()
	list, id := uuid.New(), uuid.New()
	mustExec(t, app, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at, mode, archived_at)
		VALUES ($1, $2, $3, false, now(), 'actual', CASE WHEN $4 THEN now() END)`, list, user, list.String(), archived)
	mustExec(t, app, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		VALUES ($1, $2, $3, $4, 1, '2024-01-02', $5, $6)`, id, user, symbol, shares, created, list)
	return id
}

func hold(t *testing.T, app *testutil.App, user uuid.UUID, symbol string) {
	t.Helper()
	holdIn(t, app, user, symbol, 1, false, now)
}

func watch(t *testing.T, app *testutil.App, user uuid.UUID, symbol string) {
	t.Helper()
	list := uuid.New()
	mustExec(t, app, `INSERT INTO watchlist_lists (id, user_id, name, is_default, created_at) VALUES ($1, $2, $3, false, now())`, list, user, list.String())
	mustExec(t, app, `INSERT INTO watchlist_items (id, user_id, symbol, created_at, status, watchlist_list_id)
		VALUES ($1, $2, $3, now(), 'active', $4)`, uuid.New(), user, symbol, list)
}

// storeBars stores one close per weekday, the last on end, and the anchor the
// history job leaves on it. The unadjusted close is twice the adjusted one, so
// a reading of the wrong column shows.
func storeBars(t *testing.T, app *testutil.App, symbol, provider, currency string, end time.Time, closes []float64) {
	t.Helper()
	days := make([]time.Time, len(closes))
	for i, d := len(closes)-1, end; i >= 0; d = d.AddDate(0, 0, -1) {
		if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday {
			days[i], i = d, i-1
		}
	}
	mustExec(t, app, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		SELECT $1, d, c, c, c, 2 * c, c, $2, $3 FROM unnest($4::date[], $5::float8[]) AS b(d, c)`,
		symbol, currency, provider, days, closes)
	mustExec(t, app, `INSERT INTO market_history_anchors (instrument_key, anchor_date, anchor_close) VALUES ($1, $2, $3)`,
		symbol, end, closes[len(closes)-1])
}

// profile stores a company profile; an empty name or currency is stored as null.
func profile(t *testing.T, app *testutil.App, provider, symbol, name, currency string, updated time.Time) {
	t.Helper()
	mustExec(t, app, `INSERT INTO profile_cache (id, provider, symbol, name, currency, created_at, updated_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $6)`, uuid.New(), provider, symbol, name, currency, updated)
}

// ramp is n closes rising by 0.1 from 100.
func ramp(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 100 + float64(i)/10
	}
	return out
}

func get(t *testing.T, app *testutil.App, token, query string) (dips.ListDTO, *testutil.Response) {
	t.Helper()
	r := app.Do("GET", "/v1/dips"+query, token, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET /v1/dips%s: status %d: %s", query, r.Status, r.Body)
	}
	var out dips.ListDTO
	r.JSON(t, &out)
	return out, r
}

func symbols(l dips.ListDTO) []string {
	out := []string{}
	for i := range l.Items {
		out = append(out, l.Items[i].Symbol)
	}
	return out
}

// rawItems decodes the items without the DTO, so that keys can be checked.
func rawItems(t *testing.T, r *testutil.Response) []map[string]any {
	t.Helper()
	var out struct {
		Items []map[string]any `json:"items"`
	}
	r.JSON(t, &out)
	return out.Items
}

func keys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func deref(p *string) string {
	if p == nil {
		return "<absent>"
	}
	return *p
}

func near(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

func TestDipsHoldings(t *testing.T) {
	app := dipsApp(t)
	me, other := newUser(app), newUser(app)
	hold(t, app, me, "aapl") // stored lower case still matches
	hold(t, app, other, "TSLA")
	closes := ramp(260)
	closes[259] = 110
	storeBars(t, app, "AAPL", "yahoo", "USD", lastClose, closes)
	// Today's bar can be unfinished and is not read.
	mustExec(t, app, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ('AAPL', $1, 1, 1, 1, 1, 1, 'USD', 'yahoo')`, now)
	profile(t, app, "finnhub", "AAPL", "Apple Inc", "USD", now)

	out, r := get(t, app, app.Token(me), "")
	if len(out.Items) != 1 {
		t.Fatalf("items %s", r.Body)
	}
	item := out.Items[0]
	if item.Symbol != "AAPL" || item.Status != "ready" || deref(item.Name) != "Apple Inc" || deref(item.Currency) != "USD" ||
		item.Close == nil || *item.Close != 110 || item.Sessions != 260 {
		t.Fatalf("item %s", r.Body)
	}
	if deref(out.AsOf) != lastDay || deref(item.AsOf) != lastDay {
		t.Errorf("asOf %q and %q, want %s", deref(out.AsOf), deref(item.AsOf), lastDay)
	}
	// below is the distance from the mean of the last n closes.
	below := func(n int) float64 {
		sum := 0.0
		for _, c := range closes[len(closes)-n:] {
			sum += c
		}
		return 110/(sum/float64(n)) - 1
	}
	if !near(item.Distances.SMA200, below(200)) || !near(item.Distances.SMA100, below(100)) ||
		!near(item.Distances.SMA50, below(50)) || !near(item.Distances.D1, 110/closes[258]-1) {
		t.Errorf("distances %s", r.Body)
	}
	if len(item.Trend) != 42 || item.Trend[41] != 110 {
		t.Errorf("trend of %d: %v", len(item.Trend), item.Trend)
	}
	raw := rawItems(t, r)[0]
	want := []string{"asOf", "close", "currency", "distances", "name", "sessions", "status", "stockId", "symbol", "trend"}
	if !slices.Equal(keys(raw), want) {
		t.Errorf("keys %v, want %v", keys(raw), want)
	}
}

func TestDipsStale(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	hold(t, app, me, "OLD")
	hold(t, app, me, "NEW")
	storeBars(t, app, "NEW", "yahoo", "USD", lastClose.AddDate(0, 0, -1), ramp(20))
	storeBars(t, app, "OLD", "yahoo", "USD", lastClose.AddDate(0, 0, -7), ramp(20))

	out, r := get(t, app, app.Token(me), "")
	if len(out.Items) != 2 || out.Items[0].Symbol != "NEW" || out.Items[1].Symbol != "OLD" {
		t.Fatalf("items %s", r.Body)
	}
	// The newest ready day, whatever the order of the items.
	if deref(out.AsOf) != "2026-12-17" {
		t.Errorf("asOf %q", deref(out.AsOf))
	}
	old := out.Items[1]
	if old.Status != "stale" || deref(old.AsOf) != "2026-12-11" || old.Close == nil || deref(old.Currency) != "USD" ||
		old.Sessions != 20 || old.Distances != (dips.DistancesDTO{}) || old.Trend == nil || len(old.Trend) != 0 {
		t.Errorf("stale item %s", r.Body)
	}
}

func TestDipsStockID(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	holdIn(t, app, me, "AAPL", 2, false, now.AddDate(-2, 0, 0))
	most := holdIn(t, app, me, "aapl", 5, false, now)
	holdIn(t, app, me, "AAPL", 9, true, now)
	// Equal shares: the oldest row.
	holdIn(t, app, me, "MSFT", 3, false, now)
	oldest := holdIn(t, app, me, "MSFT", 3, false, now.AddDate(-1, 0, 0))
	watch(t, app, me, "AAPL")
	// Another user's larger holding of the same symbol.
	holdIn(t, app, newUser(app), "AAPL", 100, false, now)

	out, r := get(t, app, app.Token(me), "")
	if !slices.Equal(symbols(out), []string{"AAPL", "MSFT"}) {
		t.Fatalf("items %s", r.Body)
	}
	for i, id := range []uuid.UUID{most, oldest} {
		// The stocks API writes ids in upper case.
		if got, want := deref(out.Items[i].StockID), apijson.FormatUUID(id); got != want {
			t.Errorf("%s stockId %s, want %s", out.Items[i].Symbol, got, want)
		}
	}
	out, r = get(t, app, app.Token(me), "?scope=watchlist")
	if raw := rawItems(t, r); len(out.Items) != 1 || raw[0]["stockId"] != nil || slices.Contains(keys(raw[0]), "stockId") {
		t.Errorf("watchlist %s", r.Body)
	}
}

func TestDipsScopes(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	hold(t, app, me, "AAPL")
	watch(t, app, me, "MSFT")
	watch(t, app, me, "MSFT")
	tok := app.Token(me)

	def, defRaw := get(t, app, tok, "")
	_, holdingsRaw := get(t, app, tok, "?scope=holdings")
	if !slices.Equal(symbols(def), []string{"AAPL"}) || !bytes.Equal(defRaw.Body, holdingsRaw.Body) {
		t.Errorf("default %s, holdings %s", defRaw.Body, holdingsRaw.Body)
	}
	if out, r := get(t, app, tok, "?scope=watchlist"); !slices.Equal(symbols(out), []string{"MSFT"}) {
		t.Errorf("watchlist %s", r.Body)
	}
	for _, scope := range []string{"other", "", "HOLDINGS"} {
		if r := app.Do("GET", "/v1/dips?scope="+scope, tok, nil); r.Status != http.StatusBadRequest {
			t.Errorf("scope %q: status %d, want 400", scope, r.Status)
		}
	}
	if r := app.Do("GET", "/v1/dips", "", nil); r.Status != http.StatusUnauthorized {
		t.Errorf("no token: status %d, want 401", r.Status)
	}
	for _, c := range []struct {
		path, scope string
		want        int
	}{
		{"/v1/dips", "watchlist:read", 403},
		{"/v1/dips", "portfolio:read", 200},
		{"/v1/dips?scope=watchlist", "portfolio:read", 403},
		{"/v1/dips?scope=watchlist", "watchlist:read", 200},
	} {
		if r := app.Do("GET", c.path, app.PersonalToken(me, c.scope), nil); r.Status != c.want {
			t.Errorf("%s with %s: status %d, want %d: %s", c.path, c.scope, r.Status, c.want, r.Body)
		}
	}
}

func TestDipsWaiting(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	for _, s := range []string{"BAD", "NOBARS", "OK"} {
		hold(t, app, me, s)
	}
	profile(t, app, "finnhub", "NOBARS", "No Bars Inc", "USD", now)
	bad := ramp(20)
	bad[3] = math.NaN()
	storeBars(t, app, "BAD", "yahoo", "USD", lastClose, bad)
	storeBars(t, app, "OK", "yahoo", "USD", lastClose, ramp(20))

	out, r := get(t, app, app.Token(me), "")
	if len(out.Items) != 3 || out.Items[2].Status != "ready" || deref(out.AsOf) != lastDay {
		t.Fatalf("items %s", r.Body)
	}
	for _, raw := range rawItems(t, r)[:2] {
		want := []string{"distances", "sessions", "status", "stockId", "symbol", "trend"}
		if raw["symbol"] == "NOBARS" {
			want = []string{"distances", "name", "sessions", "status", "stockId", "symbol", "trend"}
		}
		if raw["status"] != "waiting" || raw["sessions"] != float64(0) || !slices.Equal(keys(raw), want) {
			t.Errorf("waiting item %v", raw)
		}
		if trend, ok := raw["trend"].([]any); !ok || len(trend) != 0 {
			t.Errorf("trend %v, want []", raw["trend"])
		}
		distances, ok := raw["distances"].(map[string]any)
		if !ok || !slices.Equal(keys(distances), distanceKeys) {
			t.Fatalf("distances %v", raw["distances"])
		}
		for k, v := range distances {
			if v != nil {
				t.Errorf("distance %s = %v, want null", k, v)
			}
		}
	}
}

func TestDipsEmpty(t *testing.T) {
	app := dipsApp(t)
	tok := app.Token(newUser(app))
	// Nothing else is read for an empty list.
	mustExec(t, app, `DROP TABLE market_history_anchors`)
	for _, query := range []string{"", "?scope=watchlist"} {
		_, r := get(t, app, tok, query)
		if got := strings.TrimSpace(string(r.Body)); got != `{"asOf":null,"items":[]}` {
			t.Errorf("%q: %s", query, got)
		}
	}
}

func TestDipsDatabaseError(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	hold(t, app, me, "AAPL")
	mustExec(t, app, `DROP TABLE market_history_anchors`)
	if r := app.Do("GET", "/v1/dips", app.Token(me), nil); r.Status != http.StatusInternalServerError {
		t.Errorf("status %d, want 500: %s", r.Status, r.Body)
	}
}

func TestDipsCurrency(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	for _, c := range []struct{ symbol, provider, currency string }{
		{"BMW.DE", "fmp", "USD"},
		{"MC.PA", "fmp", "USD"},
		{"OR.PA", "fmp", "USD"},
		{"SAP.DE", "fmp", "USD"},
		// Pence as another provider sends them, under a profile that says pounds.
		{"SHEL.L", "fmp", "USD"},
		{"TSM", "yahoo", "TWD"},
		{"VOD.L", "yahoo", "GBP"},
	} {
		hold(t, app, me, c.symbol)
		storeBars(t, app, c.symbol, c.provider, c.currency, lastClose, ramp(20))
	}
	profile(t, app, "finnhub", "TSM", "Taiwan Semiconductor", "TWD", now)
	profile(t, app, "finnhub", "VOD.L", "Vodafone", "EUR", now)
	profile(t, app, "finnhub", "SHEL.L", "Shell", "GBP", now)
	// The newest row with a name.
	profile(t, app, "old", "SAP.DE", "Old Name", "CHF", now.AddDate(0, -2, 0))
	profile(t, app, "finnhub", "SAP.DE", "SAP", "EUR", now.AddDate(0, -1, 0))
	profile(t, app, "empty", "SAP.DE", "", "", now)
	// A newer row without a name does not hide an older one's.
	profile(t, app, "old", "MC.PA", "Old Name", "EUR", now.AddDate(0, -1, 0))
	profile(t, app, "finnhub", "MC.PA", "LVMH", "", now)
	profile(t, app, "old", "OR.PA", "L'Oreal", "CHF", now.AddDate(0, -1, 0))
	profile(t, app, "finnhub", "OR.PA", "", "EUR", now)

	out, r := get(t, app, app.Token(me), "")
	currencies, names := map[string]string{}, map[string]string{}
	for i := range out.Items {
		item := &out.Items[i]
		currencies[item.Symbol], names[item.Symbol] = deref(item.Currency), deref(item.Name)
	}
	// A profile's currency is never used.
	want := map[string]string{
		"BMW.DE": "<absent>", "MC.PA": "<absent>", "OR.PA": "<absent>", "SAP.DE": "<absent>", "SHEL.L": "<absent>",
		"TSM": "USD", "VOD.L": "GBP",
	}
	if !maps.Equal(currencies, want) {
		t.Errorf("currencies %v, want %v: %s", currencies, want, r.Body)
	}
	want = map[string]string{
		"BMW.DE": "<absent>", "MC.PA": "LVMH", "OR.PA": "L'Oreal", "SAP.DE": "SAP", "SHEL.L": "Shell",
		"TSM": "Taiwan Semiconductor", "VOD.L": "Vodafone",
	}
	if !maps.Equal(names, want) {
		t.Errorf("names %v, want %v", names, want)
	}
}

func TestDipsFreeUser(t *testing.T) {
	app := dipsApp(t)
	me := newUser(app)
	hold(t, app, me, "AAPL")
	watch(t, app, me, "MSFT")
	storeBars(t, app, "AAPL", "yahoo", "USD", lastClose, ramp(20))
	storeBars(t, app, "MSFT", "yahoo", "USD", lastClose, ramp(20))
	for _, query := range []string{"?scope=holdings", "?scope=watchlist"} {
		if out, r := get(t, app, app.Token(me), query); len(out.Items) != 1 || out.Items[0].Status != "ready" {
			t.Errorf("%s: %s", query, r.Body)
		}
	}
}

func TestDipsCadenceZone(t *testing.T) {
	listed := uuid.New()
	for name, c := range map[string]struct {
		enabled, allowlist string
		want               string
	}{
		"on":            {enabled: "true", want: "x2"},
		"off":           {want: "<absent>"},
		"listed":        {enabled: "true", allowlist: listed.String(), want: "x2"},
		"not on a list": {enabled: "true", allowlist: uuid.NewString(), want: "<absent>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CADENCE_ENABLED", c.enabled)
			t.Setenv("CADENCE_USER_ALLOWLIST", c.allowlist)
			app := mount(t)
			me := newUser(app)
			mustExec(t, app, `UPDATE users SET id = $1 WHERE id = $2`, listed, me)
			hold(t, app, listed, "AAPL")
			hold(t, app, listed, "MSFT")
			end := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
			for symbol, zone := range map[string]string{"AAPL": "x2", "MSFT": "insufficient"} {
				err := cadencedb.New(app.Deps.DB).UpsertZone(context.Background(), cadencedb.UpsertZoneParams{
					Symbol: symbol, Timeframe: "M", PeriodEnd: end, AsOf: end, Close: 100,
					Zone: zone, CappedZone: zone, Confirmed: true, RuleVersion: 1, Basis: "trend",
				})
				if err != nil {
					t.Fatalf("seed zone: %v", err)
				}
			}
			out, r := get(t, app, app.Token(listed), "")
			if len(out.Items) != 2 || deref(out.Items[0].CadenceZone) != c.want || out.Items[1].CadenceZone != nil {
				t.Errorf("want %s for AAPL and none for MSFT: %s", c.want, r.Body)
			}
		})
	}
}

func TestDipsManySymbols(t *testing.T) {
	const n = 300
	app := dipsApp(t)
	me := newUser(app)
	for i := range n {
		symbol := fmt.Sprintf("S%03d", i)
		hold(t, app, me, symbol)
		closes := slices.Repeat([]float64{100}, 280)
		closes[279] = 100 - float64(i)/10
		storeBars(t, app, symbol, "yahoo", "USD", lastClose, closes)
	}
	mustExec(t, app, `ANALYZE`)
	tok := app.Token(me)

	start := time.Now()
	r := app.Do("GET", "/v1/dips", tok, nil)
	t.Logf("%d symbols of 280 closes: %s, %d bytes", n, time.Since(start), len(r.Body))

	var out dips.ListDTO
	r.JSON(t, &out)
	if r.Status != http.StatusOK || len(out.Items) != n {
		t.Fatalf("status %d, %d items", r.Status, len(out.Items))
	}
	for i, item := range out.Items {
		last := 100 - float64(i)/10
		if item.Symbol != fmt.Sprintf("S%03d", i) || item.Status != "ready" || item.Sessions != 280 ||
			!near(item.Distances.D1, last/100-1) || !near(item.Distances.SMA200, last/((199*100+last)/200)-1) {
			t.Fatalf("item %d: %+v", i, item)
		}
	}
}
