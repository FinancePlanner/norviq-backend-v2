package statistics

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/features/market"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/server"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// CrossValuer is the cross-portfolio valuation run the overview reads while
// FX valuation is enabled: portfolio.ValuationService.ValueAcross.
type CrossValuer interface {
	ValueAcross(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string, rates fx.Rates, asOf time.Time) (portfolio.CrossValuation, error)
}

// CrossWith is the cross-portfolio valuation over quotes, pricing a holding
// with no live quote from its stored close, as the portfolio summary does.
func CrossWith(d *server.Deps, quotes portfolio.QuoteSource) CrossValuer {
	return portfolio.ValuationService{Quotes: quotes, Closes: portfolio.SnapshotValuator{DB: d.DB}, Logger: d.Logger}
}

// SharedCross is CrossWith over the shared market data service, which it
// looks up on the first run, so nothing reaches for it while FX valuation is
// disabled.
func SharedCross(d *server.Deps) CrossValuer { return sharedCross{d: d} }

type sharedCross struct{ d *server.Deps }

func (s sharedCross) ValueAcross(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string, rates fx.Rates, asOf time.Time) (portfolio.CrossValuation, error) {
	quotes, err := market.SharedService(s.d)
	if err != nil {
		return portfolio.CrossValuation{}, err
	}
	return CrossWith(s.d, quotes).ValueAcross(ctx, db, userID, acceptLanguage, rates, asOf)
}

var errNoCross = errors.New("statistics: FX valuation is enabled but no cross-portfolio valuation is wired")

// crossRun is the one cross-portfolio run an overview or a sector-gains call
// reads, valued at asOf with the stored ECB rates.
func (r *Repository) crossRun(ctx context.Context, userID uuid.UUID, acceptLanguage string, asOf time.Time) (portfolio.CrossValuation, error) {
	if r.cross == nil {
		return portfolio.CrossValuation{}, errNoCross
	}
	return r.cross.ValueAcross(ctx, r.db, userID, acceptLanguage, portfolio.RatesFor(r.db), asOf)
}

// convertedSnapshots are the run's holdings as overview rows, every amount in
// the display currency. A holding with no rate is left out (its currency is
// in the run's FxMissing), never counted at its native amount; one the run
// left out unpriced is not among its holdings. The daily change is the run's
// (the quote's native change at the holding's rate), its percent the quote's;
// the weekly and monthly percents are the legacy ones, from the cached quote
// (else the last close) against the price history. The calendar takes the
// row's closes at closeRate.
func convertedSnapshots(ctx context.Context, cv portfolio.CrossValuation, quotes map[string]quote, history map[string][]bar, asOf time.Time) ([]snapshotRow, error) {
	out := make([]snapshotRow, 0, len(cv.Holdings))
	for i := range cv.Holdings {
		h := &cv.Holdings[i]
		if h.MarketValueInBase == nil {
			continue
		}
		mv := *h.MarketValueInBase
		pnl := 0.0
		if h.UnrealizedPnlInBase != nil {
			pnl = *h.UnrealizedPnlInBase
		}
		rate, missing, err := closeRate(ctx, cv, quotes, h.Symbol)
		if err != nil {
			return nil, err
		}
		hist := history[h.Symbol]
		var current *float64
		if q, ok := quotes[h.Symbol]; ok {
			current = &q.price
		} else if len(hist) > 0 {
			current = &hist[len(hist)-1].close
		}
		change, changePercent := dayChange(mv, h.DayChangeInBase, h.DayChangePercent)
		out = append(out, snapshotRow{
			symbol:               h.Symbol,
			shares:               h.Shares,
			costBasis:            mv - pnl,
			marketValue:          mv,
			dailyChangePercent:   changePercent,
			weeklyChangePercent:  percentChange(current, referencePrice(hist, addDays(asOf, -7))),
			monthlyChangePercent: percentChange(current, referencePrice(hist, addDays(asOf, -30))),
			unrealizedPnl:        pnl,
			dailyChange:          &change,
			rate:                 rate,
			calendarOut:          rate == nil,
			calendarMissing:      missing,
		})
	}
	return out, nil
}

// closeRate converts a symbol's stored closes into the display currency. The
// price history has no currency: its closes are in the unit the symbol is
// quoted in, which only the cached quote names (minor units such as GBp
// included), whatever the holding's own currency. So it is that unit's factor
// times the rate of its currency from the run's own rate book; nil (the row
// is left out of the calendar) with no cached quote, an unknown code, or no
// rate. missing names the currency when the row is left out for want of a
// rate: the ISO code with no rate, or a non-blank code no rate can exist for
// (keyed trimmed and uppercased, as converted cash keys one). It is "" with
// no cached quote: the unit is unknown, which is not a rate problem.
func closeRate(ctx context.Context, cv portfolio.CrossValuation, quotes map[string]quote, symbol string) (rate *float64, missing string, err error) {
	q, ok := quotes[symbol]
	if !ok {
		return nil, "", nil
	}
	iso, factor, ok := fx.Normalize(q.currency)
	if !ok {
		return nil, strings.ToUpper(strings.TrimSpace(q.currency)), nil
	}
	r, ok, err := cv.RateInto(ctx, iso)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, iso, nil
	}
	v := r * factor
	return &v, "", nil
}

// calendarFxMissing is the currencies only the calendar lacked a rate for,
// kept apart from the run's FxMissing: they cost no amount, only calendar
// points, so only a response that carries the calendar lists them. A row out
// of the calendar for want of a rate loses something when it has stored
// closes, or when no row adds any close and the calendar falls back to one
// point over the rows' market value (calendarFallback leaves it out). When
// any is listed and the display currency itself has no rate, that is listed
// too, as the run lists it. Sorted and unique; nil when none. A row out for
// want of a cached quote adds nothing.
func calendarFxMissing(ctx context.Context, cv portfolio.CrossValuation, rows []snapshotRow, history map[string][]bar) ([]string, error) {
	fallback := true
	for _, r := range rows {
		if !r.calendarOut && len(history[r.symbol]) > 0 {
			fallback = false
			break
		}
	}
	var out []string
	for _, r := range rows {
		if r.calendarMissing != "" && (fallback || len(history[r.symbol]) > 0) {
			out = append(out, r.calendarMissing)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if cv.BaseCurrency != "EUR" {
		_, ok, err := cv.RateInto(ctx, "EUR")
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, cv.BaseCurrency)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// dayChange is a holding's absolute day change (in the display currency) and
// its percent, each completing the other when only one is known: no change at
// all is zero with no percent.
func dayChange(marketValue float64, change, percent *float64) (float64, *float64) {
	switch {
	case change != nil && percent == nil:
		if prev := marketValue - *change; prev > 0 {
			p := *change / prev * 100
			return *change, &p
		}
		return *change, nil
	case change == nil && percent != nil:
		if ratio := 1 + *percent/100; ratio != 0 {
			return marketValue - marketValue/ratio, percent
		}
		return 0, percent
	case change == nil:
		return 0, nil
	}
	return *change, percent
}

// heldSymbols are the symbols the run holds: its holdings, those with no
// rate included, and those it left out unpriced.
func heldSymbols(cv portfolio.CrossValuation) []string {
	symbols := make([]string, 0, len(cv.Holdings)+len(cv.Unpriced))
	for i := range cv.Holdings {
		symbols = append(symbols, cv.Holdings[i].Symbol)
	}
	return uniqueSymbols(append(symbols, cv.Unpriced...))
}

// withRun labels the view model with the run's currency and provenance.
func (m ViewModel) withRun(cv portfolio.CrossValuation) ViewModel {
	currency, source, provenance := cv.BaseCurrency, cv.DisplayCurrencySource, cv.Fx
	m.Currency, m.DisplayCurrencySource, m.Fx = &currency, &source, &provenance
	m.FxMissing = cv.FxMissing
	m.Unpriced = cv.Unpriced
	if m.Unpriced == nil {
		m.Unpriced = []string{}
	}
	m.ImportedStocks.TotalMarketValue = cv.Investments()
	return m
}
