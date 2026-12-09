package portfolio_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"

	"github.com/google/uuid"
)

// cashSummary is the single-portfolio summary's cash and total.
type cashSummary struct {
	TotalValue  float64  `json:"totalValue"`
	CashBalance float64  `json:"cashBalance"`
	FxMissing   []string `json:"fxMissing"`
	Unpriced    []string `json:"unpriced"`
}

func (h *harness) cashSummary(t *testing.T, user, list uuid.UUID) cashSummary {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/summary?portfolioId="+list.String(), h.Token(user), nil)
	ok(t, r, 200)
	var s cashSummary
	r.JSON(t, &s)
	return s
}

// cashRow adds a cash_balances row for the account, dated today.
func (h *harness) cashRow(acct uuid.UUID, currency string, amount float64) {
	h.T.Helper()
	h.exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, $3, $4, current_date, now())`,
		uuid.New(), acct, currency, amount)
}

// Characterisation, written and run green before the per-currency change:
// with the flag off a USD portfolio holding 200 USD and 100 EUR of cash shows
// their raw sum, 300, in the single-portfolio summary and in that day's
// snapshot, exactly as before.
func TestFlagOffTwoCurrencyCashLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newJobHarness(t)
	now := time.Now().UTC()
	user := h.CreateUser("cash-two-off@example.com")
	l := h.listRow(user, "Two", "actual")
	h.stockIn(user, l.ID, "AAPL", 10, 90, ptr("USD"))
	h.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES (gen_random_uuid(), 'test', 'AAPL', 'USD', 100, $1, now())`, now)
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100}})
	acct := h.account(user, &l.ID, "manual")
	h.cashRow(acct, "USD", 200)
	h.cashRow(acct, "EUR", 100)
	h.fxToday("USD", "1.25")

	if s := h.cashSummary(t, user, l.ID); s.CashBalance != 300 || s.TotalValue != 1300 || len(s.FxMissing) != 0 {
		t.Fatalf("single summary %+v", s)
	}
	if out := h.capture(l, now); out.Priced != 1 || out.Missing != 0 {
		t.Fatalf("capture %+v", out)
	}
	var cash, market float64
	if err := h.Deps.DB.QueryRow(h.ctx, `SELECT cash_balance, market_value FROM portfolio_value_snapshots WHERE user_id = $1`, user).Scan(&cash, &market); err != nil {
		t.Fatal(err)
	}
	if cash != 300 || market != 1000 {
		t.Fatalf("snapshot cash %v market %v", cash, market)
	}
}

// ConvertCashInto converts each currency at the day's rate, minor units
// scaled, and leaves out (and lists, sorted) every currency with no rate.
// When any is missing and the target itself has no rate, the target is
// listed too. A zero amount looks nothing up.
func TestConvertCashInto(t *testing.T) {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	rates := fx.Static([]fx.DailyRate{{Date: day, Quote: "USD", Rate: "1.25"}, {Date: day, Quote: "GBP", Rate: "0.8"}})
	for name, tc := range map[string]struct {
		cash    map[string]float64
		to      string
		amount  float64
		missing []string
	}{
		"a currency without a rate": {map[string]float64{"USD": 250, "EUR": 100, "JPY": 1000}, "EUR", 300, []string{"JPY"}},
		"minor units":               {map[string]float64{"GBX": 500, "GBP": 5}, "EUR", 12.5, nil},
		"target without a rate":     {map[string]float64{"USD": 250, "CHF": 10}, "CHF", 10, []string{"CHF", "USD"}},
		"zero looks nothing up":     {map[string]float64{"JPY": 0, "EUR": 7}, "EUR", 7, nil},
		"invalid code":              {map[string]float64{"BASE": 9, "EUR": 1}, "EUR", 1, []string{"BASE"}},
		"none":                      {map[string]float64{}, "EUR", 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			amount, missing, err := portfolio.ConvertCashInto(context.Background(), rates, tc.cash, tc.to, day)
			if err != nil {
				t.Fatal(err)
			}
			if !near2(amount, tc.amount) || !slices.Equal(missing, tc.missing) {
				t.Fatalf("got %v %v, want %v %v", amount, missing, tc.amount, tc.missing)
			}
		})
	}
}

// Fixed identifiers of seedForeignCash, the fixture the per-currency cash
// tests share.
var (
	foreignCashAccount = uuid.MustParse("00000000-0000-4000-8000-0000000000d9")
	foreignCashSymbol  = "NOPRICE"
)

// seedForeignCash gives a EUR-base portfolio a manual account holding 250 USD
// and 1000 JPY of cash, and a holding with no quote and no stored close. With
// EUR->USD at 1.25 and no JPY rate, its cash is 200 EUR with JPY left out.
func seedForeignCash(exec func(sql string, args ...any), user, list uuid.UUID) {
	exec(`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id)
		VALUES ($1, $2, $3, 'manual', 'EUR', now(), $4)`, foreignCashAccount, user, "ext-"+foreignCashAccount.String(), list)
	for _, c := range []struct {
		currency string
		amount   float64
	}{{"USD", 250}, {"JPY", 1000}} {
		exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES (gen_random_uuid(), $1, $2, $3, current_date, now())`,
			foreignCashAccount, c.currency, c.amount)
	}
	exec(`INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id, currency)
		VALUES (gen_random_uuid(), $1, $2, 3, 40, '2023-11-14', now(), $3, 'EUR')`, user, foreignCashSymbol, list)
}

// A flag-on capture of the foreign-cash fixture stores its cash converted
// per currency (250 USD at 1.25 = 200 EUR) and lists JPY, which has no rate,
// in fx_missing.
func TestSnapshotConvertsCashPerCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newJobHarness(t)
	// 22:00Z on a Friday: nothing prices the holding, so the close hour dates
	// the market.
	at := friday.Add(10 * time.Hour)
	user := h.CreateUser("snap-foreign-cash@example.com")
	l := h.listRow(user, "Euro", "actual")
	h.exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, l.ID)
	l.BaseCurrency = "EUR"
	seedForeignCash(h.exec, user, l.ID)
	h.fxRate(friday, "USD", "1.25")

	if out := h.capture(l, at); out.Kind != portfolio.CaptureCapturedPartial || out.Missing != 1 || out.Priced != 0 {
		t.Fatalf("capture %+v", out)
	}
	var cash float64
	var missing []string
	if err := h.Deps.DB.QueryRow(h.ctx, `SELECT cash_balance, fx_missing FROM portfolio_value_snapshots WHERE user_id = $1`, user).Scan(&cash, &missing); err != nil {
		t.Fatal(err)
	}
	if cash != 200 || !slices.Equal(missing, []string{"JPY"}) {
		t.Fatalf("snapshot cash %v fx_missing %v, want 200 [JPY]", cash, missing)
	}
	// The cash conversion is the row's only one: its fixing dates the row.
	if r := h.fxSnapshot(user); r.asOf == nil || !r.asOf.Equal(portfolio.StartOfDay(friday)) {
		t.Fatalf("fx_as_of %v, want %v", r.asOf, portfolio.StartOfDay(friday))
	}
}

// The historical series converts the same cash per currency on each day it
// values, and lists JPY on that day.
func TestHistoricalSeriesConvertsCashPerCurrency(t *testing.T) {
	h := newJobHarness(t)
	user := h.CreateUser("series-foreign-cash@example.com")
	l := h.listRow(user, "Euro", "actual")
	h.exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, l.ID)
	seedForeignCash(h.exec, user, l.ID)
	h.stockIn(user, l.ID, "PRICED", 1, 10, ptr("EUR"))
	h.barIn("PRICED", friday, 12, "EUR")
	h.fxRate(friday, "USD", "1.25")

	series, err := portfolio.SnapshotValuator{DB: h.Deps.DB, Rates: fx.NewStore(h.Deps.DB)}.HistoricalSeries(h.ctx, user, l.ID, friday.AddDate(0, 0, -1), friday, "EUR")
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 {
		t.Fatalf("series %+v", series)
	}
	v := series[0].Valuation
	if v.CashBalance != 200 || v.MarketValue != 12 || !slices.Equal(v.FxMissing, []string{"JPY"}) || v.FxAsOf == nil || !v.FxAsOf.Equal(portfolio.StartOfDay(friday)) {
		t.Fatalf("valuation %+v", v)
	}
}

// Foreign cash converted is a conversion: the single-portfolio summary's fx
// provenance and the snapshot's fx_as_of say so, with the cash fixing's date,
// both when every holding is in the base and when a holding's fixing is newer
// than the cash's (the oldest fixing wins).
func TestCashConversionCarriesProvenance(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	now := time.Now().UTC()
	day := func(back int) string { return now.AddDate(0, 0, -back).Format("2006-01-02") }
	for name, tc := range map[string]struct {
		symbol, currency string
		price            float64
		holdingRate      string // ECB fixing for the holding's currency, today; "" when it is the base
		cashRateBack     int    // days back of the only USD fixing
		total            float64
	}{
		"holdings in the base": {"EURCO", "EUR", 60, "", 2, 120 + 200},
		"cash fixing older":    {"NOVO", "DKK", 700, "7.0", 3, 200 + 200},
	} {
		t.Run(name, func(t *testing.T) {
			h := newJobHarness(t)
			user := h.CreateUser("cash-provenance@example.com")
			l := h.listRow(user, "Euro", "actual")
			h.exec(`UPDATE portfolio_lists SET base_currency = 'EUR' WHERE id = $1`, l.ID)
			l.BaseCurrency = "EUR"
			h.stockIn(user, l.ID, tc.symbol, 2, 50, ptr(tc.currency))
			h.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES (gen_random_uuid(), 'test', $1, $2, $3, $4, now())`,
				tc.symbol, tc.currency, tc.price, now)
			h.quoteSet(map[string]marketdata.QuoteResponse{tc.symbol: {Symbol: tc.symbol, Currency: tc.currency, CurrentPrice: tc.price}})
			h.cashRow(h.account(user, &l.ID, "manual"), "USD", 250)
			if tc.holdingRate != "" {
				h.fxOn(day(0), tc.currency, tc.holdingRate)
			}
			h.fxOn(day(tc.cashRateBack), "USD", "1.25")
			want := day(tc.cashRateBack)

			s := h.summary(t, user, l.ID)
			if !near2(s.TotalValue, tc.total) || !s.Fx.Converted || s.Fx.AsOf == nil || *s.Fx.AsOf != want || s.Fx.Source == nil || *s.Fx.Source != "ECB" {
				t.Fatalf("summary total %v fx %+v (asOf %v), want %v converted as of %s", s.TotalValue, s.Fx, s.Fx.AsOf, tc.total, want)
			}
			h.capture(l, now)
			if r := h.fxSnapshot(user); r.asOf == nil || r.asOf.Format("2006-01-02") != want {
				t.Fatalf("snapshot fx_as_of %v, want %s", r.asOf, want)
			}
		})
	}
}
