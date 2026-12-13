package portfolio

import (
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliocoredb"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// Component kinds of a cross-portfolio valuation.
const (
	ComponentInvestments = "investments"
	ComponentCash        = "cash"
)

// Component is one part of a cross-portfolio total, rounded to the cent and
// in the display currency.
type Component struct {
	Kind     string
	Value    float64
	Currency string
}

// CrossValuation is the user's actual portfolios valued in their display
// currency (BaseCurrency). TotalValue is computed once, as the sum of the
// rounded Components (itself rounded, so it is an exact cent amount); every
// cross-portfolio total reads it rather than re-summing.
type CrossValuation struct {
	Valuation
	DisplayCurrencySource string
	// Components are investments then cash, each rounded; they sum exactly
	// to TotalValue. Cash is the converted cash floored at zero.
	Components []Component

	book *rateBook // the run's rates, for RateInto
}

// RateInto is the rate from ccy into the display currency on the run's day,
// from the run's own rate book; ok is false when there is none. It records
// nothing: FxMissing and Fx stay the run's.
func (c CrossValuation) RateInto(ctx context.Context, ccy string) (rate float64, ok bool, err error) {
	if c.book == nil {
		return 0, false, nil
	}
	if l, hit := c.book.cache[ccy]; hit {
		return l.rate.Value, l.ok, nil
	}
	r, err := c.book.rates.Rate(ctx, ccy, c.book.base, c.book.day)
	switch {
	case err == nil:
		return r.Value, true, nil
	case errors.Is(err, fx.ErrMissing):
		return 0, false, nil
	}
	return 0, false, err
}

// Investments is the investments component: the holdings' value in the
// display currency, rounded.
func (c CrossValuation) Investments() float64 {
	for _, comp := range c.Components {
		if comp.Kind == ComponentInvestments {
			return comp.Value
		}
	}
	return 0
}

// ValueAcross values the user's actual portfolios (the all-portfolios set)
// into their display currency in one run. Each list is valued on its own (its
// base is the fallback currency), so each lot is priced
// by its own quote-else-close rule, and every amount converts once, straight
// into the display currency, through one rate book shared by all lists. Each
// list's cash converts per currency (portfolios.CashByCurrency: each row
// floored at zero first, as TotalCashBalance always has); a currency with no
// rate leaves that cash out and is listed in FxMissing, like a holding's. The
// same symbol in the same currency across lists is one
// holding; a lot left out unpriced is not merged, and its symbol is in
// Unpriced (once, sorted) when any lot of it was left out.
//
// With rates not converting (the flag is off) the amounts are the raw sums,
// with empty Fx and FxMissing.
func (s ValuationService) ValueAcross(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string, rates fx.Rates, asOf time.Time) (CrossValuation, error) {
	if rates == nil {
		rates = fx.Passthrough{}
	}
	display, source, err := ResolveDisplayCurrency(ctx, db, userID, acceptLanguage)
	if err != nil {
		return CrossValuation{}, err
	}
	core := portfoliocoredb.New(db)
	ids, err := core.ActualPortfolioListIDs(ctx, userID)
	if err != nil {
		return CrossValuation{}, err
	}
	byList := map[uuid.UUID][]portfoliodb.Stock{}
	if len(ids) > 0 {
		stocks, err := portfoliodb.New(db).StocksForUserLists(ctx, portfoliodb.StocksForUserListsParams{UserID: userID, ListIds: ids})
		if err != nil {
			return CrossValuation{}, err
		}
		for i := range stocks {
			byList[stocks[i].PortfolioListID] = append(byList[stocks[i].PortfolioListID], stocks[i])
		}
	}

	book := newRateBook(rates, display, asOf)
	converting := fx.Converting(rates)
	var holdings []HoldingValuation
	merged := map[string]int{} // symbol + currency → index in holdings
	unpriced := map[string]bool{}
	cash := 0.0
	for _, id := range ids {
		list, err := core.GetPortfolioList(ctx, id)
		if err != nil {
			return CrossValuation{}, err
		}
		// Converting, each currency of the list's cash goes straight into the
		// display currency through the book; otherwise the list's raw total,
		// as before.
		listCash := 0.0
		if converting {
			byCcy, err := portfolios.CashByCurrency(ctx, db, userID, id)
			if err != nil {
				return CrossValuation{}, err
			}
			converted, err := book.convertCash(ctx, byCcy)
			if err != nil {
				return CrossValuation{}, err
			}
			cash += converted
		} else if listCash, err = portfolios.TotalCashBalance(ctx, db, userID, &id); err != nil {
			return CrossValuation{}, err
		}
		v, err := s.valueWith(ctx, byList[id], listCash, list.BaseCurrency, book, asOf)
		if err != nil {
			return CrossValuation{}, err
		}
		cash += v.CashBalance
		for _, sym := range v.Unpriced {
			unpriced[sym] = true
		}
		for j := range v.Holdings {
			h := &v.Holdings[j]
			key := h.Symbol + "\x00" + h.Currency
			if i, ok := merged[key]; ok {
				mergeHolding(&holdings[i], h)
				continue
			}
			merged[key] = len(holdings)
			holdings = append(holdings, *h)
		}
	}
	if holdings == nil {
		holdings = []HoldingValuation{}
	}
	sort.SliceStable(holdings, func(i, j int) bool { return lessInBase(holdings[i].MarketValueInBase, holdings[j].MarketValueInBase) })
	if len(book.missing) > 0 {
		if err := book.noteMissingTarget(ctx); err != nil {
			return CrossValuation{}, err
		}
	}

	investments := Component{Kind: ComponentInvestments, Currency: display}
	cashComp := Component{Kind: ComponentCash, Value: round2(math.Max(0, cash)), Currency: display}
	v := summed(holdings, cashComp.Value, asOf, book)
	investments.Value = round2(v.HoldingsMarketValue)
	// Rounded again: the sum of two cent amounts can carry float residue.
	v.TotalValue = round2(investments.Value + cashComp.Value)
	for sym := range unpriced {
		v.Unpriced = append(v.Unpriced, sym)
	}
	sort.Strings(v.Unpriced)
	v.DayChangePercent = nil
	if prev := v.TotalValue - v.DayChange; prev > 0 {
		p := (v.DayChange / prev) * 100
		v.DayChangePercent = &p
	}
	return CrossValuation{Valuation: v, DisplayCurrencySource: source, Components: []Component{investments, cashComp}, book: book}, nil
}

// noteMissingTarget lists the book's base itself in FxMissing when it has no
// rate (a display currency the ECB job has not fetched yet): the lookups only
// name the currency converted from, which hides that every other currency is
// missing for the same reason.
func (b *rateBook) noteMissingTarget(ctx context.Context) error {
	if b.base == "EUR" || slices.Contains(b.missing, b.base) {
		return nil
	}
	_, err := b.rates.Rate(ctx, "EUR", b.base, b.day)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fx.ErrMissing):
		b.missing = append(b.missing, b.base)
		return nil
	}
	return err
}

// mergeHolding adds h, the same symbol in the same currency from another
// list, into into. Amounts add up. Both share the rate; the price fields
// (current price, live-quote flag, day-change percent) come from a
// live-quoted lot when either is one, else they stay as they are.
func mergeHolding(into, h *HoldingValuation) {
	if !into.HasLiveQuote && h.HasLiveQuote {
		into.CurrentPrice, into.HasLiveQuote, into.DayChangePercent = h.CurrentPrice, true, h.DayChangePercent
	}
	into.Shares += h.Shares
	into.CostBasis += h.CostBasis
	into.MarketValue += h.MarketValue
	into.UnrealizedPnl += h.UnrealizedPnl
	into.costInBase += h.costInBase
	into.AverageBuyPrice = into.CostBasis / into.Shares
	into.UnrealizedPnlPercent = nil
	if into.CostBasis > 0 {
		p := (into.UnrealizedPnl / into.CostBasis) * 100
		into.UnrealizedPnlPercent = &p
	}
	into.DayChange = addPtr(into.DayChange, h.DayChange)
	into.MarketValueInBase = addPtr(into.MarketValueInBase, h.MarketValueInBase)
	into.UnrealizedPnlInBase = addPtr(into.UnrealizedPnlInBase, h.UnrealizedPnlInBase)
	into.DayChangeInBase = addPtr(into.DayChangeInBase, h.DayChangeInBase)
}

// addPtr is a + b, nil only when both are nil.
func addPtr(a, b *float64) *float64 {
	if a == nil && b == nil {
		return nil
	}
	v := 0.0
	if a != nil {
		v += *a
	}
	if b != nil {
		v += *b
	}
	return &v
}
