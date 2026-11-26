package portfolio_test

import (
	"net/http"
	"testing"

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
