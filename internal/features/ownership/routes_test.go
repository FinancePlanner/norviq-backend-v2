package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/platform/datameta"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	overviewPath = "/v1/ownership/overview"
	stockPath    = "/v1/ownership/stocks/"
)

var (
	today    = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	imported = time.Date(2026, 11, 16, 8, 30, 0, 0, time.UTC)
)

// seeded is one stock as an import leaves it: a row for each quarter, oldest
// first, ending with the newest period.
type seeded struct {
	symbol, kind string // a common stock if kind is empty
	cik, out     int64  // 0 is unknown
	quarters     []seededQuarter
}

type seededQuarter struct {
	shares int64
	price  float64
	filers int
	split  float64  // 1 if zero
	change *float64 // with it, 3 added, 2 reduced, 4 opened, 1 exited, 5 did not report
}

type seededHolder struct {
	symbol, manager string
	shares          []any // oldest first, nil for a quarter without a report
	book            any
}

// two is a stock with the same filers and price in two quarters.
func two(symbol string, cik, out, before, now int64) seeded {
	change := (float64(now)/float64(before) - 1) * 100
	return seeded{symbol: symbol, cik: cik, out: out, quarters: []seededQuarter{
		{shares: before, price: 20, filers: 200}, {shares: now, price: 20, filers: 231, change: &change},
	}}
}

// beta has the numbers its real filings give for Q3 2026.
func beta() seeded { return two("BETA", 1, 234_963_092, 114_435_875, 143_731_459) }

func codeOf(symbol string) string {
	return ("Z9" + strings.ReplaceAll(symbol, ".", "") + "X000000")[:9]
}

func exec(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// seedImport records an import of periods and its stocks.
func seedImport(t *testing.T, db *pgxpool.Pool, periods []string, stocks ...seeded) {
	t.Helper()
	exec(t, db, `INSERT INTO own_imports (newest_file, periods, rule_version, complete, finished_at)
		VALUES ('f', $1::text[]::date[], 1, false, $2)`, periods, imported)
	for _, s := range stocks {
		if s.kind == "" {
			s.kind = KindCommon
		}
		exec(t, db, `INSERT INTO own_stocks VALUES ($1, $1 || ' Inc', $2, $3, $4, $5, $6)`,
			s.symbol, s.kind, ref(s.cik), ref(s.out), day("2026-10-20"), "https://www.sec.gov/"+strings.ToLower(s.symbol))
		exec(t, db, `INSERT INTO own_securities VALUES ($1, $2, $2 || ' Inc', $3, $4, now())`, codeOf(s.symbol), s.symbol, s.kind, ref(s.cik))
		for i, q := range s.quarters {
			period := periods[len(periods)-len(s.quarters)+i]
			if q.split == 0 {
				q.split = 1
			}
			exec(t, db, `INSERT INTO own_stock_quarters (symbol, period, shares, price, filers, split_factor) VALUES ($1, $2::text::date, $3, $4, $5, $6)`,
				s.symbol, period, q.shares, ref(q.price), q.filers, q.split)
			if q.change != nil {
				exec(t, db, `UPDATE own_stock_quarters SET change_percent = $3, added = 3, reduced = 2, opened = 4, exited = 1, did_not_report = 5
					WHERE symbol = $1 AND period = $2::text::date`, s.symbol, period, *q.change)
			}
		}
	}
}

func seedHolders(t *testing.T, db *pgxpool.Pool, holders ...seededHolder) {
	t.Helper()
	for _, h := range holders {
		exec(t, db, `INSERT INTO own_managers VALUES ('id-' || $1, $1) ON CONFLICT DO NOTHING`, h.manager)
		shares := make([]*int64, len(h.shares))
		for i, v := range h.shares {
			if n, ok := v.(int); ok {
				held := int64(n)
				shares[i] = &held
			}
		}
		exec(t, db, `INSERT INTO own_holders VALUES ($1, 'id-' || $2, $3, $4)`, h.symbol, h.manager, shares, h.book)
	}
}

// api is the feature switched on, with Yahoo and Redis replaced.
type api struct {
	*testutil.App
	t     *testing.T
	yahoo *yahooStub
	redis *memRedis
	log   *lockedBuffer
	user  uuid.UUID
	token string
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newAPI(t *testing.T, mutate ...func(*server.Deps)) *api {
	t.Helper()
	a := &api{t: t, yahoo: &yahooStub{status: http.StatusNotFound}, redis: newMemRedis(), log: &lockedBuffer{}}
	srv := httptest.NewServer(a.yahoo)
	t.Cleanup(srv.Close)
	t.Setenv("OWNERSHIP_ENABLED", "true")
	t.Setenv("YAHOO_CHART_BASE_URL", srv.URL+"/v8/finance/chart/")
	mutate = append([]func(*server.Deps){func(d *server.Deps) {
		d.Redis = a.redis
		d.Logger = slog.New(slog.NewTextHandler(a.log, nil))
	}}, mutate...)
	a.App = testutil.NewApp(t, []server.Feature{Feature{Now: func() time.Time { return today }}}, mutate...)
	a.user = a.CreateUser("who@example.com")
	a.token = a.Token(a.user)
	return a
}

// get decodes a 200 into v and returns the body.
func (a *api) get(path string, v any) string {
	a.t.Helper()
	r := a.Do(http.MethodGet, path, a.token, nil)
	if r.Status != http.StatusOK {
		a.t.Fatalf("%s: %d %s", path, r.Status, r.Body)
	}
	r.JSON(a.t, v)
	return string(r.Body)
}

func (a *api) stock(symbol string) stockDTO {
	a.t.Helper()
	var s stockDTO
	a.get(stockPath+symbol, &s)
	return s
}

// show is an optional number for comparing and printing.
func show[T int32 | int64 | float64](v *T) string {
	if v == nil {
		return "none"
	}
	return strconv.FormatFloat(float64(*v), 'f', -1, 64)
}

func TestRoutesAreOffByDefault(t *testing.T) {
	t.Setenv("OWNERSHIP_ENABLED", "")
	app := testutil.NewApp(t, []server.Feature{Feature{}})
	token := app.Token(app.CreateUser("off@example.com"))
	for _, p := range []string{overviewPath, stockPath + "BETA", stockPath + "BETA/holders"} {
		if r := app.Do(http.MethodGet, p, token, nil); r.Status != http.StatusNotFound {
			t.Errorf("%s: %d", p, r.Status)
		}
	}
}

func TestRoutesNeedASession(t *testing.T) {
	a := newAPI(t)
	for _, p := range []string{overviewPath, stockPath + "BETA", stockPath + "BETA/holders"} {
		if r := a.Do(http.MethodGet, p, "", nil); r.Status != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d", p, r.Status)
		}
		if r := a.Do(http.MethodGet, p, a.personalToken(auth.ScopePortfolioRead), nil); r.Status != http.StatusForbidden {
			t.Errorf("%s without market:read: %d", p, r.Status)
		}
	}
}

// The overview holds the user's own symbols, and clients cache by address.
func TestCacheControl(t *testing.T) {
	a := newAPI(t)
	for path, want := range map[string]string{
		overviewPath:               "private, no-store",
		stockPath + "BETA":         "private, max-age=300",
		stockPath + "BETA/holders": "private, max-age=300",
	} {
		if got := a.Do(http.MethodGet, path, a.token, nil).Header.Get("Cache-Control"); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestStock(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	got := a.stock("BETA")
	if got.Symbol != "BETA" || got.Name == nil || *got.Name != "BETA Inc" || got.Coverage != "covered" || got.Period != q3 || got.Note != "" {
		t.Errorf("%+v", got)
	}
	in := got.Institutions
	if in == nil || got.Company == nil {
		t.Fatalf("no institutions or company: %+v", got)
	}
	want := "143731459 61.17 2874629180 231 25.6 3 2 4 1 5"
	if s := strings.Join([]string{
		strconv.FormatInt(in.Shares, 10), show(in.PercentOfCompany), show(in.ValueUSD), strconv.Itoa(int(in.Filers)), show(in.ChangePercent),
		show(in.Added), show(in.Reduced), show(in.Opened), show(in.Exited), show(in.DidNotReport),
	}, " "); s != want {
		t.Errorf("institutions = %s, want %s", s, want)
	}
	if want := []periodShares{{q2, 114_435_875}, {q3, 143_731_459}}; !slices.Equal(in.History, want) {
		t.Errorf("history = %v", in.History)
	}
	if c := *got.Company; c.SharesOutstanding != 234_963_092 || c.AsOf != "2026-10-20" || c.SourceURL != "https://www.sec.gov/beta" || !slices.Equal(c.Symbols, []string{"BETA"}) {
		t.Errorf("company = %+v", c)
	}
	m := got.Meta
	if m == nil || m.Source != "SEC filings" || m.SourceURL != pageURL || m.AsOf != q3 || !m.UpdatedAt.Equal(imported) ||
		m.Cadence != datameta.Quarterly || m.Stale {
		t.Errorf("meta = %+v", m)
	}
}

// Too few filers for a price, and nothing to compare with.
func TestStockWithOnePeriod(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q3}, seeded{symbol: "NEW", cik: 1, out: 1000, quarters: []seededQuarter{{shares: 100, filers: 5}}})
	seedHolders(t, a.Deps.DB, seededHolder{"NEW", "ONLY", []any{100}, 1.0})
	var got stockDTO
	body := a.get(stockPath+"NEW", &got)
	if got.Institutions == nil || got.Institutions.Shares != 100 {
		t.Fatalf("%s", body)
	}
	for _, field := range []string{"valueUsd", "changePercent", "added", "reduced", "opened", "exited", "didNotReport"} {
		if strings.Contains(body, `"`+field+`"`) {
			t.Errorf("%s in %s", field, body)
		}
	}
	var holders holdersDTO
	if body := a.get(stockPath+"NEW/holders", &holders); len(holders.Holders) != 1 || strings.Contains(body, "state") || strings.Contains(body, "changeShares") {
		t.Errorf("holders: %s", body)
	}
	var over overviewDTO
	if body := a.get(overviewPath, &over); over.Status != "ready" || over.Meta == nil {
		t.Errorf("overview: %s", body)
	}
}

func TestStockHistoryAcrossSplit(t *testing.T) {
	a := newAPI(t)
	s := beta()
	s.quarters = []seededQuarter{
		{shares: 100, price: 200, filers: 50},
		{shares: 1100, price: 21, filers: 50, split: 10}, // 10:1 inside this quarter
		{shares: 600, price: 42, filers: 50, split: 0.5}, // 1:2 inside this one
	}
	seedImport(t, a.Deps.DB, []string{q1, q2, q3}, s)
	want := []periodShares{{q1, 500}, {q2, 550}, {q3, 600}}
	if got := a.stock("BETA").Institutions; got == nil || !slices.Equal(got.History, want) {
		t.Errorf("history = %+v, want %v", got, want)
	}
}

func TestStockNotCovered(t *testing.T) {
	a := newAPI(t)
	check := func(when, symbol, want string) {
		t.Helper()
		body := a.get(stockPath+symbol, &stockDTO{})
		if exact := `{"symbol":"` + symbol + `","coverage":"` + want + `"}`; body != exact {
			t.Errorf("%s: %s, want %s", when, body, exact)
		}
		body = a.get(stockPath+symbol+"/holders", &holdersDTO{})
		if exact := `{"symbol":"` + symbol + `","coverage":"` + want + `","holders":[]}`; body != exact {
			t.Errorf("%s: %s, want %s", when, body, exact)
		}
	}
	exec(t, a.Deps.DB, `INSERT INTO own_securities VALUES ('Z9SMALL00', 'FEW', 'Few Inc', 'common', 7, now()),
		('Z9WARRANT', 'WARR', 'Warrant', 'other', 7, now()), ('Z9PREF000', 'FEW.PL', 'Few Inc', 'common', 7, now())`)
	check("empty tables", "BETA", "pending")
	check("empty tables", "FEW", "pending")
	check("empty tables", "MC.PA", "region_not_covered")
	check("empty tables", "BTC-USD", "pending")
	check("empty tables", "BAC-PL", "pending")

	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	check("4 filers", "FEW", "too_few_filers")
	check("a warrant", "WARR", "unknown_symbol")
	check("not in the filings we matched", "ZZZZ", "unknown_symbol")
	check("Paris", "MC.PA", "region_not_covered")
	check("a class in Stockholm", "VOLV-B.ST", "region_not_covered")
	check("a class", "ZZZ.B", "unknown_symbol")
	// Only a dot names an exchange.
	check("a crypto pair", "BTC-USD", "unknown_symbol")
	check("a preferred share", "BAC-PL", "unknown_symbol")
	check("a preferred share with 4 filers", "FEW-PL", "too_few_filers")
	if n := a.yahoo.count(); n != 0 {
		t.Errorf("asked Yahoo %d times", n)
	}
}

func TestUnusableSymbol(t *testing.T) {
	a := newAPI(t)
	for _, s := range []string{"%20", "AB%20C", "%5EGSPC", "A%2FB_C", "%C3%89", strings.Repeat("A", 21)} {
		for _, path := range []string{stockPath + s, stockPath + s + "/holders"} {
			r := a.Do(http.MethodGet, path, a.token, nil)
			if r.Status != http.StatusBadRequest || !strings.Contains(string(r.Body), `"code":"bad_request"`) {
				t.Errorf("%s: %d %s", path, r.Status, r.Body)
			}
		}
	}
	if got := a.stock(strings.Repeat("A", 20)); got.Coverage != "pending" {
		t.Errorf("20 letters: %+v", got)
	}
}

func TestStockSpellings(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, two("BRK.B", 1067983, 1000, 100, 200))
	for _, s := range []string{"BRK.B", "BRK-B", "BRK%2FB", "brk.b", "%20brk-b%20"} {
		if got := a.stock(s); got.Symbol != "BRK.B" || got.Coverage != "covered" {
			t.Errorf("%s: %+v", s, got)
		}
		var h holdersDTO
		if a.get(stockPath+s+"/holders", &h); h.Symbol != "BRK.B" || h.Coverage != "covered" {
			t.Errorf("%s holders: %+v", s, h)
		}
	}
}

func TestPercentRules(t *testing.T) {
	a := newAPI(t)
	adr, etf := two("TSM", 5, 1000, 100, 200), two("SPY", 6, 1000, 100, 200)
	adr.kind, etf.kind = KindADR, KindETF
	seedImport(t, a.Deps.DB, []string{q2, q3},
		two("GOOG", 2, 1000, 300, 300), two("GOOGL", 2, 1000, 340, 348),
		two("BRK.A", 1067983, 1000, 100, 200), two("BRK.B", 1067983, 1000, 100, 200),
		adr, etf,
		two("LENT", 3, 1000, 1000, 1040), two("NOCOUNT", 4, 0, 100, 200), two("NOCIK", 0, 0, 100, 200),
		two("EXACT", 8, 100_000, 100_001, 100_001),
	)
	for _, s := range []struct{ symbol, percent, note string }{
		{"GOOG", "64.8", ""},
		{"GOOGL", "64.8", ""},
		{"BRK.A", "none", "unequal_classes"},
		{"BRK.B", "none", "unequal_classes"},
		{"TSM", "none", "units_differ"},
		{"SPY", "none", "units_differ"},
		{"LENT", "104", "above_100"},
		{"NOCOUNT", "none", "share_count_missing"},
		{"NOCIK", "none", "share_count_missing"},
		{"EXACT", "100", ""}, // the note goes with the number shown
	} {
		seedHolders(t, a.Deps.DB, seededHolder{s.symbol, "BIG", []any{100, 150}, nil})
		got := a.stock(s.symbol)
		if got.Institutions == nil || show(got.Institutions.PercentOfCompany) != s.percent || got.Note != s.note {
			t.Errorf("%s: %+v note %q", s.symbol, got.Institutions, got.Note)
		}
		var h holdersDTO
		a.get(stockPath+s.symbol+"/holders", &h)
		if len(h.Holders) != 1 || (h.Holders[0].PercentOfCompany == nil) != (s.percent == "none") {
			t.Errorf("%s holders: %+v", s.symbol, h.Holders)
		}
	}
	if c := a.stock("GOOG").Company; c == nil || !slices.Equal(c.Symbols, []string{"GOOG", "GOOGL"}) {
		t.Errorf("Alphabet: %+v", c)
	}
	for _, s := range []string{"TSM", "BRK.B", "NOCOUNT"} {
		if c := a.stock(s).Company; c != nil {
			t.Errorf("the company of %s: %+v", s, c)
		}
	}
	// 150 of 1,000: this class only, not both.
	var h holdersDTO
	if a.get(stockPath+"GOOG/holders", &h); len(h.Holders) != 1 || show(h.Holders[0].PercentOfCompany) != "15" {
		t.Errorf("holder of GOOG: %+v", h.Holders)
	}
}

// JSON has no NaN or infinity: such a number is left out.
func TestNumbersJSONCannotHold(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	seedHolders(t, a.Deps.DB, seededHolder{"BETA", "BIG", []any{100, 150}, nil})
	exec(t, a.Deps.DB, `UPDATE own_stock_quarters SET change_percent = 'NaN', price = 'Infinity'`)
	exec(t, a.Deps.DB, `UPDATE own_holders SET book_percent = 'NaN'`)
	if in := a.stock("BETA").Institutions; in == nil || in.ChangePercent != nil || in.ValueUSD != nil {
		t.Errorf("%+v", in)
	}
	var h holdersDTO
	if a.get(stockPath+"BETA/holders", &h); len(h.Holders) != 1 || h.Holders[0].BookPercent != nil {
		t.Errorf("%+v", h)
	}
	// Postgres sorts NaN above every number, so it is a rise and a fall.
	var over overviewDTO
	if body := a.get(overviewPath, &over); len(over.Added) != 0 || len(over.Reduced) != 0 {
		t.Errorf("rankings: %s", body)
	}
}

func TestPercentHasNoMinusZero(t *testing.T) {
	v := -0.001
	if raw, err := json.Marshal(percent(&v)); err != nil || string(raw) != "0" {
		t.Errorf("%s %v", raw, err)
	}
}

func TestStale(t *testing.T) {
	in := filings{periods: []time.Time{day(q3)}}
	for on, want := range map[string]bool{"2027-03-19": false, "2027-03-20": true} { // 170 and 171 days
		if got := in.meta(day(on).Add(23 * time.Hour)).Stale; got != want {
			t.Errorf("%s: %v", on, got)
		}
	}
}

func (a *api) personalToken(scopes ...auth.Scope) string {
	a.t.Helper()
	token := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(a.t, a.Deps.DB, `INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
		VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`, uuid.New(), a.user, auth.SHA256Hex(token), scopes)
	return token
}

func (a *api) hold(user uuid.UUID, category string, symbols ...string) {
	a.t.Helper()
	for _, s := range symbols {
		list := uuid.New()
		exec(a.t, a.Deps.DB, `INSERT INTO portfolio_lists (id, user_id, name, created_at) VALUES ($1, $2, $3, now())`, list, user, list.String())
		exec(a.t, a.Deps.DB, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, category, portfolio_list_id)
			VALUES ($1, $2, $3, 1, 1, '2026-01-01', now(), $4::text::asset_category, $5)`, uuid.New(), user, s, category, list)
	}
}

func (a *api) watch(user uuid.UUID, status string, symbols ...string) {
	a.t.Helper()
	list := uuid.New()
	exec(a.t, a.Deps.DB, `INSERT INTO watchlist_lists (id, user_id, name, created_at) VALUES ($1, $2, $3, now())`, list, user, list.String())
	for _, s := range symbols {
		exec(a.t, a.Deps.DB, `INSERT INTO watchlist_items (id, user_id, symbol, created_at, status, watchlist_list_id)
			VALUES ($1, $2, $3, now(), $4, $5)`, uuid.New(), user, s, status, list)
	}
}

func linesOf(lines []stockLine) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Symbol + " " + l.Coverage
		if l.ChangePercent != nil {
			out[i] += " " + show(l.ChangePercent)
		}
	}
	return strings.Join(out, ", ")
}

func TestOverviewYours(t *testing.T) {
	a := newAPI(t)
	other := a.CreateUser("other@example.com")
	a.hold(a.user, "stock", "beta", "BETA", "BRK-B", " MC.PA ")
	a.hold(a.user, "etf", "SPY")
	a.watch(a.user, "active", "BETA", "BRK/B", "ZZZZ", "FEW", "^GSPC", "AAPL", "BTC-USD", "SAP-DE")
	a.watch(a.user, "active", "SAP.DE")
	a.watch(a.user, "exited", "SOLD")
	a.watch(a.user, "archived", "TSLA")
	a.hold(other, "stock", "NVDA")
	a.watch(other, "active", "MSFT")
	exec(t, a.Deps.DB, `INSERT INTO own_securities VALUES ('Z9SMALL00', 'FEW', 'Few Inc', 'common', 7, now())`)

	var got overviewDTO
	body := a.get(overviewPath, &got)
	want := "AAPL pending, BETA pending, BRK-B pending, BTC-USD pending, FEW pending, MC.PA region_not_covered, SAP.DE region_not_covered, ZZZZ pending"
	if got.Status != "pending" || linesOf(got.Yours) != want || strings.Contains(body, "meta") ||
		!strings.Contains(body, `"added":[],"reduced":[]`) {
		t.Errorf("pending: %s", body)
	}

	seedImport(t, a.Deps.DB, []string{q2, q3}, beta(), two("BRK.B", 1067983, 1000, 200, 100))
	got = overviewDTO{}
	body = a.get(overviewPath, &got)
	want = "AAPL unknown_symbol, BETA covered 25.6, BRK.B covered -50, BTC-USD unknown_symbol, FEW too_few_filers, " +
		"MC.PA region_not_covered, SAP.DE region_not_covered, ZZZZ unknown_symbol"
	if got.Status != "ready" || linesOf(got.Yours) != want || got.Meta == nil || got.Meta.AsOf != q3 {
		t.Fatalf("ready: %s", body)
	}
	if b := got.Yours[1]; b.Name == nil || *b.Name != "BETA Inc" || show(b.Added) != "3" || show(b.Reduced) != "2" {
		t.Errorf("BETA: %+v", b)
	}
}

// A stock can be covered and have no change figures.
func TestOverviewWithoutChange(t *testing.T) {
	a := newAPI(t)
	spun := two("SPUN", 5, 1_000_000_000, 100, 900)
	spun.quarters[1].change = nil
	seedImport(t, a.Deps.DB, []string{q2, q3}, spun)
	a.watch(a.user, "active", "SPUN")
	var got overviewDTO
	body := a.get(overviewPath, &got)
	if len(got.Added) != 0 || len(got.Reduced) != 0 || !strings.Contains(body, `"added":[],"reduced":[]`) ||
		!strings.Contains(body, `"yours":[{"symbol":"SPUN","name":"SPUN Inc","coverage":"covered"}]`) {
		t.Errorf("%s", body)
	}
	exec(t, a.Deps.DB, `UPDATE own_stock_quarters SET change_percent = 1, added = 1, reduced = 0 WHERE period = '2026-09-30'`)
	got = overviewDTO{}
	if body = a.get(overviewPath, &got); len(got.Added) != 1 { // nothing else kept it out
		t.Errorf("with a change: %s", body)
	}
}

// Opening a line gives the reason the line gave.
func TestOverviewYoursAgreesWithStock(t *testing.T) {
	a := newAPI(t)
	a.hold(a.user, "stock", "BRK-B", "btc-usd", "MC.PA", " BAC-PL ")
	a.watch(a.user, "active", "BRK.B", "BAC-PL", "BAC.C", "ZZZZ")
	agree := func(want string) {
		t.Helper()
		var got overviewDTO
		a.get(overviewPath, &got)
		if s := linesOf(got.Yours); s != want {
			t.Errorf("yours = %s, want %s", s, want)
		}
		for _, l := range got.Yours {
			if s := a.stock(l.Symbol); s.Symbol != l.Symbol || s.Coverage != l.Coverage {
				t.Errorf("%s %s in yours, %s %s on its own", l.Symbol, l.Coverage, s.Symbol, s.Coverage)
			}
			var h holdersDTO
			if a.get(stockPath+l.Symbol+"/holders", &h); h.Symbol != l.Symbol || h.Coverage != l.Coverage {
				t.Errorf("%s %s in yours, holders say %s %s", l.Symbol, l.Coverage, h.Symbol, h.Coverage)
			}
		}
	}
	agree("BAC-PL pending, BAC.C region_not_covered, BRK-B pending, BTC-USD pending, MC.PA region_not_covered, ZZZZ pending")
	seedImport(t, a.Deps.DB, []string{q2, q3}, two("BRK.B", 1067983, 1000, 200, 100))
	agree("BAC-PL unknown_symbol, BAC.C region_not_covered, BRK.B covered -50, BTC-USD unknown_symbol, MC.PA region_not_covered, ZZZZ unknown_symbol")
}

// Only open positions in active, actual portfolios.
func TestOverviewYoursHasRealHoldingsOnly(t *testing.T) {
	a := newAPI(t)
	a.hold(a.user, "stock", "REAL", "ARCHIVED", "WHATIF", "EMPTY")
	portfolio := `UPDATE portfolio_lists SET %s WHERE id = (SELECT portfolio_list_id FROM stocks WHERE symbol = $1)`
	exec(t, a.Deps.DB, fmt.Sprintf(portfolio, "archived_at = now()"), "ARCHIVED")
	exec(t, a.Deps.DB, fmt.Sprintf(portfolio, "mode = 'hypothetical'"), "WHATIF")
	exec(t, a.Deps.DB, `UPDATE stocks SET shares = 0 WHERE symbol = 'EMPTY'`)
	var got overviewDTO
	a.get(overviewPath, &got)
	if s := linesOf(got.Yours); s != "REAL pending" {
		t.Errorf("yours = %s", s)
	}
}

func TestOverviewYoursIsLimited(t *testing.T) {
	a := newAPI(t)
	symbols := make([]string, 201)
	for i := range symbols {
		symbols[i] = "S" + strconv.Itoa(1000+i)
	}
	slices.Reverse(symbols)
	a.watch(a.user, "active", symbols...)
	var got overviewDTO
	a.get(overviewPath, &got)
	if len(got.Yours) != 200 || got.Yours[0].Symbol != "S1000" || got.Yours[199].Symbol != "S1199" {
		t.Errorf("%d lines", len(got.Yours))
	}
}

// A token that may not read the portfolio or the watchlist learns nothing
// about them here either.
func TestOverviewYoursFollowsTokenScopes(t *testing.T) {
	a := newAPI(t)
	a.hold(a.user, "stock", "HELD")
	a.watch(a.user, "active", "WATCHED")
	for _, c := range []struct {
		scopes []auth.Scope
		want   string
	}{
		{[]auth.Scope{auth.ScopeMarketRead}, ""},
		{[]auth.Scope{auth.ScopeMarketRead, auth.ScopePortfolioRead}, "HELD pending"},
		{[]auth.Scope{auth.ScopeMarketRead, auth.ScopeWatchlistRead}, "WATCHED pending"},
	} {
		a.token = a.personalToken(c.scopes...)
		var got overviewDTO
		a.get(overviewPath, &got)
		if linesOf(got.Yours) != c.want {
			t.Errorf("%v: %s", c.scopes, linesOf(got.Yours))
		}
	}
}

// ranked is worth $1B at the end of the quarter unless changed.
func ranked(symbol string, cik, before, now int64) seeded {
	return two(symbol, cik, 50_000_000, before, now)
}

func TestRankingsSkipTiny(t *testing.T) {
	a := newAPI(t)
	small := ranked("SMALL", 1, 100, 500)
	small.out--
	fewNow, fewBefore, fund := ranked("FEWNOW", 2, 100, 500), ranked("FEWBEF", 3, 100, 500), ranked("FUND", 4, 100, 500)
	fewNow.quarters[1].filers, fewBefore.quarters[0].filers, fund.kind = 24, 24, KindETF
	enough := ranked("ENOUGH", 5, 100, 110)
	enough.quarters[0].filers, enough.quarters[1].filers = 25, 25
	noPrice, listed := ranked("NOPRICE", 6, 100, 500), ranked("LISTED", 7, 100, 500)
	noPrice.quarters[1].price, listed.quarters = 0, listed.quarters[1:]
	second := ranked("CLASSB", 8, 100, 900) // less widely held than CLASSA
	second.quarters[1].filers = 100
	seedImport(t, a.Deps.DB, []string{q2, q3}, small, fewNow, fewBefore, fund, enough, noPrice, listed, second,
		ranked("CLASSA", 8, 100, 120), ranked("BRK.B", 1067983, 100, 900), ranked("SAME", 9, 100, 100),
		ranked("FELL", 10, 100, 80), ranked("CRASHED", 11, 100, 10))
	var got overviewDTO
	a.get(overviewPath, &got)
	if s := linesOf(got.Added); s != "CLASSA covered 20, ENOUGH covered 10" {
		t.Fatalf("added = %s", s)
	}
	if s := linesOf(got.Reduced); s != "CRASHED covered -90, FELL covered -20" {
		t.Errorf("reduced = %s", s)
	}
	if l := got.Added[0]; l.Name == nil || *l.Name != "CLASSA Inc" || show(l.Added) != "3" || show(l.Reduced) != "2" {
		t.Errorf("%+v", l)
	}
}

func TestRankingsHaveTen(t *testing.T) {
	a := newAPI(t)
	var stocks []seeded
	for i := range int64(12) {
		stocks = append(stocks, ranked("UP"+strconv.Itoa(int(10+i)), 100+i, 1000, 1010+i*10), ranked("DOWN"+strconv.Itoa(int(10+i)), 200+i, 1000, 990-i*10))
	}
	seedImport(t, a.Deps.DB, []string{q2, q3}, stocks...)
	var got overviewDTO
	a.get(overviewPath, &got)
	if len(got.Added) != 10 || got.Added[0].Symbol != "UP21" || got.Added[9].Symbol != "UP12" {
		t.Errorf("added = %s", linesOf(got.Added))
	}
	if len(got.Reduced) != 10 || got.Reduced[0].Symbol != "DOWN21" || got.Reduced[9].Symbol != "DOWN12" {
		t.Errorf("reduced = %s", linesOf(got.Reduced))
	}
}

// interrupter runs then once, right after the first query that reads own_imports.
type interrupter struct {
	once sync.Once
	then func()
}

type readsImports struct{}

func (i *interrupter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, readsImports{}, strings.Contains(q.SQL, "FROM own_imports"))
}

func (i *interrupter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if reads, _ := ctx.Value(readsImports{}).(bool); reads {
		i.once.Do(i.then)
	}
}

// An import that commits while a request reads: the answer is from before it,
// and the connection is back before Yahoo is asked.
func TestOneSnapshot(t *testing.T) {
	for _, path := range []string{stockPath + "BETA", stockPath + "BETA/holders", overviewPath} {
		t.Run(path, func(t *testing.T) {
			var i interrupter
			a := newAPI(t, func(d *server.Deps) {
				cfg := d.DB.Config()
				cfg.ConnConfig.Tracer = &i
				pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pool.Close)
				d.DB = pool
			})
			i.then = func() {} // for the seeding below
			a.hold(a.user, "stock", "BETA")
			seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
			seedHolders(t, a.Deps.DB, seededHolder{"BETA", "BIG", []any{100, 150}, nil})
			i.once = sync.Once{}
			replaced := false
			i.then = func() {
				replaced = true
				for _, table := range []string{"own_stocks", "own_stock_quarters", "own_holders", "own_securities"} {
					exec(t, a.Deps.DB, `DELETE FROM `+table)
				}
				seedImport(t, a.Deps.DB, []string{q1, q2, q3}, two("OTHER", 1, 1000, 100, 200))
			}
			a.yahoo.onRequest = func(*http.Request) {
				if n := a.Deps.DB.Stat().AcquiredConns(); n != 0 {
					t.Errorf("%d connections held while asking Yahoo", n)
				}
			}
			body := a.get(path, &struct{}{})
			if !replaced {
				t.Fatal("nothing was replaced during the request")
			}
			if !strings.Contains(body, `"coverage":"covered"`) || strings.Contains(body, "OTHER") {
				t.Errorf("mixed: %s", body)
			}
		})
	}
}

func TestNoCusipInResponses(t *testing.T) {
	a := newAPI(t)
	a.hold(a.user, "stock", "BETA", "FEW", "ZZZZ")
	exec(t, a.Deps.DB, `INSERT INTO own_securities VALUES ($1, 'FEW', 'Few Inc', 'common', 7, now())`, codeOf("FEW"))
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta(), two("BROKEN", 2, 1000, 100, 200), ranked("UP", 3, 100, 200))
	seedHolders(t, a.Deps.DB, seededHolder{"BETA", "BIG", []any{100, 150}, 1.5}, seededHolder{"BROKEN", "BIG", []any{100}, nil})
	var all strings.Builder
	for _, p := range []string{overviewPath, stockPath + "BETA", stockPath + "BETA/holders", stockPath + "FEW", stockPath + "BROKEN/holders"} {
		all.Write(a.Do(http.MethodGet, p, a.token, nil).Body)
	}
	all.WriteString(a.log.String())
	text := all.String()
	if !strings.Contains(text, "BROKEN") || !strings.Contains(text, "UP Inc") {
		t.Fatalf("the requests did not reach the data: %s", text)
	}
	for _, s := range []string{"BETA", "FEW", "BROKEN", "UP"} {
		if strings.Contains(text, codeOf(s)) {
			t.Errorf("the code of %s was shown", s)
		}
	}
}

func TestInsight(t *testing.T) {
	number := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		holdings, price *float64
		want            string
	}{
		{number(25.6), number(-22.4), "added_price_fell"},
		{number(1), number(1), "added_price_rose"},
		{number(-1), number(-1), "reduced_price_fell"},
		{number(-3), number(8), "reduced_price_rose"},
		{number(0.99), number(8), ""},
		{number(8), number(-0.99), ""},
		{nil, number(8), ""},
		{number(8), nil, ""},
	} {
		if got := insightOf(c.holdings, c.price); got != c.want {
			t.Errorf("%s and %s: %q, want %q", show(c.holdings), show(c.price), got, c.want)
		}
	}
}
