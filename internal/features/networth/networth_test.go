package networth_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/networth"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/server"
	"norviq-api/internal/store/portfoliodb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// MARK: - harness

type stubQuotes struct {
	quotes map[string]marketdata.QuoteResponse
}

func (s *stubQuotes) QuoteBatch(_ context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	if s.quotes == nil {
		return marketdata.QuoteBatchResponse{}, errors.New("provider down")
	}
	out := marketdata.QuoteBatchResponse{Quotes: []marketdata.QuoteResponse{}}
	for _, sym := range symbols {
		if q, ok := s.quotes[strings.ToUpper(sym)]; ok {
			out.Quotes = append(out.Quotes, q)
		}
	}
	return out, nil
}

// countingCross counts the cross-portfolio runs the route makes.
type countingCross struct {
	inner statistics.CrossValuer
	n     *int
}

func (c countingCross) ValueAcross(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string, rates fx.Rates, asOf time.Time) (portfolio.CrossValuation, error) {
	*c.n++
	return c.inner.ValueAcross(ctx, db, userID, acceptLanguage, rates, asOf)
}

// harness mounts the portfolio routes beside net worth, so the summary and
// the performance series can be compared over HTTP, and counts the runs and
// series net worth reads.
type harness struct {
	*testutil.App
	quotes       *stubQuotes
	runs, series int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	// One clock for the fixtures and the handlers: "today" cannot move
	// between seeding and the request, even across midnight UTC.
	pinned, restore := time.Now().UTC(), portfolios.Now
	portfolios.Now = func() time.Time { return pinned }
	t.Cleanup(func() { portfolios.Now = restore })
	h := &harness{quotes: &stubQuotes{}}
	h.App = testutil.NewApp(t, []server.Feature{
		portfolio.Feature{Quotes: h.quotes},
		networth.Feature{
			Cross: func(d *server.Deps) statistics.CrossValuer {
				return countingCross{inner: statistics.CrossWith(d, h.quotes), n: &h.runs}
			},
			Series: func(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, display string, rates fx.Rates, from, to time.Time) (portfolio.Series, error) {
				h.series++
				return portfolio.CrossSeries(ctx, db, userID, display, rates, from, to)
			},
		},
	})
	return h
}

func (h *harness) exec(sql string, args ...any) {
	h.T.Helper()
	if _, err := h.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		h.T.Fatalf("%s: %v", sql, err)
	}
}

func (h *harness) list(user uuid.UUID, name, base string, isDefault bool) uuid.UUID {
	h.T.Helper()
	id := uuid.New()
	h.exec(`INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`, id, user, name, isDefault)
	h.exec(`UPDATE portfolio_lists SET base_currency = $2 WHERE id = $1`, id, base)
	return id
}

func (h *harness) stock(user, list uuid.UUID, symbol string, shares, price float64) {
	h.T.Helper()
	h.exec(`INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		VALUES ($1, $2, $3, $4, $5, '2023-11-14', now(), $6)`, uuid.New(), user, symbol, shares, price, list)
}

func (h *harness) cash(user, list uuid.UUID, amount float64) {
	h.T.Helper()
	acct := uuid.New()
	h.exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id)
		VALUES ($1, $2, $3, 'manual', 'USD', now(), $4)`, acct, user, "ext-"+acct.String(), list)
	h.exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', $3, now(), now())`, uuid.New(), acct, amount)
}

func (h *harness) displayCurrency(user uuid.UUID, code string) {
	h.T.Helper()
	h.exec(`UPDATE users SET display_currency = $2 WHERE id = $1`, user, code)
}

// fxOn stores an ECB fixing (1 EUR = rate quote) dated day (YYYY-MM-DD).
func (h *harness) fxOn(day, quote, rate string) {
	h.T.Helper()
	h.exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', $2, $3::numeric)`, day, quote, rate)
}

func (h *harness) fxToday(quote, rate string) { h.fxOn(today(0), quote, rate) }

// snapRow stores one portfolio_value_snapshots row for list on day.
func (h *harness) snapRow(user, list uuid.UUID, day, currency string, market, cash, cost float64, converted bool) {
	h.T.Helper()
	h.exec(`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis,
		cash_balance, position_count, source, priced_symbols, missing_symbols, created_at, fx_converted, fx_missing)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, 'live', 1, 0, now(), $9, NULL)`,
		uuid.New(), user, list, day, currency, market, cost, cash, converted)
}

func (h *harness) quoteSet(q map[string]marketdata.QuoteResponse) { h.quotes.quotes = q }

// today is the date back days before the handlers' (pinned) clock,
// YYYY-MM-DD.
func today(back int) string { return portfolios.Now().AddDate(0, 0, -back).Format("2006-01-02") }

func cents(x float64) float64 { return math.Round(x*100) / 100 }

// crossFixture is Task 3's two-list user: list A (base USD) holds AAPL
// 10 × 100 USD with 200 USD cash (and an overdrawn second account the
// per-account floor ignores); list B (base USD) holds NOVO 2 × 700 DKK. ECB
// rates EUR→USD 1.25 and EUR→DKK 7.0 are stored for today. In EUR: 800 + 200
// of holdings, 160 of cash.
func (h *harness) crossFixture(email string) (user, listA uuid.UUID) {
	h.T.Helper()
	user = h.CreateUser(email)
	listA = h.list(user, "A", "USD", true)
	listB := h.list(user, "B", "USD", false)
	h.stock(user, listA, "AAPL", 10, 90)
	h.stock(user, listB, "NOVO", 2, 650)
	h.cash(user, listA, 200)
	h.cash(user, listA, -50)
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
		"NOVO": {Symbol: "NOVO", Currency: "DKK", CurrentPrice: 700},
	})
	return user, listA
}

// MARK: - response

type netWorthBody struct {
	Currency string `json:"currency"`
	Fx       struct {
		Source    *string `json:"source"`
		AsOf      *string `json:"asOf"`
		Converted bool    `json:"converted"`
	} `json:"fx"`
	FxMissing             []string `json:"fxMissing"`
	HistoryFxMissing      []string `json:"historyFxMissing"`
	DisplayCurrencySource string   `json:"displayCurrencySource"`
	Latest                struct {
		Value float64 `json:"value"`
		AsOf  string  `json:"asOf"`
	} `json:"latest"`
	History []struct {
		Date      string   `json:"date"`
		Value     float64  `json:"value"`
		Converted *bool    `json:"converted"`
		FxMissing []string `json:"fxMissing"`
	} `json:"history"`
	Components []struct {
		Kind     string  `json:"kind"`
		Value    float64 `json:"value"`
		Currency string  `json:"currency"`
	} `json:"components"`
}

func (h *harness) netWorth(t *testing.T, user uuid.UUID, query string) (netWorthBody, string) {
	t.Helper()
	path := "/v1/net-worth"
	if query != "" {
		path += "?" + query
	}
	r := h.Do(http.MethodGet, path, h.Token(user), nil)
	if r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	var b netWorthBody
	r.JSON(t, &b)
	return b, string(r.Body)
}

func (h *harness) summaryTotal(t *testing.T, user uuid.UUID) float64 {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	if r.Status != 200 {
		t.Fatalf("summary %d: %s", r.Status, r.Body)
	}
	var s struct {
		TotalValue float64 `json:"totalValue"`
	}
	r.JSON(t, &s)
	return s.TotalValue
}

type perfPoint struct {
	Date      string   `json:"date"`
	Value     float64  `json:"value"`
	Converted *bool    `json:"converted"`
	FxMissing []string `json:"fxMissing"`
}

func (h *harness) performance(t *testing.T, user uuid.UUID, rng string) []perfPoint {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/performance?range="+rng, h.Token(user), nil)
	if r.Status != 200 {
		t.Fatalf("performance %d: %s", r.Status, r.Body)
	}
	var p struct {
		Points []perfPoint `json:"points"`
	}
	r.JSON(t, &p)
	return p.Points
}

// sameHistory fails unless the net-worth history is the all-portfolios
// performance series point for point (date, value, converted, fxMissing).
func sameHistory(t *testing.T, nw netWorthBody, perf []perfPoint) {
	t.Helper()
	if len(nw.History) != len(perf) {
		t.Fatalf("history %+v, performance %+v", nw.History, perf)
	}
	for i, p := range nw.History {
		q := perf[i]
		if p.Date != q.Date || p.Value != q.Value || p.Converted == nil || q.Converted == nil || *p.Converted != *q.Converted ||
			!slices.Equal(p.FxMissing, q.FxMissing) {
			t.Fatalf("point %d: net worth %+v, performance %+v", i, p, q)
		}
	}
}

// MARK: - tests

// latest and components come from one run: 1000 of investments and 160 of
// cash in EUR, summing to latest.value, which is the all-portfolios summary's
// totalValue.
func TestNetWorthLatestEqualsComponents(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, _ := h.crossFixture("networth-latest@example.com")
	h.displayCurrency(user, "EUR")
	b, raw := h.netWorth(t, user, "")
	if b.Latest.Value != 1160 || b.Currency != "EUR" || b.DisplayCurrencySource != "user" || b.Latest.AsOf != today(0) {
		t.Fatalf("%s", raw)
	}
	if len(b.Components) != 2 || b.Components[0].Kind != "investments" || b.Components[0].Value != 1000 || b.Components[0].Currency != "EUR" ||
		b.Components[1].Kind != "cash" || b.Components[1].Value != 160 || b.Components[1].Currency != "EUR" {
		t.Fatalf("components %s", raw)
	}
	if !b.Fx.Converted || b.Fx.Source == nil || *b.Fx.Source != "ECB" || len(b.FxMissing) != 0 || strings.Contains(raw, "fxMissing") {
		t.Fatalf("fx %s", raw)
	}
	if h.runs != 1 || h.series != 1 {
		t.Fatalf("runs %d, series %d: want one of each", h.runs, h.series)
	}
	if s := h.summaryTotal(t, user); s != b.Latest.Value {
		t.Fatalf("summary totalValue %v, net worth latest %v", s, b.Latest.Value)
	}
}

// Components are the run's rounded amounts and latest.value their sum to the
// cent, never re-summed from raw amounts: 100.004 + 50.004 is 100 + 50 = 150
// (not 150.01), and 0.07 + 0.52 is exactly 0.59.
func TestNetWorthComponentsSumOnNonRoundFixture(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	h.fxToday("USD", "1.25")

	user := h.CreateUser("networth-round@example.com")
	h.displayCurrency(user, "USD")
	l := h.list(user, "Main", "USD", true)
	h.stock(user, l, "AAPL", 1, 90)
	h.cash(user, l, 50.004)

	residue := h.CreateUser("networth-residue@example.com")
	h.displayCurrency(residue, "USD")
	rl := h.list(residue, "Main", "USD", true)
	h.stock(residue, rl, "PENNY", 1, 0.05)
	h.cash(residue, rl, 0.52)

	h.quoteSet(map[string]marketdata.QuoteResponse{
		"AAPL":  {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100.004},
		"PENNY": {Symbol: "PENNY", Currency: "USD", CurrentPrice: 0.07},
	})
	for _, c := range []struct {
		user              uuid.UUID
		inv, cash, latest float64
	}{{user, 100, 50, 150}, {residue, 0.07, 0.52, 0.59}} {
		b, raw := h.netWorth(t, c.user, "")
		if len(b.Components) != 2 || b.Components[0].Value != c.inv || b.Components[1].Value != c.cash || b.Latest.Value != c.latest ||
			cents(b.Components[0].Value+b.Components[1].Value) != b.Latest.Value {
			t.Fatalf("%s", raw)
		}
		if s := h.summaryTotal(t, c.user); s != b.Latest.Value {
			t.Fatalf("summary totalValue %v, net worth latest %v", s, b.Latest.Value)
		}
	}
}

// twoBaseSeries is Task 6's user: a USD-base and a DKK-base list, each with a
// row on 2026-07-01 and 2026-07-02 and ECB fixings of their own on both days
// (EUR→USD 1.25 then 1.10, EUR→DKK 7.0 then 7.5). The USD row of 07-01 was
// captured unconverted, so that day mixes converted and unconverted rows.
func (h *harness) twoBaseSeries(email string) uuid.UUID {
	h.T.Helper()
	user := h.CreateUser(email)
	usd := h.list(user, "USD", "USD", true)
	dkk := h.list(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, false)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, true)
	h.snapRow(user, usd, "2026-07-02", "USD", 1000, 100, 900, true)
	h.snapRow(user, dkk, "2026-07-02", "DKK", 1500, 0, 1300, true)
	h.fxOn("2026-07-01", "USD", "1.25")
	h.fxOn("2026-07-01", "DKK", "7.0")
	h.fxOn("2026-07-02", "USD", "1.10")
	h.fxOn("2026-07-02", "DKK", "7.5")
	return user
}

// The mixed day is a converted: false point; the next day is converted. The
// history is the all-portfolios performance series for the same days, and
// today's live value is not appended to it.
func TestNetWorthHistoryMarksUnconverted(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.twoBaseSeries("networth-mixed@example.com")
	h.displayCurrency(user, "EUR")
	b, raw := h.netWorth(t, user, "range=all")
	if len(b.History) != 2 || b.History[0].Date != "2026-07-01" || b.History[0].Value != 1000 || b.History[0].Converted == nil || *b.History[0].Converted ||
		b.History[1].Date != "2026-07-02" || b.History[1].Value != 1200 || b.History[1].Converted == nil || !*b.History[1].Converted {
		t.Fatalf("%s", raw)
	}
	if !strings.Contains(raw, `{"date":"2026-07-01","value":1000,"converted":false}`) || strings.Contains(raw, "historyFxMissing") {
		t.Fatalf("raw %s", raw)
	}
	sameHistory(t, b, h.performance(t, user, "ALL"))
}

// A row with no rate is left out of its point, never 1:1: the point says so
// in its own fxMissing, historyFxMissing lists it, and the top-level
// fxMissing stays the run's (nothing is held today, so none).
func TestNetWorthHistoryPartialPoint(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("networth-partial@example.com")
	h.displayCurrency(user, "EUR")
	usd := h.list(user, "USD", "USD", true)
	dkk := h.list(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, true)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, true)
	h.fxOn("2026-07-01", "USD", "1.25")
	// The USD row's capture itself left a SEK holding out: that gap is the
	// point's too.
	h.exec(`UPDATE portfolio_value_snapshots SET fx_missing = ARRAY['SEK'] WHERE portfolio_list_id = $1`, usd)
	b, raw := h.netWorth(t, user, "range=all")
	if len(b.History) != 1 || b.History[0].Value != 800 || !slices.Equal(b.History[0].FxMissing, []string{"DKK", "SEK"}) ||
		!slices.Equal(b.HistoryFxMissing, []string{"DKK", "SEK"}) || len(b.FxMissing) != 0 || strings.Contains(raw, `"fxMissing":[]`) {
		t.Fatalf("%s", raw)
	}
	sameHistory(t, b, h.performance(t, user, "ALL"))
}

// With no display currency and no portfolio, the request's Accept-Language
// region picks it, as the summary's run does.
func TestNetWorthLocaleFallback(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("networth-locale@example.com")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h.Server.URL+"/v1/net-worth", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.Token(user))
	req.Header.Set("Accept-Language", "en-CA")
	resp, err := h.Server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b netWorthBody
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		t.Fatal(err)
	}
	if b.Currency != "CAD" || b.DisplayCurrencySource != "locale" || len(b.Components) != 2 || b.Components[0].Currency != "CAD" {
		t.Fatalf("%+v", b)
	}
}

// The range is a window back from today, its first day included, as the
// performance series cuts it: 1m = 30 days, 3m = 90, 6m = 182, 1y = 365 (the
// default, also for an empty or blank range); all is everything stored.
// Case does not matter.
func TestNetWorthRangeWindows(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("networth-range@example.com")
	h.displayCurrency(user, "USD")
	l := h.list(user, "Main", "USD", true)
	backs := []int{400, 366, 365, 183, 182, 91, 90, 31, 30, 0}
	for i, back := range backs {
		h.snapRow(user, l, today(back), "USD", float64(100+i), 0, 100, true)
	}
	firstDay := map[string]int{"range=1m": 30, "range=3M": 90, "range=6m": 182, "range=1Y": 365, "": 365, "range=": 365, "range=%20": 365, "range=all": 400, "range=ALL": 400}
	for query, back := range firstDay {
		b, raw := h.netWorth(t, user, query)
		if len(b.History) == 0 || b.History[0].Date != today(back) || b.History[len(b.History)-1].Date != today(0) {
			t.Fatalf("%q: %s", query, raw)
		}
	}
	// The shared windows match the performance series exactly.
	for nw, perf := range map[string]string{"range=1m": "1M", "range=3m": "3M", "range=1y": "1Y", "range=all": "ALL"} {
		b, _ := h.netWorth(t, user, nw)
		sameHistory(t, b, h.performance(t, user, perf))
	}
}

// An unknown range is a 400 with the standard error body, before any
// valuation runs.
func TestNetWorthUnknownRangeIs400(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, _ := h.crossFixture("networth-badrange@example.com")
	for _, q := range []string{"range=2y", "range=1w", "range=x"} {
		r := h.Do(http.MethodGet, "/v1/net-worth?"+q, h.Token(user), nil)
		var e struct {
			Error  bool   `json:"error"`
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if r.Status != 400 {
			t.Fatalf("%s: status %d %s", q, r.Status, r.Body)
		}
		r.JSON(t, &e)
		if !e.Error || e.Code == "" || e.Reason == "" {
			t.Fatalf("%s: body %s", q, r.Body)
		}
	}
	if h.runs != 0 || h.series != 0 {
		t.Fatalf("runs %d, series %d after a bad range", h.runs, h.series)
	}
}

// While FX valuation is disabled the route is a 404, before any valuation or
// series work; authentication still comes first, so an unauthenticated
// request is a 401 whatever the flag.
func TestNetWorthDisabledIs404(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newHarness(t)
	user, _ := h.crossFixture("networth-off@example.com")
	h.displayCurrency(user, "EUR")
	for _, q := range []string{"", "?range=all", "?range=bogus"} {
		r := h.Do(http.MethodGet, "/v1/net-worth"+q, h.Token(user), nil)
		if r.Status != 404 {
			t.Fatalf("%q: status %d %s", q, r.Status, r.Body)
		}
	}
	unrouted := h.Do(http.MethodGet, "/v1/net-worth-nowhere", h.Token(user), nil)
	r := h.Do(http.MethodGet, "/v1/net-worth", h.Token(user), nil)
	var got, want struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	r.JSON(t, &got)
	unrouted.JSON(t, &want)
	if got != want {
		t.Fatalf("disabled %s, unrouted %s", r.Body, unrouted.Body)
	}
	if h.runs != 0 || h.series != 0 {
		t.Fatalf("runs %d, series %d while disabled", h.runs, h.series)
	}
	if r := h.Do(http.MethodGet, "/v1/net-worth", "", nil); r.Status != 401 {
		t.Fatalf("unauthenticated, disabled: %d %s", r.Status, r.Body)
	}
	t.Setenv("FX_VALUATION_ENABLED", "true")
	if r := h.Do(http.MethodGet, "/v1/net-worth", "", nil); r.Status != 401 {
		t.Fatalf("unauthenticated, enabled: %d %s", r.Status, r.Body)
	}
}

// The route takes /v1/dashboard's scope: a token without portfolio:read is
// refused.
func TestNetWorthRequiresPortfolioRead(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, _ := h.crossFixture("networth-scope@example.com")
	pat := func(scopes ...string) string {
		token := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
		h.exec(`INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
			VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`, uuid.New(), user, auth.SHA256Hex(token), scopes)
		return token
	}
	if r := h.Do(http.MethodGet, "/v1/net-worth", pat(string(auth.ScopeMarketRead)), nil); r.Status != 403 {
		t.Fatalf("without portfolio:read: %d %s", r.Status, r.Body)
	}
	if r := h.Do(http.MethodGet, "/v1/net-worth", pat(string(auth.ScopePortfolioRead)), nil); r.Status != 200 {
		t.Fatalf("with portfolio:read: %d %s", r.Status, r.Body)
	}
}

// User B's net worth never includes user A's lists, even when A has holdings,
// cash and history on the same days and B is a member of none of them.
func TestNetWorthOtherUserIsolation(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	a, listA := h.crossFixture("networth-iso-a@example.com")
	h.displayCurrency(a, "EUR")
	h.snapRow(a, listA, today(1), "USD", 5000, 0, 4000, true)
	h.fxOn(today(1), "USD", "1.25")

	empty := h.CreateUser("networth-iso-empty@example.com")
	h.displayCurrency(empty, "EUR")
	b, raw := h.netWorth(t, empty, "range=all")
	if b.Latest.Value != 0 || len(b.History) != 0 || !strings.Contains(raw, `"history":[]`) ||
		len(b.Components) != 2 || b.Components[0].Value != 0 || b.Components[1].Value != 0 {
		t.Fatalf("empty user %s", raw)
	}

	other := h.CreateUser("networth-iso-b@example.com")
	h.displayCurrency(other, "EUR")
	lb := h.list(other, "B", "USD", true)
	h.stock(other, lb, "AAPL", 1, 90)
	h.snapRow(other, lb, today(1), "USD", 125, 0, 90, true)
	b, raw = h.netWorth(t, other, "range=all")
	if b.Latest.Value != 80 || len(b.History) != 1 || b.History[0].Value != 100 {
		t.Fatalf("other user %s", raw)
	}
}

// A display currency the ECB job has never fetched (CHF): 200, CHF in
// fxMissing, latest only what needs no CHF rate (never 1:1), and a history
// emptied by the missing rate that still says why.
func TestNetWorthDisplayCurrencyWithoutRate(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("networth-chf@example.com")
	h.displayCurrency(user, "CHF")
	l := h.list(user, "Main", "USD", true)
	h.stock(user, l, "NESN", 2, 40)
	h.stock(user, l, "AAPL", 1, 90)
	h.fxToday("USD", "1.25")
	h.fxOn("2026-07-01", "USD", "1.25")
	h.snapRow(user, l, "2026-07-01", "USD", 1000, 0, 900, true)
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"NESN": {Symbol: "NESN", Currency: "CHF", CurrentPrice: 50},
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
	})
	b, raw := h.netWorth(t, user, "range=all")
	if b.Currency != "CHF" || !slices.Contains(b.FxMissing, "CHF") || !slices.Contains(b.FxMissing, "USD") ||
		b.Latest.Value != 100 || len(b.Components) != 2 || b.Components[0].Value != 100 {
		t.Fatalf("%s", raw)
	}
	if !strings.Contains(raw, `"history":[]`) || !slices.Equal(b.HistoryFxMissing, []string{"CHF"}) {
		t.Fatalf("history %s", raw)
	}
}

// A holding with no quote and no recent close is left out of latest and the
// investments component, and the response says which.
func TestNetWorthListsUnpriced(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, listA := h.crossFixture("networth-unpriced@example.com")
	h.displayCurrency(user, "EUR")
	if _, raw := h.netWorth(t, user, ""); strings.Contains(raw, "unpriced") {
		t.Fatalf("nothing left out: %s", raw)
	}
	h.stock(user, listA, "GHOST", 5, 40)
	b, raw := h.netWorth(t, user, "")
	if !strings.Contains(raw, `"unpriced":["GHOST"]`) || b.Latest.Value != 1160 || b.Components[0].Value != 1000 || len(b.FxMissing) != 0 {
		t.Fatalf("%s", raw)
	}
}
