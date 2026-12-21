package portfolio

import (
	"context"
	"slices"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/store/portfoliodb"
)

// CostRow is one holding row as Costs reads it.
type CostRow struct {
	Symbol   string
	Shares   float64
	BuyPrice float64
	Currency *string // the stored code; nil is none
}

// CostTotals is the cost of holding rows converted into one currency.
type CostTotals struct {
	// BySymbol sums the rows that converted, keyed by NormalizeSymbol.
	BySymbol map[string]float64
	// Incomplete holds the symbols with a row left out for want of a rate.
	Incomplete map[string]bool
	// FxMissing lists the currencies with no rate, sorted and unique.
	FxMissing []string
}

// Costs converts rows' cost (shares x buy price) into to at day's rates, each
// row on its own, so two rows of a symbol in different currencies never add
// raw. A row is in its stored currency, else its latest cached quote's, else its
// last stored close's (LastCloses), else base, its list's base, as the
// converting valuation reads it. A row with no rate is left out, never counted
// 1:1. Call it only with converting rates.
func Costs(ctx context.Context, db portfoliodb.DBTX, rows []CostRow, base, to string, rates fx.Rates, day time.Time) (CostTotals, error) {
	out := CostTotals{BySymbol: map[string]float64{}, Incomplete: map[string]bool{}}
	priced, err := priceCurrencies(ctx, db, rows, day)
	if err != nil {
		return out, err
	}
	book := newRateBook(rates, to, day)
	for _, row := range rows {
		symbol := NormalizeSymbol(row.Symbol)
		if row.Shares == 0 {
			out.BySymbol[symbol] += 0 // listed, and costs nothing in any currency
			continue
		}
		currency, _ := HoldingCurrency(row.Currency, priced[symbol], base)
		rate, ok, err := book.lookup(ctx, currency)
		if err != nil {
			return out, err
		}
		if !ok {
			out.Incomplete[symbol] = true
			continue
		}
		out.BySymbol[symbol] += row.Shares * row.BuyPrice * storedCostFactor(row.Currency) * rate.Value
	}
	if len(book.missing) > 0 {
		if err := book.noteMissingTarget(ctx); err != nil {
			return out, err
		}
	}
	out.FxMissing = book.fxMissing()
	return out, nil
}

// priceCurrencies is the currency of the price of each symbol with a row that
// states no valid currency: its latest cached quote's, else its last stored
// close's. A symbol with neither is absent.
func priceCurrencies(ctx context.Context, db portfoliodb.DBTX, rows []CostRow, day time.Time) (map[string]string, error) {
	var symbols []string
	for _, row := range rows {
		if row.Currency != nil {
			if _, _, ok := fx.Normalize(*row.Currency); ok {
				continue
			}
		}
		symbols = append(symbols, NormalizeSymbol(row.Symbol))
	}
	valuator := SnapshotValuator{DB: db}
	quotes, err := valuator.latestQuotes(ctx, symbols)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, q := range quotes {
		if iso, _, ok := fx.Normalize(q.currency); ok {
			out[q.symbol] = iso
		}
	}
	symbols = slices.DeleteFunc(symbols, func(symbol string) bool { return out[symbol] != "" })
	closes, err := valuator.LastCloses(ctx, symbols, day)
	if err != nil {
		return nil, err
	}
	for symbol, c := range closes {
		out[symbol] = c.Currency
	}
	return out, nil
}
