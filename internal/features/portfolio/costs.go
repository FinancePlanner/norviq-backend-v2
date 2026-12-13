package portfolio

import (
	"context"
	"strings"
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
// raw. A row is in its stored currency, else its latest cached quote's, else
// base, its list's base (HoldingCurrency). A row with no rate is left out,
// never counted 1:1. Call it only with converting rates.
func Costs(ctx context.Context, db portfoliodb.DBTX, rows []CostRow, base, to string, rates fx.Rates, day time.Time) (CostTotals, error) {
	out := CostTotals{BySymbol: map[string]float64{}, Incomplete: map[string]bool{}}
	quoted, err := quoteCurrencies(ctx, db, rows)
	if err != nil {
		return out, err
	}
	book := newRateBook(rates, to, day)
	for _, row := range rows {
		symbol := NormalizeSymbol(row.Symbol)
		currency, _ := HoldingCurrency(row.Currency, quoted[symbol], base)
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

// quoteCurrencies is the currency of the latest cached quote with a price, for
// the symbols of the rows that store no currency.
func quoteCurrencies(ctx context.Context, db portfoliodb.DBTX, rows []CostRow) (map[string]string, error) {
	var symbols []string
	for _, row := range rows {
		if row.Currency == nil {
			symbols = append(symbols, NormalizeSymbol(row.Symbol))
		}
	}
	if len(symbols) == 0 {
		return nil, nil
	}
	quotes, err := portfoliodb.New(db).LatestCachedQuotes(ctx, symbols)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, q := range quotes {
		if q.Price > 0 {
			out[NormalizeSymbol(q.Symbol)] = strings.TrimSpace(q.Currency)
		}
	}
	return out, nil
}
