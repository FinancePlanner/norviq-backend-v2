package portfolio

import "norviq-api/internal/platform/fx"

// HoldingCurrency is the ISO currency a holding's prices and cost are in.
//
// A valid stock currency wins, and any valid quote currency that differs from
// it is a listing mismatch (the quote is for a different listing than the one
// held, so its price cannot be trusted). Otherwise a valid quote currency is
// used, and failing that the list's base. Invalid codes ("", "N/A") count as
// unset.
func HoldingCurrency(stockCurrency *string, quoteCurrency, base string) (currency string, listingMismatch bool) {
	quote, _, quoteOK := fx.Normalize(quoteCurrency)
	if stockCurrency != nil {
		if stock, _, ok := fx.Normalize(*stockCurrency); ok {
			return stock, quoteOK && quote != stock
		}
	}
	if quoteOK {
		return quote, false
	}
	return base, false
}

// MergeCurrency is the currency of one row made from two: the first that is
// set, held before incoming. ok is false for two different units, since their
// costs cannot be averaged; that includes GBP and GBp. GBX and GBp are two
// spellings of one unit and fit: the held one stays. The deletion, update and
// create merges and logged trades use it (through FirstFit to pick the row).
func MergeCurrency(held, incoming *string) (merged *string, ok bool) {
	if held == nil {
		return incoming, true
	}
	if incoming != nil && !sameUnit(*held, *incoming) {
		return nil, false
	}
	return held, true
}

// sameUnit reports whether two codes price in the same unit of one currency.
func sameUnit(a, b string) bool {
	if a == b {
		return true
	}
	x, xFactor, xOK := fx.Normalize(a)
	y, yFactor, yOK := fx.Normalize(b)
	return xOK && yOK && x == y && xFactor == yFactor
}

// FirstFit returns the index of the first row in rows (callers pass them
// oldest first) whose currency fits carried under MergeCurrency, or -1 when
// none fits. A nil carried fits every row, and so does a row with none.
func FirstFit(rows []*string, carried *string) int {
	for i, c := range rows {
		if _, ok := MergeCurrency(c, carried); ok {
			return i
		}
	}
	return -1
}
