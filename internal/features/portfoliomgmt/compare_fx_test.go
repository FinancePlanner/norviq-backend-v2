package portfoliomgmt_test

import (
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

type comparisonColumnDTO struct {
	BaseCurrency string  `json:"baseCurrency"`
	TotalValue   float64 `json:"totalValue"`
	CashBalance  float64 `json:"cashBalance"`
	HoldingCount int     `json:"holdingCount"`
}

type comparisonDTO struct {
	Left     comparisonColumnDTO `json:"left"`
	Right    comparisonColumnDTO `json:"right"`
	Holdings []struct {
		Symbol                  string  `json:"symbol"`
		LeftValue               float64 `json:"leftValue"`
		RightValue              float64 `json:"rightValue"`
		LeftWeightPercent       float64 `json:"leftWeightPercent"`
		RightWeightPercent      float64 `json:"rightWeightPercent"`
		ValueDifference         float64 `json:"valueDifference"`
		WeightDifferencePercent float64 `json:"weightDifferencePercent"`
	} `json:"holdings"`
	Currency  *string  `json:"currency"`
	FxMissing []string `json:"fxMissing"`
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// rate stores today's ECB fixing: 1 EUR is rate quote.
func (e *env) rate(quote, rate string) {
	e.exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', $2, $3::numeric)`,
		time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly), quote, rate)
}

func (e *env) basedList(userID uuid.UUID, name string, isDefault bool, base string) uuid.UUID {
	id := e.list(userID, name, isDefault, "")
	e.exec(`UPDATE portfolio_lists SET base_currency = $2 WHERE id = $1`, id, base)
	return id
}

// coded is one share with a stored currency; "" stores none.
func (e *env) coded(userID, listID uuid.UUID, symbol string, price float64, code string) {
	id := e.stock(userID, listID, symbol, 1, price, nil)
	e.exec(`UPDATE stocks SET currency = NULLIF($2, '') WHERE id = $1`, id, code)
}

func (e *env) cashIn(listID uuid.UUID, code string, balance float64) {
	e.exec(`INSERT INTO portfolio_cash_positions (id, portfolio_id, label, currency, balance, as_of, created_at)
		VALUES ($1, $2, 'Cash', $3, $4, now(), now())`, uuid.New(), listID, code, balance)
}

func (e *env) compare(t *testing.T, token string, left, right uuid.UUID) (comparisonDTO, []byte) {
	t.Helper()
	r := e.do(http.MethodGet, "/v1/portfolios/compare?left="+left.String()+"&right="+right.String(), token, nil)
	expectStatus(t, r, http.StatusOK)
	var out comparisonDTO
	r.JSON(t, &out)
	return out, r.Body
}

// Each column is in its own portfolio's base, the holdings in the first
// portfolio's (owner decision, 2026-12-13). 1 EUR = 2 USD = 0.5 GBP = 10 SEK.
func TestCompareConvertsWithFxOn(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "1")
	e := newEnv(t)
	userID, token := e.user("compare-fx@example.com")
	e.rate("USD", "2")
	e.rate("GBP", "0.5")
	e.rate("SEK", "10")
	left := e.basedList(userID, "Euro", true, "EUR")
	right := e.basedList(userID, "Dollar", false, "USD")
	// Left, in EUR: a two-currency pair 10 + 10, pence 20, a quoted row with no
	// code 20, one with neither code nor quote 40. 100 in all.
	e.coded(userID, left, "PAIR", 10, "EUR")
	e.coded(userID, left, "pair", 100, "SEK")
	e.coded(userID, left, "PNC", 1000, "GBX")
	e.coded(userID, left, "QTD", 40, "")
	e.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'test', 'QTD', 'USD', 1, now(), now())`, uuid.New())
	e.coded(userID, left, "NON", 40, "")
	// Right: 60 USD + 70 EUR = 200 USD.
	e.coded(userID, right, "PAIR", 60, "USD")
	e.coded(userID, right, "RGT", 70, "EUR")
	e.cashIn(left, "EUR", 5)
	e.cashIn(left, "USD", 10)
	e.cashIn(right, "GBP", 1)

	got, body := e.compare(t, token, left, right)
	if !near(got.Left.TotalValue, 100) || !near(got.Left.CashBalance, 10) || got.Left.BaseCurrency != "EUR" || got.Left.HoldingCount != 5 {
		t.Errorf("left %+v", got.Left)
	}
	if !near(got.Right.TotalValue, 200) || !near(got.Right.CashBalance, 4) || got.Right.BaseCurrency != "USD" || got.Right.HoldingCount != 2 {
		t.Errorf("right %+v", got.Right)
	}
	if got.Currency == nil || *got.Currency != "EUR" || got.FxMissing != nil {
		t.Errorf("currency or fxMissing: %s", body)
	}
	want := map[string][5]float64{ // left, right, difference, left %, right %
		"NON":  {40, 0, -40, 40, 0},
		"PAIR": {20, 30, 10, 20, 30},
		"PNC":  {20, 0, -20, 20, 0},
		"QTD":  {20, 0, -20, 20, 0},
		"RGT":  {0, 70, 70, 0, 70},
	}
	if len(got.Holdings) != len(want) {
		t.Fatalf("holdings %s", body)
	}
	for _, h := range got.Holdings {
		w := want[h.Symbol]
		if !near(h.LeftValue, w[0]) || !near(h.RightValue, w[1]) || !near(h.ValueDifference, w[2]) ||
			!near(h.LeftWeightPercent, w[3]) || !near(h.RightWeightPercent, w[4]) || !near(h.WeightDifferencePercent, w[4]-w[3]) {
			t.Errorf("%s: %+v, want %v", h.Symbol, h, w)
		}
	}
}

// A currency with no rate is left out and named, never counted 1:1. Its symbol
// is not listed: a difference against a missing side would be false.
func TestCompareLeavesOutAMissingRate(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "1")
	e := newEnv(t)
	userID, token := e.user("compare-missing@example.com")
	e.rate("USD", "2")
	left := e.basedList(userID, "Euro", true, "EUR")
	right := e.basedList(userID, "Dollar", false, "USD")
	e.coded(userID, left, "AAA", 10, "EUR")
	e.coded(userID, left, "BBB", 30, "EUR")
	e.coded(userID, left, "BBB", 1000, "DKK")
	e.coded(userID, right, "AAA", 20, "USD")
	e.cashIn(right, "NOK", 500)

	got, body := e.compare(t, token, left, right)
	if !near(got.Left.TotalValue, 40) || !near(got.Right.TotalValue, 20) || got.Right.CashBalance != 0 {
		t.Errorf("totals %s", body)
	}
	if !slices.Equal(got.FxMissing, []string{"DKK", "NOK"}) {
		t.Errorf("fxMissing %v", got.FxMissing)
	}
	if len(got.Holdings) != 1 || got.Holdings[0].Symbol != "AAA" || !near(got.Holdings[0].ValueDifference, 0) {
		t.Errorf("holdings %s", body)
	}
}

// A holding that states no valid currency is in its quote's, else in its stored
// close's, as the portfolio's own valuation reads it, before its list's base.
// No shares cost nothing, so they need no rate.
func TestCompareReadsAnUncodedHoldingAsTheValuationDoes(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "1")
	e := newEnv(t)
	userID, token := e.user("compare-uncoded@example.com")
	e.rate("USD", "2")
	left := e.basedList(userID, "Euro", true, "EUR")
	right := e.basedList(userID, "Other", false, "EUR")
	closed := func(symbol, code string, daysAgo int) {
		e.exec(`INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
			VALUES ($1, $2, 1, 1, 1, 1, 1, $3, 'test')`, symbol, time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.DateOnly), code)
	}
	quoted := func(symbol, code string) {
		e.exec(`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'test', $2, $3, 1, now(), now())`, uuid.New(), symbol, code)
	}
	e.coded(userID, left, "CLS", 40, "")
	closed("CLS", "USD", 1)
	e.coded(userID, left, "OLD", 40, "")
	closed("OLD", "USD", 400)
	e.coded(userID, left, "BTH", 40, "")
	closed("BTH", "EUR", 1)
	quoted("BTH", "USD")
	e.coded(userID, left, "BAD", 40, "N/A")
	quoted("BAD", "USD")
	e.coded(userID, left, "NIL", 40, "DKK")
	e.exec(`UPDATE stocks SET shares = 0 WHERE symbol = 'NIL' AND user_id = $1`, userID)
	got, body := e.compare(t, token, left, right)
	want := map[string]float64{"CLS": 20, "OLD": 40, "BTH": 20, "BAD": 20, "NIL": 0}
	if len(got.Holdings) != len(want) || got.FxMissing != nil || !near(got.Left.TotalValue, 100) {
		t.Errorf("%s", body)
	}
	for _, h := range got.Holdings {
		if !near(h.LeftValue, want[h.Symbol]) {
			t.Errorf("%s: %v, want %v", h.Symbol, h.LeftValue, want[h.Symbol])
		}
	}
}

// A right-hand base with no rate: its column still adds up in that base, and
// its holdings, which can't reach the left's currency, are left out.
func TestCompareWhenTheBasesHaveNoRateBetweenThem(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "1")
	e := newEnv(t)
	userID, token := e.user("compare-base@example.com")
	left := e.basedList(userID, "Euro", true, "EUR")
	right := e.basedList(userID, "Krone", false, "DKK")
	e.coded(userID, left, "AAA", 10, "EUR")
	e.coded(userID, right, "AAA", 20, "DKK")
	e.coded(userID, right, "BBB", 30, "")
	got, body := e.compare(t, token, left, right)
	if !near(got.Left.TotalValue, 10) || !near(got.Right.TotalValue, 50) || len(got.Holdings) != 0 || !slices.Equal(got.FxMissing, []string{"DKK"}) {
		t.Errorf("%s", body)
	}
}

// Off, nothing converts and the response has no new key.
func TestCompareUnchangedWithFxOff(t *testing.T) {
	e := newEnv(t)
	userID, token := e.user("compare-off@example.com")
	e.rate("USD", "2")
	left := e.basedList(userID, "Euro", true, "EUR")
	right := e.basedList(userID, "Dollar", false, "USD")
	e.coded(userID, left, "AAA", 10, "EUR")
	e.coded(userID, left, "AAA", 1000, "GBX")
	e.coded(userID, right, "AAA", 20, "USD")
	e.cashIn(left, "USD", 10)
	e.cashIn(left, "EUR", 5)
	got, body := e.compare(t, token, left, right)
	if got.Left.TotalValue != 1010 || got.Left.CashBalance != 15 || got.Right.TotalValue != 20 || got.Holdings[0].ValueDifference != -990 {
		t.Errorf("%s", body)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 4 {
		t.Errorf("keys %s", body)
	}
}

// A cash position with no currency is in its portfolio's base (owner decision,
// 2026-12-13); a list with no base of its own falls back like a manual account.
func TestBlankCashCurrencyTakesThePortfoliosBase(t *testing.T) {
	e := newEnv(t)
	userID, token := e.user("cash-blank@example.com")
	euro := e.basedList(userID, "Euro", true, "EUR")
	none := e.basedList(userID, "None", false, "")
	for _, c := range []struct {
		list       uuid.UUID
		code, want string
	}{{euro, "", "EUR"}, {euro, "  ", "EUR"}, {euro, "usd", "USD"}, {none, "", "USD"}} {
		path := "/v1/portfolios/" + c.list.String() + "/cash"
		body := map[string]any{"label": "Cash", "currency": c.code, "balance": 5, "asOf": "2026-01-02"}
		r := e.do(http.MethodPost, path, token, body)
		expectStatus(t, r, http.StatusCreated)
		var p struct{ ID, Currency string }
		r.JSON(t, &p)
		if p.Currency != c.want {
			t.Errorf("create %q: %s, want %s", c.code, p.Currency, c.want)
		}
		e.exec(`UPDATE portfolio_cash_positions SET currency = 'SEK' WHERE id = $1`, p.ID)
		r = e.do(http.MethodPut, path+"/"+p.ID, token, body)
		expectStatus(t, r, http.StatusOK)
		r.JSON(t, &p)
		if p.Currency != c.want {
			t.Errorf("update %q: %s, want %s", c.code, p.Currency, c.want)
		}
	}
}
