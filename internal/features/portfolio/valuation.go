package portfolio

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliodb"
)

// NormalizeSymbol is normalizePortfolioSymbol: trimmed (whitespace and
// newlines) and uppercased, the one definition every portfolio aggregation
// keys symbols by.
func NormalizeSymbol(raw string) string {
	return strings.ToUpper(portfolios.TrimSwift(raw))
}

// QuoteSource is the slice of MarketDataService the valuation reads;
// *marketdata.Service satisfies it.
type QuoteSource interface {
	QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error)
}

// HoldingValuation is one symbol's position, after merging its rows. Every
// amount except the InBase ones is in Currency, the holding's own currency.
type HoldingValuation struct {
	Symbol          string // normalized
	Currency        string // ISO instrument currency, as shown on the wire
	Shares          float64
	CostBasis       float64 // Σ shares*buyPrice across merged rows
	AverageBuyPrice float64 // costBasis/shares
	// CurrentPrice is the live quote; converting, a holding with none takes
	// its stored close here (HasLiveQuote false). Nil when neither.
	CurrentPrice *float64
	// MarketValue is shares * currentPrice. Not converting, a holding with no
	// quote counts at cost (shares * averageBuyPrice); converting, it is left
	// out of the valuation instead (see Valuation.Unpriced).
	MarketValue          float64
	UnrealizedPnl        float64
	UnrealizedPnlPercent *float64
	DayChange            *float64
	DayChangePercent     *float64
	HasLiveQuote         bool
	// Rate is the conversion rate into the base; nil when missing, and when
	// conversion is off.
	Rate *float64
	// MarketValueInBase, UnrealizedPnlInBase and DayChangeInBase are in the
	// base currency; nil when the rate is missing (DayChangeInBase also when
	// there is no day change). With conversion off they equal the raw values,
	// the way the totals have always summed them.
	MarketValueInBase   *float64
	UnrealizedPnlInBase *float64
	DayChangeInBase     *float64

	costInBase float64
}

// Provenance says where converted amounts came from.
type Provenance struct {
	Source    *string `json:"source"`
	AsOf      *string `json:"asOf"`
	Converted bool    `json:"converted"`
}

// Valuation is PortfolioValuation. The totals are base-currency amounts over
// the holdings that have a rate.
type Valuation struct {
	Holdings             []HoldingValuation // value in base desc (unconverted last), shares > 0 only
	HoldingsMarketValue  float64
	TotalCost            float64
	UnrealizedPnl        float64
	UnrealizedPnlPercent *float64
	DayChange            float64
	CashBalance          float64
	TotalValue           float64 // holdings + max(0, cash)
	DayChangePercent     *float64
	AsOf                 time.Time
	BaseCurrency         string
	Fx                   Provenance
	// FxMissing lists the currencies with no rate, sorted and unique. Their
	// holdings are left out of the totals.
	FxMissing []string
	// Unpriced lists the symbols (sorted, unique) left out because they had
	// neither a live quote nor a usable stored close; converting only, nil
	// otherwise and when every holding is priced. A left-out holding counts
	// in no total and is not among Holdings.
	Unpriced []string
}

// ValuationService is DefaultPortfolioValuationService: what holdings are
// worth right now, from live quotes, for display. Quotes are best-effort: a
// provider failure degrades the price-dependent fields, it never fails.
type ValuationService struct {
	Quotes QuoteSource
	// Closes prices a holding with no live quote while converting; nil finds
	// no close, so every such holding is left out.
	Closes CloseSource
	Logger *slog.Logger
}

// CloseSource is where the converting valuation finds the stored close of a
// holding with no live quote; SnapshotValuator satisfies it, so the live and
// the snapshot valuation apply one rule.
type CloseSource interface {
	// LastCloses is the usable close per symbol on or before day; a symbol
	// absent from the result has none.
	LastCloses(ctx context.Context, symbols []string, day time.Time) (map[string]Price, error)
}

const quoteBatchLimit = 100

// position is one symbol's merged rows.
type position struct {
	shares    float64
	rawCost   float64 // Σ shares*buyPrice as stored
	majorCost float64 // the same in ISO units (minor-unit stored currencies scaled)
	currency  *string // first non-null stocks.currency
}

// Value values the given stock rows (already scoped by the caller) into base.
// It is valueInto with base as both the fallback and the target.
//
// With rates not converting (the flag is off) amounts stay raw, exactly as
// before: no listing guard, no minor-unit factor, no conversion, and a holding
// with no quote counts at cost (R25a); only the labels are new. Converting, a
// holding is valued in its own currency at its live quote, else at its latest
// stored close (Closes), else it is left out and listed in Unpriced; a quote
// or close for another listing (a currency mismatch) or at price 0 counts as
// none. Prices scale to ISO units and convert at asOf's rate; a missing rate
// leaves the holding out of the totals. Only fx.ErrMissing is absorbed; other
// rate errors are returned.
func (s ValuationService) Value(ctx context.Context, stocks []portfoliodb.Stock, cashBalance float64, base string, rates fx.Rates, asOf time.Time) (Valuation, error) {
	return s.valueInto(ctx, stocks, cashBalance, base, base, rates, asOf)
}

// valueInto values stock rows held in a list whose base is fallback into the
// target currency. fallback is the currency of a holding whose stored currency
// and price currency are both unset or invalid, and the currency cashBalance
// is in; target is what every amount converts into.
func (s ValuationService) valueInto(ctx context.Context, stocks []portfoliodb.Stock, cashBalance float64, fallback, target string, rates fx.Rates, asOf time.Time) (Valuation, error) {
	if rates == nil {
		rates = fx.Passthrough{}
	}
	return s.valueWith(ctx, stocks, cashBalance, fallback, newRateBook(rates, target, asOf), asOf)
}

// valueWith is valueInto over a rate book the caller may share between
// lists; the book's base is the target. Its Fx and FxMissing cover every
// lookup the book has made so far.
func (s ValuationService) valueWith(ctx context.Context, stocks []portfoliodb.Stock, cashBalance float64, fallback string, book *rateBook, asOf time.Time) (Valuation, error) {
	converting := fx.Converting(book.rates)
	positions := map[string]*position{}
	var order []string
	for i := range stocks {
		st := &stocks[i]
		sym := NormalizeSymbol(st.Symbol)
		if sym == "" {
			continue
		}
		p, ok := positions[sym]
		if !ok {
			p = &position{}
			positions[sym] = p
			order = append(order, sym)
		}
		p.shares += st.Shares
		p.rawCost += float64(st.Shares * st.BuyPrice)
		p.majorCost += float64(st.Shares * st.BuyPrice * storedCostFactor(st.Currency))
		if p.currency == nil {
			p.currency = st.Currency
		}
	}

	quotes := map[string]marketdata.QuoteResponse{}
	for start := 0; start < len(order); start += quoteBatchLimit {
		chunk := order[start:min(start+quoteBatchLimit, len(order))]
		if s.Quotes == nil {
			continue
		}
		batch, err := s.Quotes.QuoteBatch(ctx, chunk)
		if err != nil {
			if s.Logger != nil {
				s.Logger.Warn("portfolio-valuation: quote batch unavailable", "symbols", len(chunk), "error", err)
			}
			continue
		}
		for _, q := range batch.Quotes {
			quotes[NormalizeSymbol(q.Symbol)] = q
		}
	}

	var closes map[string]Price
	if converting {
		var err error
		if closes, err = s.closesFor(ctx, order, positions, quotes, fallback, asOf); err != nil {
			return Valuation{}, err
		}
	}

	holdings := []HoldingValuation{}
	var unpriced []string
	for _, sym := range order {
		p := positions[sym]
		if p.shares <= 0 {
			continue
		}
		q, hasQuote := quotes[sym]
		if converting && q.CurrentPrice <= 0 {
			hasQuote = false
		}
		quote := newPrice(q.CurrentPrice, q.Currency)
		quoteCcy := ""
		if hasQuote {
			quoteCcy = quote.Currency
		}
		currency, mismatch := HoldingCurrency(p.currency, quoteCcy, fallback)
		if !converting {
			// Amounts stay in raw minor units, so the label stays the base.
			if quote.Factor != 1 && hasQuote || storedCostFactor(p.currency) != 1 {
				currency = fallback
			}
			mismatch = false
		}
		if mismatch {
			hasQuote = false // another listing's price
		}
		var closed *Price // the stored close pricing a holding with no quote
		if converting && !hasQuote {
			if c, ok := closes[sym]; ok {
				if ccy, mm := HoldingCurrency(p.currency, c.Currency, fallback); !mm {
					currency, closed = ccy, &c
				}
			}
			if closed == nil {
				unpriced = append(unpriced, sym)
				continue
			}
		}
		cost, factor := p.rawCost, 1.0
		if converting {
			cost = p.majorCost
			if quote.Factor > 0 {
				factor = quote.Factor
			}
		}
		avg := cost / p.shares
		price := avg
		var current *float64
		switch {
		case hasQuote:
			price = q.CurrentPrice * factor
		case closed != nil:
			price = closed.Value * closed.Factor
		}
		if hasQuote || closed != nil {
			cp := price
			current = &cp
		}
		mv := float64(p.shares * price)
		pnl := mv - cost
		h := HoldingValuation{
			Symbol:          sym,
			Currency:        currency,
			Shares:          p.shares,
			CostBasis:       cost,
			AverageBuyPrice: avg,
			CurrentPrice:    current,
			MarketValue:     mv,
			UnrealizedPnl:   pnl,
			HasLiveQuote:    hasQuote,
		}
		if cost > 0 {
			v := (pnl / cost) * 100
			h.UnrealizedPnlPercent = &v
		}
		if hasQuote {
			if q.Change != nil {
				v := *q.Change * factor * p.shares
				h.DayChange = &v
			}
			h.DayChangePercent = q.PercentChange
		}
		rate := 1.0
		converted := true
		if converting {
			r, ok, err := book.lookup(ctx, currency)
			if err != nil {
				return Valuation{}, err
			}
			rate, converted = r.Value, ok
			if ok {
				h.Rate = &r.Value
			}
		}
		if converted {
			mvBase, pnlBase := mv*rate, pnl*rate
			h.MarketValueInBase, h.UnrealizedPnlInBase = &mvBase, &pnlBase
			h.costInBase = cost * rate
			if h.DayChange != nil {
				dcBase := *h.DayChange * rate
				h.DayChangeInBase = &dcBase
			}
		}
		holdings = append(holdings, h)
	}
	sort.SliceStable(holdings, func(i, j int) bool {
		a, b := holdings[i].MarketValueInBase, holdings[j].MarketValueInBase
		if a == nil || b == nil {
			return a != nil && b == nil
		}
		return *a > *b
	})

	if converting && fallback != book.base {
		var err error
		if cashBalance, err = convertCash(ctx, book, fallback, cashBalance); err != nil {
			return Valuation{}, err
		}
	}
	v := summed(holdings, cashBalance, asOf, book)
	sort.Strings(unpriced)
	v.Unpriced = unpriced
	return v, nil
}

// closesFor is the stored close of each held symbol with no usable live
// quote (none, price 0, or another listing's), from Closes on asOf's day.
func (s ValuationService) closesFor(ctx context.Context, order []string, positions map[string]*position, quotes map[string]marketdata.QuoteResponse, fallback string, asOf time.Time) (map[string]Price, error) {
	if s.Closes == nil {
		return nil, nil
	}
	var need []string
	for _, sym := range order {
		p := positions[sym]
		if p.shares <= 0 {
			continue
		}
		if q, ok := quotes[sym]; ok && q.CurrentPrice > 0 {
			if _, mismatch := HoldingCurrency(p.currency, newPrice(q.CurrentPrice, q.Currency).Currency, fallback); !mismatch {
				continue
			}
		}
		need = append(need, sym)
	}
	if len(need) == 0 {
		return nil, nil
	}
	return s.Closes.LastCloses(ctx, need, StartOfDay(asOf))
}

// summed is the valuation's totals over its holdings (in the book's base) and
// cash (already in it).
func summed(holdings []HoldingValuation, cashBalance float64, asOf time.Time, book *rateBook) Valuation {
	v := Valuation{Holdings: holdings, CashBalance: cashBalance, AsOf: asOf, BaseCurrency: book.base, FxMissing: book.fxMissing()}
	for i := range holdings {
		h := &holdings[i]
		if h.MarketValueInBase != nil {
			v.HoldingsMarketValue += *h.MarketValueInBase
		}
		if h.UnrealizedPnlInBase != nil {
			v.UnrealizedPnl += *h.UnrealizedPnlInBase
		}
		v.TotalCost += h.costInBase
		if h.DayChangeInBase != nil {
			v.DayChange += *h.DayChangeInBase
		}
	}
	v.TotalValue = v.HoldingsMarketValue + math.Max(0, cashBalance)
	if v.TotalCost > 0 {
		p := (v.UnrealizedPnl / v.TotalCost) * 100
		v.UnrealizedPnlPercent = &p
	}
	if prev := v.TotalValue - v.DayChange; prev > 0 {
		p := (v.DayChange / prev) * 100
		v.DayChangePercent = &p
	}
	v.Fx = book.provenance()
	return v
}

// round2 is `(value * 100).rounded() / 100` (half away from zero).
func round2(v float64) float64 { return math.Round(v*100) / 100 }

func round2Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := round2(*p)
	return &v
}

// percentage is PortfolioController.percentage.
func percentage(value, total float64) float64 {
	if total <= 0 {
		return 0
	}
	return round2((value / total) * 100)
}
