package portfolio

import (
	"context"
	"maps"
	"slices"
	"time"

	"norviq-api/internal/platform/fx"
)

// ConvertCashInto is cash (portfolios.CashByCurrency: amounts per currency,
// already floored) converted into to at day's rates, minor units scaled to
// the ISO unit (fx.Normalize). A currency with no rate is left out of amount
// and listed in missing (sorted, unique); when any is missing and to itself
// has no rate, to is listed too, as rateBook.noteMissingTarget does. A zero
// amount looks nothing up. Never 1:1: only rates convert. Only fx.ErrMissing
// is absorbed; other rate errors are returned.
func ConvertCashInto(ctx context.Context, rates fx.Rates, cash map[string]float64, to string, day time.Time) (amount float64, missing []string, err error) {
	amount, book, err := convertCashBook(ctx, rates, cash, to, day)
	if err != nil {
		return 0, nil, err
	}
	return amount, book.fxMissing(), nil
}

// convertCashBook is ConvertCashInto returning the book it converted
// through, so a caller can also report its provenance: the oldest fixing and
// the source of the foreign cash it converted (fxAsOf, Provenance.with).
func convertCashBook(ctx context.Context, rates fx.Rates, cash map[string]float64, to string, day time.Time) (float64, *rateBook, error) {
	book := newRateBook(rates, to, day)
	amount, err := book.convertCash(ctx, cash)
	if err != nil {
		return 0, nil, err
	}
	if len(book.missing) > 0 {
		if err := book.noteMissingTarget(ctx); err != nil {
			return 0, nil, err
		}
	}
	return amount, book, nil
}

// convertCash is cash per currency converted into the book's base through
// the book: each amount scaled to its ISO unit and multiplied by the rate;
// a currency with no rate is left out and the book records it. Currencies
// are visited in sorted order, so the sum is the same on every run.
func (b *rateBook) convertCash(ctx context.Context, cash map[string]float64) (float64, error) {
	total := 0.0
	for _, code := range slices.Sorted(maps.Keys(cash)) {
		amount := cash[code]
		if amount == 0 {
			continue
		}
		iso, factor, ok := fx.Normalize(code)
		if !ok {
			iso, factor = code, 1 // no rate exists for it: the lookup records it missing
		}
		r, ok, err := b.lookup(ctx, iso)
		if err != nil {
			return 0, err
		}
		if ok {
			total += amount * factor * r.Value
		}
	}
	return total, nil
}

// unionMissing is a and b merged, sorted and unique; a itself when b is
// empty.
func unionMissing(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}
