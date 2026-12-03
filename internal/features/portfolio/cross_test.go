package portfolio_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"

	"github.com/google/uuid"
)

// crossFixture is the brief's two-list user: list A (base USD) holds AAPL
// 10 × 100 USD with 200 USD cash (and a second, overdrawn account, which the
// per-account clamp ignores); list B (base USD) holds NOVO 2 × 700 DKK. ECB
// rates EUR→USD 1.25 and EUR→DKK 7.0 are stored for today.
type crossFixture struct {
	user, listA, listB uuid.UUID
}

func (h *harness) crossFixture(email string) crossFixture {
	h.T.Helper()
	user := h.CreateUser(email)
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.stock(user, a, "AAPL", 10, 90)
	h.stock(user, b, "NOVO", 2, 650)
	h.cash(user, a, 200)
	h.cash(user, a, -50)
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
		"NOVO": {Symbol: "NOVO", Currency: "DKK", CurrentPrice: 700},
	})
	return crossFixture{user: user, listA: a, listB: b}
}

type allSummary struct {
	BaseCurrency string  `json:"baseCurrency"`
	TotalValue   float64 `json:"totalValue"`
	TotalCost    float64 `json:"totalCost"`
	CashBalance  float64 `json:"cashBalance"`
	RealizedPnl  float64 `json:"realizedPnl"`
	Allocation   []struct {
		Symbol       string   `json:"symbol"`
		Value        float64  `json:"value"`
		Currency     string   `json:"currency"`
		ValueInBase  *float64 `json:"valueInBase"`
		BaseCurrency string   `json:"baseCurrency"`
	} `json:"allocation"`
	Fx struct {
		Source    *string `json:"source"`
		Converted bool    `json:"converted"`
	} `json:"fx"`
	FxMissing []string `json:"fxMissing"`
}

func (h *harness) allSummary(t *testing.T, user uuid.UUID) allSummary {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/summary", h.Token(user), nil)
	ok(t, r, 200)
	var s allSummary
	r.JSON(t, &s)
	return s
}

type allPnl struct {
	BaseCurrency string `json:"baseCurrency"`
	Items        []struct {
		Symbol        string   `json:"symbol"`
		Currency      string   `json:"currency"`
		BaseCurrency  string   `json:"baseCurrency"`
		RealizedPnl   float64  `json:"realizedPnl"`
		Shares        *float64 `json:"shares"`
		MarketValue   *float64 `json:"marketValue"`
		ValueInBase   *float64 `json:"valueInBase"`
		WeightPercent *float64 `json:"weightPercent"`
	} `json:"items"`
}

func (h *harness) allPnl(t *testing.T, user uuid.UUID) allPnl {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/pnl", h.Token(user), nil)
	ok(t, r, 200)
	var p allPnl
	r.JSON(t, &p)
	return p
}

type allSector struct {
	BaseCurrency  string  `json:"baseCurrency"`
	TotalValue    float64 `json:"totalValue"`
	InvestedValue float64 `json:"investedValue"`
	CashBalance   float64 `json:"cashBalance"`
	Sectors       []struct {
		Sector   string  `json:"sector"`
		Value    float64 `json:"value"`
		Holdings []struct {
			Symbol string  `json:"symbol"`
			Value  float64 `json:"value"`
		} `json:"holdings"`
	} `json:"sectors"`
}

func (h *harness) allSector(t *testing.T, user uuid.UUID) allSector {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/sector-exposure", h.Token(user), nil)
	ok(t, r, 200)
	var s allSector
	r.JSON(t, &s)
	return s
}

// Characterisation: the all-portfolios summary with the flag off, as the code
// before display currency returns it.
func TestSummaryAllPortfoliosFlagOffLiteral(t *testing.T) {
	h := newHarness(t)
	f := h.crossFixture("cross-off-summary@example.com")
	s := h.allSummary(t, f.user)
	if s.BaseCurrency != "USD" || s.TotalValue != 2600 || s.CashBalance != 200 || s.TotalCost != 2200 {
		t.Fatalf("%+v", s)
	}
	if s.Fx.Converted || s.Fx.Source != nil || len(s.FxMissing) != 0 {
		t.Fatalf("fx %+v %v", s.Fx, s.FxMissing)
	}
	if len(s.Allocation) != 3 || s.Allocation[0].Symbol != "NOVO" || s.Allocation[0].Value != 1400 ||
		s.Allocation[1].Symbol != "AAPL" || s.Allocation[2].Symbol != "CASH" || s.Allocation[2].Value != 200 {
		t.Fatalf("allocation %+v", s.Allocation)
	}
}

// Characterisation: /v1/pnl over every portfolio with the flag off.
func TestPnlAllPortfoliosFlagOffLiteral(t *testing.T) {
	h := newHarness(t)
	f := h.crossFixture("cross-off-pnl@example.com")
	p := h.allPnl(t, f.user)
	if p.BaseCurrency != "USD" || len(p.Items) != 2 {
		t.Fatalf("%+v", p)
	}
	n, a := p.Items[0], p.Items[1]
	if n.Symbol != "NOVO" || n.BaseCurrency != "USD" || n.ValueInBase == nil || *n.ValueInBase != 1400 || n.WeightPercent == nil || *n.WeightPercent != 53.85 {
		t.Fatalf("novo %+v", n)
	}
	if a.Symbol != "AAPL" || a.ValueInBase == nil || *a.ValueInBase != 1000 || a.WeightPercent == nil || *a.WeightPercent != 38.46 {
		t.Fatalf("aapl %+v", a)
	}
}

// Characterisation: /v1/portfolio/sector-exposure over every portfolio with
// the flag off.
func TestSectorExposureAllPortfoliosFlagOffLiteral(t *testing.T) {
	h := newHarness(t)
	f := h.crossFixture("cross-off-sector@example.com")
	s := h.allSector(t, f.user)
	if s.BaseCurrency != "USD" || s.TotalValue != 2600 || s.InvestedValue != 2400 || s.CashBalance != 200 ||
		len(s.Sectors) != 1 || s.Sectors[0].Value != 2400 {
		t.Fatalf("%+v", s)
	}
}

// With the flag off a stored currency that disagrees with the quote's changes
// nothing: the holding counts at its raw quote, in the all-portfolios and the
// single-portfolio summary alike.
func TestSummaryFlagOffIgnoresStoredCurrency(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("cross-off-stored@example.com")
	list := h.list(user, "Main", true)
	h.stockCcy(user, list, "XOM", 3, 50, "DKK")
	h.stock(user, list, "AAPL", 1, 90)
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"XOM":  {Symbol: "XOM", Currency: "USD", CurrentPrice: 60},
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
	})
	if s := h.allSummary(t, user); s.TotalValue != 280 || s.TotalCost != 240 || len(s.FxMissing) != 0 {
		t.Fatalf("all %+v", s)
	}
	if s := h.summary(t, user, list); s.TotalValue != 280 || s.TotalCost != 240 || len(s.FxMissing) != 0 {
		t.Fatalf("single %+v", s)
	}
}

// MARK: - ValueAcross

func (h *harness) displayCurrency(user uuid.UUID, code string) {
	h.T.Helper()
	h.exec(`UPDATE users SET display_currency = $2 WHERE id = $1`, user, code)
}

func (h *harness) listIn(user uuid.UUID, name, base string, isDefault bool) uuid.UUID {
	h.T.Helper()
	id := h.list(user, name, isDefault)
	h.exec(`UPDATE portfolio_lists SET base_currency = $2 WHERE id = $1`, id, base)
	return id
}

func (h *harness) across(t *testing.T, user uuid.UUID, rates fx.Rates) portfolio.CrossValuation {
	t.Helper()
	svc := portfolio.ValuationService{Quotes: h.quotes, Closes: portfolio.SnapshotValuator{DB: h.Deps.DB}}
	cv, err := svc.ValueAcross(context.Background(), h.Deps.DB, user, "", rates, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cv
}

func (h *harness) ecb() fx.Rates { return fx.NewStore(h.Deps.DB) }

func component(t *testing.T, cv portfolio.CrossValuation, kind string) portfolio.Component {
	t.Helper()
	for _, c := range cv.Components {
		if c.Kind == kind {
			return c
		}
	}
	t.Fatalf("no %s component in %+v", kind, cv.Components)
	return portfolio.Component{}
}

func holding(cv portfolio.CrossValuation, symbol string) *portfolio.HoldingValuation {
	for i := range cv.Holdings {
		if cv.Holdings[i].Symbol == symbol {
			return &cv.Holdings[i]
		}
	}
	return nil
}

func TestValueAcrossConvertsToDisplay(t *testing.T) {
	h := newHarness(t)
	f := h.crossFixture("across-eur@example.com")
	h.displayCurrency(f.user, "EUR")
	change := 2.0
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100, Change: &change},
		"NOVO": {Symbol: "NOVO", Currency: "DKK", CurrentPrice: 700},
	})
	cv := h.across(t, f.user, h.ecb())
	inv, cash := component(t, cv, "investments"), component(t, cv, "cash")
	if inv.Value != 1000 || inv.Currency != "EUR" || cash.Value != 160 || cash.Currency != "EUR" || len(cv.Components) != 2 {
		t.Fatalf("components %+v", cv.Components)
	}
	if cv.TotalValue != 1160 || cv.Investments() != 1000 || cv.BaseCurrency != "EUR" || cv.DisplayCurrencySource != "user" {
		t.Fatalf("total %v investments %v base %s source %s", cv.TotalValue, cv.Investments(), cv.BaseCurrency, cv.DisplayCurrencySource)
	}
	if cv.Fx.Source == nil || *cv.Fx.Source != "ECB" || !cv.Fx.Converted || len(cv.FxMissing) != 0 {
		t.Fatalf("fx %+v %v", cv.Fx, cv.FxMissing)
	}
	// Each holding converts once, holding currency → display.
	a, n := holding(cv, "AAPL"), holding(cv, "NOVO")
	if a == nil || a.MarketValueInBase == nil || !near2(*a.MarketValueInBase, 800) || a.DayChangeInBase == nil || !near2(*a.DayChangeInBase, 16) {
		t.Fatalf("aapl %+v", a)
	}
	if n == nil || n.Currency != "DKK" || n.MarketValueInBase == nil || !near2(*n.MarketValueInBase, 200) || n.DayChangeInBase != nil {
		t.Fatalf("novo %+v", n)
	}
	if !near2(cv.DayChange, 16) {
		t.Fatalf("dayChange %v", cv.DayChange)
	}
}

func TestValueAcrossFlagOffIsRaw(t *testing.T) {
	h := newHarness(t)
	f := h.crossFixture("across-raw@example.com")
	h.displayCurrency(f.user, "EUR")
	cv := h.across(t, f.user, fx.Passthrough{})
	if cv.TotalValue != 2600 || component(t, cv, "investments").Value != 2400 || component(t, cv, "cash").Value != 200 {
		t.Fatalf("%+v", cv)
	}
	if cv.Fx.Converted || cv.Fx.Source != nil || len(cv.FxMissing) != 0 {
		t.Fatalf("fx %+v %v", cv.Fx, cv.FxMissing)
	}
}

func TestValueAcrossMissingCashRate(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-gbp@example.com")
	h.displayCurrency(user, "EUR")
	list := h.listIn(user, "UK", "GBP", true)
	acct := h.account(user, &list, "manual")
	h.exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'GBP', 100, now(), now())`, uuid.New(), acct)
	h.fxToday("USD", "1.25")
	cv := h.across(t, user, h.ecb())
	if component(t, cv, "cash").Value != 0 || cv.TotalValue != 0 || len(cv.FxMissing) != 1 || cv.FxMissing[0] != "GBP" {
		t.Fatalf("%+v", cv)
	}
}

// No quote, no stored currency, in a CHF list: valued at its stored CHF close,
// converted to the display currency. With no close either it is left out and
// listed in unpriced (no buy-price fallback while converting).
func TestValueAcrossFallbackIsListBase(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-chf@example.com")
	h.displayCurrency(user, "EUR")
	list := h.listIn(user, "CH", "CHF", true)
	h.stock(user, list, "XYZ", 5, 90)
	h.closeAt("XYZ", previousWeekday(time.Now()), 100, "CHF")
	h.fxToday("CHF", "0.95")
	h.quoteSet(map[string]marketdata.QuoteResponse{})
	cv := h.across(t, user, h.ecb())
	x := holding(cv, "XYZ")
	if x == nil || x.Currency != "CHF" || x.MarketValue != 500 || x.MarketValueInBase == nil || !near2(*x.MarketValueInBase, 526.32) {
		t.Fatalf("xyz %+v", x)
	}
	if component(t, cv, "investments").Value != 526.32 || cv.TotalValue != 526.32 || len(cv.Unpriced) != 0 {
		t.Fatalf("%+v unpriced %v", cv.Components, cv.Unpriced)
	}

	other := h.CreateUser("across-chf-noclose@example.com")
	h.displayCurrency(other, "EUR")
	bare := h.listIn(other, "CH", "CHF", false) // display currency is set: default irrelevant
	h.stock(other, bare, "XYZN", 5, 100)
	cv = h.across(t, other, h.ecb())
	if holding(cv, "XYZN") != nil || !slices.Equal(cv.Unpriced, []string{"XYZN"}) || cv.TotalValue != 0 || cv.TotalCost != 0 {
		t.Fatalf("no close: %+v unpriced %v", cv.Holdings, cv.Unpriced)
	}
}

func TestValueAcrossNegativeCash(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-negative@example.com")
	h.displayCurrency(user, "USD")
	list := h.list(user, "Main", true)
	h.stock(user, list, "AAPL", 1, 90)
	h.cash(user, list, -300)
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100}})
	h.fxToday("USD", "1.25")
	cv := h.across(t, user, h.ecb())
	if component(t, cv, "cash").Value != 0 || cv.TotalValue != component(t, cv, "investments").Value || cv.TotalValue != 100 {
		t.Fatalf("%+v", cv.Components)
	}
}

// Each account is floored at zero in its own currency before conversion, as
// the all-portfolios cash always was: -300 and +200 make 200, not 0 or -100.
func TestValueAcrossCashClampPerAccount(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-clamp@example.com")
	h.displayCurrency(user, "USD")
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.cash(user, a, -300)
	h.cash(user, b, 200)
	h.fxToday("USD", "1.25")
	cv := h.across(t, user, h.ecb())
	if component(t, cv, "cash").Value != 200 || cv.TotalValue != 200 {
		t.Fatalf("%+v", cv.Components)
	}
}

// Components are rounded once and the total is their sum: 100.004 + 50.004
// shows 100.00 + 50.00 = 150.00, where the raw sum would round to 150.01.
func TestValueAcrossNonRoundComponents(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("across-round@example.com")
	h.displayCurrency(user, "USD")
	list := h.list(user, "Main", true)
	h.stock(user, list, "AAPL", 1, 90)
	h.cash(user, list, 50.004)
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100.004}})
	h.fxToday("USD", "1.25")
	cv := h.across(t, user, h.ecb())
	inv, cash := component(t, cv, "investments").Value, component(t, cv, "cash").Value
	if inv != 100 || cash != 50 || cv.TotalValue != 150 || cv.TotalValue != inv+cash {
		t.Fatalf("%v + %v = %v", inv, cash, cv.TotalValue)
	}
	if s := h.allSummary(t, user); s.TotalValue != cv.TotalValue {
		t.Fatalf("summary totalValue %v, run %v", s.TotalValue, cv.TotalValue)
	}
	if s := h.allSector(t, user); s.TotalValue != cv.TotalValue || s.InvestedValue != inv || s.CashBalance != cash {
		t.Fatalf("sector %+v, run %v", s, cv.Components)
	}

	// 0.07 + 0.52 leaves float residue (0.5900000000000001); the total is
	// rounded once more, so it is exactly 0.59 and still the components' sum
	// to the cent.
	residue := h.CreateUser("across-residue@example.com")
	h.displayCurrency(residue, "USD")
	rl := h.list(residue, "Main", true)
	h.stock(residue, rl, "PENNY", 1, 0.05)
	h.cash(residue, rl, 0.52)
	h.quoteSet(map[string]marketdata.QuoteResponse{"PENNY": {Symbol: "PENNY", Currency: "USD", CurrentPrice: 0.07}})
	cv = h.across(t, residue, h.ecb())
	inv, cash = component(t, cv, "investments").Value, component(t, cv, "cash").Value
	if inv != 0.07 || cash != 0.52 || cv.TotalValue != 0.59 || cents(inv+cash) != cv.TotalValue {
		t.Fatalf("residue: %v + %v = %v", inv, cash, cv.TotalValue)
	}
	if s := h.allSummary(t, residue); s.TotalValue != 0.59 {
		t.Fatalf("residue summary totalValue %v", s.TotalValue)
	}
}

// A list without cash looks no rate up for it: its base is neither reported
// missing nor counted as a conversion.
func TestValueAcrossNoCashNoCashLookup(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-nocash@example.com")
	h.displayCurrency(user, "EUR")
	uk := h.listIn(user, "UK", "GBP", true)
	h.stock(user, uk, "AAPL", 1, 90)
	h.fxToday("USD", "1.25")
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100}})
	if cv := h.across(t, user, h.ecb()); len(cv.FxMissing) != 0 || cv.TotalValue != 80 {
		t.Fatalf("GBP list: %v %+v", cv.FxMissing, cv.Components)
	}

	other := h.CreateUser("across-nocash-chf@example.com")
	h.displayCurrency(other, "CHF")
	us := h.list(other, "US", true)
	h.stock(other, us, "NESN", 2, 40)
	h.quoteSet(map[string]marketdata.QuoteResponse{"NESN": {Symbol: "NESN", Currency: "CHF", CurrentPrice: 50}})
	if cv := h.across(t, other, h.ecb()); len(cv.FxMissing) != 0 || cv.TotalValue != 100 {
		t.Fatalf("CHF display: %v %+v", cv.FxMissing, cv.Components)
	}
}

// A display currency the ECB job has not fetched yet: CHF is reported
// missing; a CHF-quoted holding still counts (it needs no conversion), and a
// USD holding with no path to CHF is left out, never taken 1:1.
func TestValueAcrossMissingDisplayRate(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-nochf@example.com")
	h.displayCurrency(user, "CHF")
	list := h.list(user, "Main", true)
	h.stock(user, list, "NESN", 2, 40)
	h.stock(user, list, "AAPL", 1, 90)
	h.fxToday("USD", "1.25")
	h.quoteSet(map[string]marketdata.QuoteResponse{
		"NESN": {Symbol: "NESN", Currency: "CHF", CurrentPrice: 50},
		"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100},
	})
	cv := h.across(t, user, h.ecb())
	if !slices.Contains(cv.FxMissing, "CHF") || !slices.Contains(cv.FxMissing, "USD") {
		t.Fatalf("fxMissing %v", cv.FxMissing)
	}
	if component(t, cv, "investments").Value != 100 || cv.TotalValue != 100 {
		t.Fatalf("%+v", cv.Components)
	}
	if a := holding(cv, "AAPL"); a == nil || a.MarketValueInBase != nil {
		t.Fatalf("aapl %+v", a)
	}
}

// The same symbol in two lists is one holding, as the all-portfolios path has
// always merged it.
func TestValueAcrossMergesSymbolAcrossLists(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("across-merge@example.com")
	h.displayCurrency(user, "EUR")
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.stock(user, a, "AAPL", 10, 80)
	h.stock(user, b, "AAPL", 5, 110)
	h.fxToday("USD", "1.25")
	h.quoteSet(map[string]marketdata.QuoteResponse{"AAPL": {Symbol: "AAPL", Currency: "USD", CurrentPrice: 100}})
	cv := h.across(t, user, h.ecb())
	if len(cv.Holdings) != 1 {
		t.Fatalf("holdings %+v", cv.Holdings)
	}
	x := cv.Holdings[0]
	if x.Shares != 15 || x.CostBasis != 1350 || x.AverageBuyPrice != 90 || x.MarketValue != 1500 ||
		x.MarketValueInBase == nil || !near2(*x.MarketValueInBase, 1200) || !near2(cv.TotalCost, 1080) {
		t.Fatalf("%+v", x)
	}
	if p := h.allPnl(t, user); len(p.Items) != 1 || p.Items[0].Shares == nil || *p.Items[0].Shares != 15 {
		t.Fatalf("pnl %+v", p)
	}
}

// The run is per portfolio: cash on a legacy account linked to no portfolio
// belongs to none of them and is not counted.
func TestValueAcrossCountsCashPerPortfolio(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("across-unlinked@example.com")
	h.displayCurrency(user, "USD")
	list := h.list(user, "Main", true)
	h.cash(user, list, 100)
	legacy := h.account(user, nil, "manual")
	h.exec(`INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', 40, now(), now())`, uuid.New(), legacy)
	h.fxToday("USD", "1.25")
	if cv := h.across(t, user, h.ecb()); component(t, cv, "cash").Value != 100 {
		t.Fatalf("%+v", cv.Components)
	}
}

// MARK: - routes with the flag on

func TestSummaryAllPortfoliosUsesDisplayCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	f := h.crossFixture("cross-on-summary@example.com")
	h.displayCurrency(f.user, "EUR")
	s := h.allSummary(t, f.user)
	if s.BaseCurrency != "EUR" || s.TotalValue != 1160 || s.CashBalance != 160 || len(s.FxMissing) != 0 || !s.Fx.Converted {
		t.Fatalf("%+v", s)
	}
	for _, a := range s.Allocation {
		if a.BaseCurrency != "EUR" {
			t.Fatalf("allocation %+v", s.Allocation)
		}
	}
	// One portfolio stays in its own base.
	if one := h.summary(t, f.user, f.listA); one.TotalValue != 1200 {
		t.Fatalf("list A %+v", one)
	}
}

func TestPnlAllPortfoliosUsesDisplayCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	f := h.crossFixture("cross-on-pnl@example.com")
	h.displayCurrency(f.user, "EUR")
	p := h.allPnl(t, f.user)
	if p.BaseCurrency != "EUR" || len(p.Items) != 2 {
		t.Fatalf("%+v", p)
	}
	for _, it := range p.Items {
		if it.BaseCurrency != "EUR" || it.ValueInBase == nil {
			t.Fatalf("item %+v", it)
		}
	}
}

func TestSectorExposureAllPortfoliosUsesDisplayCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	f := h.crossFixture("cross-on-sector@example.com")
	h.displayCurrency(f.user, "EUR")
	s := h.allSector(t, f.user)
	if s.BaseCurrency != "EUR" || s.TotalValue != 1160 || s.InvestedValue != 1000 || s.CashBalance != 160 {
		t.Fatalf("%+v", s)
	}
}

// A symbol held in two currencies is two /pnl rows; its realized P&L is
// reported once, on the first, so the rows sum to the summary's total.
func TestPnlAllPortfoliosRealizedOncePerSymbol(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("cross-realized@example.com")
	h.displayCurrency(user, "EUR")
	a := h.list(user, "A", true)
	b := h.list(user, "B", false)
	h.stockCcy(user, a, "XOM", 2, 50, "USD")
	h.stockCcy(user, b, "XOM", 3, 300, "DKK")
	h.fxToday("USD", "1.25")
	h.fxToday("DKK", "7.0")
	h.quoteSet(map[string]marketdata.QuoteResponse{"XOM": {Symbol: "XOM", Currency: "USD", CurrentPrice: 60}})
	// The DKK lot's quote is another listing's; its DKK close prices it.
	h.closeAt("XOM", previousWeekday(time.Now()), 300, "DKK")
	xom := uuid.New()
	h.exec(`INSERT INTO instruments (id, conid, symbol, exchange, currency, created_at) VALUES ($1, 'x1', 'XOM', 'NYSE', 'USD', now())`, xom)
	acct := h.account(user, &a, "manual")
	h.exec(`INSERT INTO transactions (id, account_id, instrument_id, type, quantity, price, currency, trade_date, realized_pnl, created_at)
		VALUES ($1, $2, $3, 'sell', 1, 1, 'USD', '2026-03-01', 125, now())`, uuid.New(), acct, xom)

	p := h.allPnl(t, user)
	if len(p.Items) != 2 || p.Items[0].Symbol != "XOM" || p.Items[1].Symbol != "XOM" {
		t.Fatalf("items %+v", p.Items)
	}
	carrying, sum := 0, 0.0
	for _, it := range p.Items {
		sum += it.RealizedPnl
		if it.RealizedPnl != 0 {
			carrying++
		}
	}
	s := h.allSummary(t, user)
	if carrying != 1 || s.RealizedPnl != 100 || sum != s.RealizedPnl {
		t.Fatalf("realized on %d rows, sum %v, summary %v: %+v", carrying, sum, s.RealizedPnl, p.Items)
	}
}

// Sector exposure names what it left out: GHOST has no quote and no recent
// close, NESN no CHF rate. Both are out of every amount, across the portfolios
// and in a single one.
func TestSectorExposureListsLeftOut(t *testing.T) {
	seed := func(t *testing.T, email string) (*harness, crossFixture) {
		h := newHarness(t)
		f := h.crossFixture(email)
		h.displayCurrency(f.user, "EUR")
		h.stock(f.user, f.listA, "GHOST", 5, 40)
		h.stock(f.user, f.listA, "NESN", 4, 80)
		h.quotes.quotes["NESN"] = marketdata.QuoteResponse{Symbol: "NESN", Currency: "CHF", CurrentPrice: 90}
		return h, f
	}
	get := func(t *testing.T, h *harness, user uuid.UUID, query string) (allSector, string) {
		r := h.Do(http.MethodGet, "/v1/portfolio/sector-exposure"+query, h.Token(user), nil)
		ok(t, r, 200)
		var s allSector
		r.JSON(t, &s)
		return s, string(r.Body)
	}
	const labels = `"fxMissing":["CHF"],"unpriced":["GHOST"]`
	t.Run("flag on", func(t *testing.T) {
		t.Setenv("FX_VALUATION_ENABLED", "true")
		h, f := seed(t, "sector-left-out@example.com")
		s, raw := get(t, h, f.user, "")
		if !strings.Contains(raw, labels) || s.BaseCurrency != "EUR" || s.TotalValue != 1160 || s.InvestedValue != 1000 ||
			strings.Contains(raw, `"symbol":"GHOST"`) || strings.Contains(raw, `"symbol":"NESN"`) {
			t.Errorf("all: %s", raw)
		}
		s, raw = get(t, h, f.user, "?portfolioId="+f.listA.String())
		if !strings.Contains(raw, labels) || s.BaseCurrency != "USD" || s.TotalValue != 1200 || s.InvestedValue != 1000 {
			t.Errorf("single: %s", raw)
		}
		// Nothing left out: no labels.
		if _, raw = get(t, h, f.user, "?portfolioId="+f.listB.String()); strings.Contains(raw, "fxMissing") || strings.Contains(raw, "unpriced") {
			t.Errorf("nothing left out: %s", raw)
		}
	})
	// Characterisation: the body with the flag off, byte for byte.
	t.Run("flag off", func(t *testing.T) {
		t.Setenv("FX_VALUATION_ENABLED", "false")
		h, f := seed(t, "sector-left-out-off@example.com")
		_, raw := get(t, h, f.user, "")
		// benchmarkAsOf is today.
		raw = regexp.MustCompile(`"benchmarkAsOf":"[^"]*"`).ReplaceAllString(raw, `"benchmarkAsOf":"-"`)
		const want = `{"baseCurrency":"USD","totalValue":3160,"investedValue":2960,"cashBalance":200,"benchmarkName":"S&P 500","benchmarkAsOf":"-",` +
			`"sectors":[{"sector":"Unknown","value":2960,"weightPercent":100,"holdings":[` +
			`{"symbol":"NOVO","value":1400,"weightPercent":47.3},{"symbol":"AAPL","value":1000,"weightPercent":33.78},` +
			`{"symbol":"NESN","value":360,"weightPercent":12.16},{"symbol":"GHOST","value":200,"weightPercent":6.76}]}]}`
		if raw != want {
			t.Errorf("body\n got %s\nwant %s", raw, want)
		}
	})
}
