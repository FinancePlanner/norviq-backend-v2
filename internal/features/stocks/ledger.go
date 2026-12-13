package stocks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliocoredb"
	"norviq-api/internal/store/stocksdb"

	"github.com/google/uuid"
)

// LedgerTradeSide is LedgerTradeSide.
type LedgerTradeSide int

const (
	LedgerBuy LedgerTradeSide = iota
	LedgerSell
)

// Transaction types (TransactionType raw values).
const (
	TransactionTypeBuy  = "buy"
	TransactionTypeSell = "sell"
)

// LedgerTrade is LedgerTrade.
type LedgerTrade struct {
	Symbol    string
	Side      LedgerTradeSide
	Quantity  float64
	Price     float64
	TradeDate time.Time
	// InstrumentID nil: the share and cash changes still happen, only the
	// Transaction row is skipped.
	InstrumentID *uuid.UUID
	ExternalID   string
	// StockID sells from this exact row; nil is the row for Symbol that tradeFit
	// picks by the trade's currency.
	StockID *uuid.UUID
	// Currency is the trade's own currency, as quoted (GBX: price in pence). A
	// buy stores it on the holding. Blank fits any row, leaves the holding's
	// currency as it is, books the cash in portfolios.ManualAccountCurrency
	// (the portfolio's base when it is a currency code, else USD) and labels
	// the transaction with saleCurrencyOf the holding.
	Currency string
	// Fees is stored on the transaction as is; nil stores none.
	Fees *float64
}

// LedgerTradeResult is LedgerTradeResult.
type LedgerTradeResult struct {
	Symbol          string
	RemainingShares float64
}

// LedgerTradeError is LedgerTradeRecorderError. It is not an Abort: a
// handler maps it with ledgerHTTPError (Vapor let it escape as a 500).
type LedgerTradeError struct {
	Kind   string // holdingNotFound, insufficientShares, insufficientCash, currencyMismatch
	Symbol string
}

func (e *LedgerTradeError) Error() string { return fmt.Sprintf("%s(%q)", e.Kind, e.Symbol) }

// ledgerHTTPError turns a LedgerTradeError into the 4xx the request
// deserves (a concurrent sell can empty or shrink the holding after the
// handler's own checks); any other error passes through.
func ledgerHTTPError(err error) error {
	var le *LedgerTradeError
	if !errors.As(err, &le) {
		return err
	}
	switch le.Kind {
	case "holdingNotFound":
		return errStockNotFound()
	case "insufficientShares":
		return httpx.BadRequest("Cannot sell more shares than owned.")
	case "insufficientCash":
		return httpx.Unprocessable("Not enough cash to buy " + le.Symbol + ".")
	case "currencyMismatch":
		return httpx.Unprocessable("You hold " + le.Symbol + " in another currency.")
	}
	return err
}

// AccountResolver picks the account a trade books against.
type AccountResolver func(ctx context.Context, db portfoliocoredb.DBTX, userID, portfolioID uuid.UUID) (portfoliocoredb.Account, error)

// LedgerTradeRecorder is LedgerTradeRecorder: the one place a trade changes a
// portfolio, keeping stocks, the account's cash_balances and transactions in
// step. The caller owns the database transaction: any error here must roll
// back every trade in the batch.
type LedgerTradeRecorder struct {
	Now func() time.Time
	// SkipCash records shares and transactions only: cash_balances is never
	// read, checked or written.
	SkipCash bool
}

const (
	ledgerEpsilon       = 1e-9
	ledgerCashTolerance = 0.005
)

func (r LedgerTradeRecorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return portfolios.Now()
}

// Record is LedgerTradeRecorder.record. A nil resolver is
// ManualAccountResolver.findOrCreate. Cash moves in the row for cashLeg of
// the trade's currency (blank: portfolios.ManualAccountCurrency, the
// portfolio's base when it is a currency code), so a GBX trade moves pounds
// in the GBP row. The transaction row keeps the trade's own currency; blank is
// labeled with the holding's (saleCurrencyOf).
func (r LedgerTradeRecorder) Record(ctx context.Context, db stocksdb.DBTX, trades []LedgerTrade, userID, portfolioID uuid.UUID, sourceProvider *string, resolve AccountResolver) ([]LedgerTradeResult, error) {
	if resolve == nil {
		resolve = portfolios.FindOrCreateManualAccount
	}
	q := stocksdb.New(db)
	account, err := resolve(ctx, db, userID, portfolioID)
	if err != nil {
		return nil, err
	}
	// One cash row per major currency the batch touches, loaded on first use
	// and written back at the end in first-touched order.
	type cashRow struct {
		row    stocksdb.CashBalance
		exists bool
	}
	var cashRows map[string]*cashRow
	var cashOrder []string
	base := ""
	// cashFor is the row a trade's cash moves in, and the factor that scales
	// the trade's amount into that row's currency.
	cashFor := func(t LedgerTrade) (*cashRow, float64, error) {
		currency := t.Currency
		if currency == "" {
			if base == "" {
				if base, err = portfolios.ManualAccountCurrency(ctx, db, portfolioID); err != nil {
					return nil, 0, err
				}
			}
			currency = base
		}
		currency, factor := cashLeg(currency, 1)
		if c, ok := cashRows[currency]; ok {
			return c, factor, nil
		}
		rows, err := q.CashRow(ctx, stocksdb.CashRowParams{AccountID: account.ID, Currency: currency})
		if err != nil {
			return nil, 0, err
		}
		c := &cashRow{row: stocksdb.CashBalance{ID: uuid.New(), AccountID: account.ID, Currency: currency, Balance: 0}}
		if len(rows) > 0 {
			c = &cashRow{row: rows[0], exists: true}
		}
		if cashRows == nil {
			cashRows = map[string]*cashRow{}
		}
		cashRows[currency] = c
		cashOrder = append(cashOrder, currency)
		return c, factor, nil
	}

	results := make([]LedgerTradeResult, 0, len(trades))
	for _, t := range trades {
		var stock stocksdb.Stock
		var remaining float64
		var realized *float64
		switch t.Side {
		case LedgerSell:
			var pnl float64
			if stock, remaining, pnl, err = r.applySell(ctx, q, t, userID, portfolioID); err != nil {
				return nil, err
			}
			realized = &pnl
			if !r.SkipCash {
				cash, factor, err := cashFor(t)
				if err != nil {
					return nil, err
				}
				cash.row.Balance += t.Quantity * t.Price * factor
			}
		case LedgerBuy:
			var cash *cashRow
			var cost float64
			if !r.SkipCash {
				var factor float64
				if cash, factor, err = cashFor(t); err != nil {
					return nil, err
				}
				cost = t.Quantity * t.Price * factor
				if !(cash.row.Balance+ledgerCashTolerance >= cost) {
					return nil, &LedgerTradeError{Kind: "insufficientCash", Symbol: t.Symbol}
				}
			}
			if stock, err = r.applyBuy(ctx, q, t, userID, portfolioID, sourceProvider); err != nil {
				return nil, err
			}
			remaining = stock.Shares
			if !r.SkipCash {
				cash.row.Balance -= cost
			}
		}
		if t.InstrumentID != nil {
			typ := TransactionTypeSell
			if t.Side == LedgerBuy {
				typ = TransactionTypeBuy
			}
			ext, qty, price := t.ExternalID, t.Quantity, t.Price
			currency := t.Currency
			if currency == "" {
				if currency, err = saleCurrencyOf(ctx, db, &stock); err != nil {
					return nil, err
				}
			}
			if _, err := q.InsertTransaction(ctx, stocksdb.InsertTransactionParams{
				ID: uuid.New(), AccountID: account.ID, InstrumentID: *t.InstrumentID, ExternalID: &ext,
				Type: typ, Quantity: &qty, Price: &price, Currency: currency, Fees: t.Fees,
				TradeDate: t.TradeDate.UTC(), RealizedPnl: realized, Now: r.now(),
			}); err != nil {
				return nil, err
			}
		}
		results = append(results, LedgerTradeResult{Symbol: t.Symbol, RemainingShares: remaining})
	}
	if r.SkipCash {
		return results, nil
	}
	now := r.now()
	asOf := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	for _, currency := range cashOrder {
		cash := cashRows[currency].row
		if cashRows[currency].exists {
			err = q.UpdateCashBalance(ctx, stocksdb.UpdateCashBalanceParams{ID: cash.ID, Balance: cash.Balance, AsOf: asOf, UpdatedAt: &now})
		} else {
			err = q.InsertCashBalance(ctx, stocksdb.InsertCashBalanceParams{ID: cash.ID, AccountID: cash.AccountID, Currency: cash.Currency, Balance: cash.Balance, AsOf: asOf, Now: now})
		}
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

// cashLeg is the cash side of a trade in currency: the major-unit code and
// the amount scaled into it (a GBX amount in pence lands as pounds), through
// fx.Normalize. Any code fx.Normalize does not accept passes through as is.
func cashLeg(currency string, amount float64) (string, float64) {
	iso, factor, ok := fx.Normalize(currency)
	if !ok {
		return currency, amount
	}
	return iso, amount * factor
}

// tradeHolding is the row a trade with no StockID changes, picked by tradeFit.
// nil means the symbol is not held; held only in other currencies is an error.
func tradeHolding(ctx context.Context, q *stocksdb.Queries, t LedgerTrade, userID, portfolioID uuid.UUID) (*stocksdb.Stock, error) {
	rows, err := q.StocksInList(ctx, stocksdb.StocksInListParams{UserID: userID, PortfolioListID: portfolioID, Symbol: t.Symbol})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	currencies := make([]*string, len(rows))
	for i := range rows {
		currencies[i] = rows[i].Currency
	}
	fit := tradeFit(currencies, statedCurrency(t.Currency))
	if fit < 0 {
		return nil, &LedgerTradeError{Kind: "currencyMismatch", Symbol: t.Symbol}
	}
	return &rows[fit], nil
}

// tradeFit is the index of the row a trade belongs to, rows passed oldest
// first: the oldest priced in the unit it states, else the oldest with no
// currency, else -1. A trade that states none takes the oldest row.
func tradeFit(rows []*string, stated *string) int {
	if stated == nil && len(rows) > 0 {
		return 0
	}
	unset := -1
	for i, code := range rows {
		switch {
		case code == nil:
			if unset < 0 {
				unset = i
			}
		case sameUnit(*code, *stated):
			return i
		}
	}
	return unset
}

// sameUnit reports whether two codes price in the same unit of one currency:
// GBX and GBp do, GBP and GBp do not.
func sameUnit(a, b string) bool {
	if a == b {
		return true
	}
	x, xFactor, xOK := fx.Normalize(a)
	y, yFactor, yOK := fx.Normalize(b)
	return xOK && yOK && x == y && xFactor == yFactor
}

// statedCurrency is a trade's currency as a holding stores it: nil for none.
func statedCurrency(code string) *string {
	if code == "" {
		return nil
	}
	return &code
}

// applySell reduces the holding and returns it as it was, the shares left and
// the sale's realized P&L, (sell price - average cost) x shares, which Record
// stores on the sell transaction (transactions.realized_pnl). The row's buy
// price is the weighted average cost (applyBuy keeps it so).
func (r LedgerTradeRecorder) applySell(ctx context.Context, q *stocksdb.Queries, t LedgerTrade, userID, portfolioID uuid.UUID) (stock stocksdb.Stock, shares, realized float64, err error) {
	var held *stocksdb.Stock
	if t.StockID != nil {
		var rows []stocksdb.Stock
		rows, err = q.StockInListByID(ctx, stocksdb.StockInListByIDParams{UserID: userID, PortfolioListID: portfolioID, ID: *t.StockID})
		if len(rows) > 0 {
			held = &rows[0]
		}
	} else {
		held, err = tradeHolding(ctx, q, t, userID, portfolioID)
	}
	if err != nil {
		return stock, 0, 0, err
	}
	if held == nil {
		return stock, 0, 0, &LedgerTradeError{Kind: "holdingNotFound", Symbol: t.Symbol}
	}
	stock = *held
	if !(t.Quantity <= stock.Shares+ledgerEpsilon) {
		return stock, 0, 0, &LedgerTradeError{Kind: "insufficientShares", Symbol: t.Symbol}
	}
	realized = (t.Price - stock.BuyPrice) * t.Quantity
	if stock.Shares-t.Quantity <= ledgerEpsilon {
		return stock, 0, realized, q.DeleteStock(ctx, stock.ID)
	}
	shares = stock.Shares - t.Quantity
	now := r.now()
	return stock, shares, realized, q.SetStockShares(ctx, stocksdb.SetStockSharesParams{ID: stock.ID, Shares: shares, UpdatedAt: &now})
}

// applyBuy merges into the row the trade fits the way the repository's create
// does: shares add, cost basis becomes the weighted average, the earliest buy
// date is kept, and a row with no currency gains the trade's. It returns the
// stored row.
func (r LedgerTradeRecorder) applyBuy(ctx context.Context, q *stocksdb.Queries, t LedgerTrade, userID, portfolioID uuid.UUID, sourceProvider *string) (stocksdb.Stock, error) {
	held, err := tradeHolding(ctx, q, t, userID, portfolioID)
	if err != nil {
		return stocksdb.Stock{}, err
	}
	now := r.now()
	if held == nil {
		return q.InsertManualStock(ctx, stocksdb.InsertManualStockParams{
			ID: uuid.New(), UserID: userID, PortfolioListID: portfolioID, Symbol: t.Symbol,
			Shares: t.Quantity, BuyPrice: t.Price, BuyDate: t.TradeDate.UTC(),
			Category: stocksdb.AssetCategoryStock, SourceProvider: sourceProvider,
			Currency: statedCurrency(t.Currency), Now: now,
		})
	}
	e := *held
	total := e.Shares + t.Quantity
	e.BuyPrice = (e.Shares*e.BuyPrice + t.Quantity*t.Price) / total
	e.Shares = total
	if t.TradeDate.Before(e.BuyDate) {
		e.BuyDate = t.TradeDate
	}
	if e.Currency == nil {
		e.Currency = statedCurrency(t.Currency)
	}
	return q.UpdateManualStock(ctx, updateManualParams(e, now))
}
