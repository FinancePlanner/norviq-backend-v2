package dashboard

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

var fxNow = time.Date(2026, 3, 16, 15, 30, 0, 0, time.UTC)

// fxQuotes are the live quotes the cross-portfolio run reads.
type fxQuotes map[string]marketdata.QuoteResponse

func (m fxQuotes) QuoteBatch(_ context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	out := marketdata.QuoteBatchResponse{Quotes: []marketdata.QuoteResponse{}}
	for _, sym := range symbols {
		if q, ok := m[strings.ToUpper(sym)]; ok {
			out.Quotes = append(out.Quotes, q)
		}
	}
	return out, nil
}

func liveQuote(symbol, currency string, price, change float64) marketdata.QuoteResponse {
	pct := change / (price - change) * 100
	return marketdata.QuoteResponse{Symbol: symbol, Currency: currency, CurrentPrice: price, Change: &change, PercentChange: &pct}
}

// fxSeed is the statistics brief's two-list user around fxNow: list A (the
// default) holds AAPL 10 × 90 USD, list B holds NOVO 2 × 650 DKK. Cached
// quotes AAPL 100 USD and NOVO 700 DKK, the day before's closes 98 and 686;
// live quotes the same with changes +2 USD and +14 DKK. The display currency
// is EUR, with EUR→USD 1.25 and EUR→DKK 7.0 stored.
func (a *fxDashApp) fxSeed(t *testing.T) (listA, listB uuid.UUID) {
	t.Helper()
	listA, listB = uuid.New(), uuid.New()
	a.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $3, 'A', true, now()), ($2, $3, 'B', false, now())`, listA, listB, a.user)
	a.exec(t, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, a.user)
	a.stock(t, listA, "AAPL", 10, 90)
	a.stock(t, listB, "NOVO", 2, 650)
	for _, q := range []struct {
		sym, ccy     string
		price, close float64
	}{{"AAPL", "USD", 100, 98}, {"NOVO", "DKK", 700, 686}} {
		a.exec(t, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'p', $2, $3, $4, '2026-03-16T10:00:00Z', now())`,
			uuid.New(), q.sym, q.ccy, q.price)
		a.exec(t, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at) VALUES ($1, $2, '2026-03-15', $3, $3, $3, $3, now())`,
			uuid.New(), q.sym, q.close)
		a.quotes[q.sym] = liveQuote(q.sym, q.ccy, q.price, q.price-q.close)
	}
	for quote, rate := range map[string]string{"USD": "1.25", "DKK": "7.0"} {
		a.exec(t, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', $1, $2::numeric)`, quote, rate)
	}
	return listA, listB
}

func (a *fxDashApp) stock(t *testing.T, list uuid.UUID, symbol string, shares, price float64) {
	t.Helper()
	a.stockCcy(t, list, symbol, shares, price, nil)
}

func (a *fxDashApp) stockCcy(t *testing.T, list uuid.UUID, symbol string, shares, price float64, currency *string) {
	t.Helper()
	a.exec(t, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES ($1, $2, $3, $4, $5, '2025-01-01', now(), $6, $7)`, uuid.New(), a.user, symbol, shares, price, list, currency)
}

// realStats is the statistics repository over the app's database at fxNow,
// its cross-portfolio run on the app's live quotes.
func (a *fxDashApp) realStats() *statistics.Repository {
	return statistics.NewRepository(a.Deps.DB, statistics.CrossWith(a.Deps, a.quotes)).WithClock(func() time.Time { return fxNow })
}

// fxDashApp is a dashApp with the live quotes its cross-portfolio run reads.
type fxDashApp struct {
	*dashApp
	quotes fxQuotes
}

// lazyStats is the real repository, built once the app (and so its
// database) exists.
type lazyStats struct{ repo *statistics.Repository }

func (l *lazyStats) Overview(ctx context.Context, userID uuid.UUID, opts statistics.QueryOptions) (statistics.ViewModel, error) {
	return l.repo.Overview(ctx, userID, opts)
}

// newRealDashApp mounts the feature over the real statistics overview, with
// stubbed sentiment and no AI summary.
func newRealDashApp(t *testing.T) *fxDashApp {
	t.Helper()
	st := newState()
	stats := &lazyStats{}
	app := testutil.NewApp(t, []server.Feature{Feature{Stats: stats, Insights: st, Market: noMarket{}, AI: &AI{}}})
	user := app.CreateUser("dash-fx-" + uuid.NewString() + "@example.com")
	a := &fxDashApp{dashApp: &dashApp{App: app, state: st, token: app.Token(user), user: user}, quotes: fxQuotes{}}
	stats.repo = a.realStats()
	return a
}

func (a *fxDashApp) dashboard(t *testing.T) Response {
	t.Helper()
	r := a.Do(http.MethodGet, "/v1/dashboard", a.token, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("dashboard: %d %s", r.Status, r.Body)
	}
	var out Response
	r.JSON(t, &out)
	return out
}

// Characterisation: the dashboard over the real statistics overview with the
// flag off, as the code before display currency returns it. The day change
// is implied by each holding's rounded daily percent (2.04 %), so it is
// 19.99 + 27.99, not the quotes' 20 + 28.
func TestDashboardFlagOffDailyChangeLiteral(t *testing.T) {
	a := newRealDashApp(t)
	a.fxSeed(t)
	svc := &Service{Stats: a.realStats()}
	got, err := svc.Dashboard(t.Context(), a.user)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalValue != 2400 || got.DailyChange != 47.98 || got.DailyChangePercent != 2.04 {
		t.Fatalf("%+v", got)
	}
	if len(got.TopPerformers) != 2 || got.TopPerformers[0].Symbol != "AAPL" || got.TopPerformers[0].Change != 19.99 ||
		got.TopPerformers[1].Symbol != "NOVO" || got.TopPerformers[1].Change != 27.99 {
		t.Fatalf("performers %+v", got.TopPerformers)
	}
}

// get is the raw body of an authenticated GET.
func (a *fxDashApp) get(t *testing.T, path string) []byte {
	t.Helper()
	r := a.Do(http.MethodGet, path, a.token, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("%s: %d %s", path, r.Status, r.Body)
	}
	return r.Body
}

// keysOf decodes a JSON object and returns it with its keys, sorted.
func keysOf(t *testing.T, body []byte) (map[string]json.RawMessage, []string) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return m, keys
}

// asOfRE matches why-moved's wall-clock asOf.
var asOfRE = regexp.MustCompile(`"asOf":"[^"]*"`)

// Characterisation over HTTP: GET /v1/dashboard with the flag off on the
// statistics brief's data is, byte for byte, what the code before display
// currency returns, plus currency and displayCurrencySource as JSON null.
func TestDashboardFlagOffLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	a := newRealDashApp(t)
	a.fxSeed(t)
	body := a.get(t, "/v1/dashboard")
	const want = `{"totalValue":2400,"dailyChange":47.98,"dailyChangePercent":2.04,` +
		`"topPerformers":[{"symbol":"AAPL","change":19.99,"changePercent":2.04},{"symbol":"NOVO","change":27.99,"changePercent":2.04}],` +
		`"bottomPerformers":[{"symbol":"AAPL","change":19.99,"changePercent":2.04},{"symbol":"NOVO","change":27.99,"changePercent":2.04}],` +
		`"sectorAllocation":[{"sector":"Unknown","value":2400,"percent":100}],` +
		`"currency":null,"displayCurrencySource":null}`
	if string(body) != want {
		t.Fatalf("body\n got %s\nwant %s", body, want)
	}
	m, keys := keysOf(t, body)
	if got := strings.Join(keys, ","); got != "bottomPerformers,currency,dailyChange,dailyChangePercent,displayCurrencySource,sectorAllocation,topPerformers,totalValue" {
		t.Fatalf("keys %s", got)
	}
	if string(m["currency"]) != "null" || string(m["displayCurrencySource"]) != "null" {
		t.Fatalf("labels %s %s", m["currency"], m["displayCurrencySource"])
	}
}

// Characterisation over HTTP: why-moved with the flag off on the same data,
// byte for byte apart from the wall-clock asOf, plus currency as JSON null.
func TestWhyMovedFlagOffLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	a := newRealDashApp(t)
	a.fxSeed(t)
	body := asOfRE.ReplaceAll(a.get(t, "/v1/dashboard/why-moved"), []byte(`"asOf":"-"`))
	const want = `{"asOf":"-","portfolioChangePercent":2.04,"portfolioChangeValue":47.98,` +
		`"movers":[{"symbol":"NOVO","changePercent":2.04,"contribution":27.99,"weightPercent":58.33},` +
		`{"symbol":"AAPL","changePercent":2.04,"contribution":19.99,"weightPercent":41.67}],` +
		`"context":{"indices":[],"topics":[]},"currency":null}`
	if string(body) != want {
		t.Fatalf("body\n got %s\nwant %s", body, want)
	}
	m, keys := keysOf(t, body)
	if got := strings.Join(keys, ","); got != "asOf,context,currency,movers,portfolioChangePercent,portfolioChangeValue" {
		t.Fatalf("keys %s", got)
	}
	if string(m["currency"]) != "null" {
		t.Fatalf("currency %s", m["currency"])
	}
}

// With the flag on the dashboard carries the statistics run's display
// currency, where it came from and the FX provenance; no currency lacks a
// rate, so fxMissing is absent.
func TestDashboardFlagOnCarriesCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	a.fxSeed(t)
	body := a.get(t, "/v1/dashboard")
	m, keys := keysOf(t, body)
	if got := strings.Join(keys, ","); got != "bottomPerformers,currency,dailyChange,dailyChangePercent,displayCurrencySource,fx,sectorAllocation,topPerformers,totalValue" {
		t.Fatalf("keys %s", got)
	}
	var got Response
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Currency == nil || *got.Currency != "EUR" || got.DisplayCurrencySource == nil || *got.DisplayCurrencySource != "user" ||
		got.TotalValue != 1000 || got.DailyChange != 20 {
		t.Fatalf("%s", body)
	}
	if got.Fx == nil || !got.Fx.Converted || got.Fx.Source == nil || *got.Fx.Source != "ECB" || got.Fx.AsOf == nil || *got.Fx.AsOf != "2026-03-16" {
		t.Fatalf("fx %s", m["fx"])
	}
}

// With the flag on a holding in a currency with no rate is left out of the
// dashboard's totals, never counted 1:1, and its currency is in fxMissing.
func TestDashboardFlagOnListsFxMissing(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	listA, _ := a.fxSeed(t)
	a.stock(t, listA, "NESN", 4, 80)
	a.quotes["NESN"] = liveQuote("NESN", "CHF", 90, 1)
	body := a.get(t, "/v1/dashboard")
	var got Response
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.FxMissing, ",") != "CHF" || got.TotalValue != 1000 || got.DailyChange != 20 || got.Currency == nil || *got.Currency != "EUR" {
		t.Fatalf("%s", body)
	}
}

// With the flag on why-moved is in the display currency: the change value
// and each mover's contribution are EUR, and the response says so.
func TestWhyMovedFlagOnConverted(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	a.fxSeed(t)
	body := a.get(t, "/v1/dashboard/why-moved")
	var got WhyMovedResponse
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Currency == nil || *got.Currency != "EUR" || got.PortfolioChangeValue == nil || *got.PortfolioChangeValue != 20 || len(got.Movers) != 2 ||
		got.Movers[0].Symbol != "AAPL" || *got.Movers[0].Contribution != 16 || got.Movers[1].Symbol != "NOVO" || *got.Movers[1].Contribution != 4 {
		t.Fatalf("%s", body)
	}
}

// With the flag on the dashboard's day change is the run's absolute change in
// EUR, 16 + 4, and so are each performer's and why-moved's figures.
func TestDashboardFlagOnDailyChange(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	a.fxSeed(t)
	got := a.dashboard(t)
	if got.TotalValue != 1000 || got.DailyChange != 20 || got.DailyChangePercent != 2.04 {
		t.Fatalf("%+v", got)
	}
	if len(got.TopPerformers) != 2 || got.TopPerformers[0].Change != 16 || got.TopPerformers[1].Change != 4 {
		t.Fatalf("performers %+v", got.TopPerformers)
	}
	if len(got.SectorAllocation) != 1 || got.SectorAllocation[0].Value != 1000 {
		t.Fatalf("sectors %+v", got.SectorAllocation)
	}
	w := a.whyMoved(t)
	if w.PortfolioChangeValue == nil || *w.PortfolioChangeValue != 20 || len(w.Movers) != 2 ||
		w.Movers[0].Symbol != "AAPL" || *w.Movers[0].Contribution != 16 || w.Movers[1].Symbol != "NOVO" || *w.Movers[1].Contribution != 4 {
		t.Fatalf("why-moved %+v", w)
	}
}

// A symbol held in two currencies is two rows: both appear among the
// dashboard's performers, and why-moved's contributions still sum exactly to
// its change value and to the dashboard's day change.
func TestDashboardFlagOnTwoRowsPerSymbol(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	listA, listB := a.fxSeed(t)
	usd, dkk := "USD", "DKK"
	a.stockCcy(t, listA, "XOM", 2, 50, &usd)
	a.stockCcy(t, listB, "XOM", 3, 300, &dkk)
	a.quotes["XOM"] = liveQuote("XOM", "USD", 60, 1)
	// The DKK lot's quote is another listing's; its DKK close prices it.
	a.exec(t, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ('XOM', '2026-03-13', 300, 300, 300, 300, 300, 'DKK', 'test')`)

	got := a.dashboard(t)
	xoms := 0
	for _, p := range got.TopPerformers {
		if p.Symbol == "XOM" {
			xoms++
		}
	}
	// XOM USD 2 × 60 = 120 USD = 96 EUR (+1.60), XOM DKK 3 × 300 = 900 DKK
	// = 128.57 EUR (no day change).
	if xoms != 2 || got.TotalValue != 1224.57 || got.DailyChange != 21.6 {
		t.Fatalf("%+v", got)
	}
	w := a.whyMoved(t)
	sum := 0.0
	for _, m := range w.Movers {
		sum += *m.Contribution
	}
	if w.PortfolioChangeValue == nil || len(w.Movers) != 3 || math.Round(sum*100)/100 != *w.PortfolioChangeValue || *w.PortfolioChangeValue != got.DailyChange {
		t.Fatalf("why-moved %+v (sum %v)", w, sum)
	}

	// The calendar: price_history holds the USD listing's closes (as the
	// cached quote says), so both XOM lots take them at USD→EUR, whatever
	// the lot's own currency. Day P&L: AAPL 10 × 2 USD = 16, NOVO 2 × 14 DKK
	// = 4, XOM 2 × 1 USD = 1.60 and 3 × 1 USD = 2.40 EUR.
	a.exec(t, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'p', 'XOM', 'USD', 60, '2026-03-16T10:00:00Z', now())`, uuid.New())
	for _, b := range []struct {
		sym, date string
		close     float64
	}{{"AAPL", "2026-03-14", 96}, {"NOVO", "2026-03-14", 672}, {"XOM", "2026-03-14", 59}, {"XOM", "2026-03-15", 60}} {
		a.exec(t, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at) VALUES ($1, $2, $3, $4, $4, $4, $4, now())`,
			uuid.New(), b.sym, b.date, b.close)
	}
	m, err := a.realStats().Overview(t.Context(), a.user, overviewOptions(""))
	if err != nil {
		t.Fatal(err)
	}
	if cal := m.ImportedStocks.CalendarPerformance; len(cal) != 2 || cal[1].Pnl != 24 {
		t.Fatalf("calendar %+v", cal)
	}
}

// With the flag on a holding whose day change rounds to a 0.00 % move still
// moved the portfolio: it is a mover, and the contributions sum to the
// change value. BIG 1000 × 1000 USD moves 0.04 USD a share (0.004 %), 32 EUR.
func TestWhyMovedFlagOnTinyPercentIsAMover(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	listA, _ := a.fxSeed(t)
	a.stock(t, listA, "BIG", 1000, 900)
	a.quotes["BIG"] = liveQuote("BIG", "USD", 1000, 0.04)

	w := a.whyMoved(t)
	sum, big := 0.0, false
	for _, m := range w.Movers {
		sum += *m.Contribution
		big = big || m.Symbol == "BIG" && *m.Contribution == 32 && m.ChangePercent == 0
	}
	if w.PortfolioChangeValue == nil || *w.PortfolioChangeValue != 52 || !big || len(w.Movers) != 3 || math.Round(sum*100)/100 != 52 {
		t.Fatalf("why-moved %+v (sum %v)", w, sum)
	}
}

// The why-moved AI cache key carries the display currency while FX valuation
// is enabled, so a currency change never serves a summary of old amounts;
// without one it is the key as before.
func TestWhyMovedCacheKey(t *testing.T) {
	user := uuid.New()
	if got := whyMovedCacheKey(user, nil); got != "whymoved:ai:v1:"+apijson.FormatUUID(user) {
		t.Fatalf("legacy %q", got)
	}
	eur := "EUR"
	if got := whyMovedCacheKey(user, &eur); got != "whymoved:ai:v1:"+apijson.FormatUUID(user)+":EUR" {
		t.Fatalf("display %q", got)
	}
}

// With the flag on a holding with no quote and no recent close is left out of
// the dashboard's totals and named in unpriced.
func TestDashboardFlagOnListsUnpriced(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	listA, _ := a.fxSeed(t)
	a.stock(t, listA, "GHOST", 5, 40)
	body := a.get(t, "/v1/dashboard")
	var got Response
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"unpriced":["GHOST"]`) || got.TotalValue != 1000 || got.DailyChange != 20 || len(got.FxMissing) != 0 {
		t.Fatalf("%s", body)
	}
}

// /v1/dashboard carries no calendar, so a currency only the statistics
// calendar lacked a rate for is not in its fxMissing; the statistics
// overview, which carries the calendar, lists it. NESN is priced from its EUR
// live quote; its closes are in CHF (its cached quote), which has no rate.
func TestDashboardFxMissingOmitsCalendarOnly(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	a := newRealDashApp(t)
	listA, _ := a.fxSeed(t)
	a.stock(t, listA, "NESN", 1, 80)
	a.exec(t, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'p', 'NESN', 'CHF', 95, '2026-03-16T10:00:00Z', now())`, uuid.New())
	for date, close := range map[string]float64{"2026-03-14": 90, "2026-03-15": 100} {
		a.exec(t, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at) VALUES ($1, 'NESN', $2, $3, $3, $3, $3, now())`, uuid.New(), date, close)
	}
	a.quotes["NESN"] = liveQuote("NESN", "EUR", 100, 0)

	overview, err := a.realStats().Overview(t.Context(), a.user, overviewOptions(""))
	if err != nil {
		t.Fatal(err)
	}
	if got := overview.DTO().FxMissing; len(got) != 1 || got[0] != "CHF" {
		t.Fatalf("statistics overview fxMissing %v", got)
	}
	if got := a.dashboard(t); len(got.FxMissing) != 0 || got.TotalValue != 1100 {
		t.Fatalf("dashboard fxMissing %v total %v", got.FxMissing, got.TotalValue)
	}
}
