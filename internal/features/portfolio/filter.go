package portfolio

import (
	"context"

	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliocoredb"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// ResolvedFilter is ResolvedPortfolioFilter: which holdings a request
// means.
type ResolvedFilter struct {
	PortfolioID     *uuid.UUID
	PortfolioIDs    []uuid.UUID
	DataOwnerUserID uuid.UUID
	BaseCurrency    string
}

// FilterResolver is PortfolioFilterResolver, shared by the authenticated
// portfolio routes and the public share route.
type FilterResolver struct {
	Access portfolios.Access
}

// Resolve is PortfolioFilterResolver.resolve: no id means every actual,
// unarchived portfolio of the user (creating the default when there is
// none); an id must parse ("Invalid portfolio ID.") and pass the access
// check.
func (f FilterResolver) Resolve(ctx context.Context, db portfoliocoredb.DBTX, requestedID *string, userID uuid.UUID, ownerOnly bool) (ResolvedFilter, error) {
	if requestedID == nil {
		ids, err := portfoliocoredb.New(db).ActualPortfolioListIDs(ctx, userID)
		if err != nil {
			return ResolvedFilter{}, err
		}
		if len(ids) == 0 {
			id, err := portfolios.EnsureDefaultPortfolioListID(ctx, db, userID)
			if err != nil {
				return ResolvedFilter{}, err
			}
			ids = []uuid.UUID{id}
		}
		return ResolvedFilter{PortfolioIDs: ids, DataOwnerUserID: userID, BaseCurrency: "USD"}, nil
	}
	id, ok := portfolios.ParseSwiftUUID(*requestedID)
	if !ok {
		return ResolvedFilter{}, httpx.BadRequest("Invalid portfolio ID.")
	}
	ac, err := f.Access.Require(ctx, db, id, userID, portfolios.RequireOptions{OwnerOnly: ownerOnly})
	if err != nil {
		return ResolvedFilter{}, err
	}
	return ResolvedFilter{
		PortfolioID:     &id,
		PortfolioIDs:    []uuid.UUID{id},
		DataOwnerUserID: ac.Portfolio.UserID,
		BaseCurrency:    ac.Portfolio.BaseCurrency,
	}, nil
}

// Stocks is the filter's stock rows (Stock.query by owner and list ids).
func (r ResolvedFilter) Stocks(ctx context.Context, db portfoliodb.DBTX) ([]portfoliodb.Stock, error) {
	return portfoliodb.New(db).StocksForUserLists(ctx, portfoliodb.StocksForUserListsParams{UserID: r.DataOwnerUserID, ListIds: r.PortfolioIDs})
}

// CashBalance is PortfolioCashResolver.totalCashBalance for the filter.
func (r ResolvedFilter) CashBalance(ctx context.Context, db portfoliocoredb.DBTX) (float64, error) {
	return portfolios.TotalCashBalance(ctx, db, r.DataOwnerUserID, r.PortfolioID)
}

// LoadValuation is PortfolioFilterResolver.loadValuation: the filter's
// holdings priced as /v1/portfolio/summary prices them, in the filter's base
// currency. Converting, a single portfolio's cash converts per currency into
// that base (ConvertCashInto): the currencies it could not convert join
// FxMissing, and what it converted joins Fx (the older fixing); otherwise, and for the all-portfolios filter, the cash is
// CashBalance as before.
func (r ResolvedFilter) LoadValuation(ctx context.Context, db portfoliodb.DBTX, svc ValuationService, rates fx.Rates) (Valuation, error) {
	stocks, err := r.Stocks(ctx, db)
	if err != nil {
		return Valuation{}, err
	}
	now := portfolios.Now()
	if r.PortfolioID == nil || !fx.Converting(rates) {
		cash, err := r.CashBalance(ctx, db)
		if err != nil {
			return Valuation{}, err
		}
		return svc.Value(ctx, stocks, cash, r.BaseCurrency, rates, now)
	}
	byCcy, err := portfolios.CashByCurrency(ctx, db, r.DataOwnerUserID, *r.PortfolioID)
	if err != nil {
		return Valuation{}, err
	}
	cash, book, err := convertCashBook(ctx, rates, byCcy, r.BaseCurrency, now)
	if err != nil {
		return Valuation{}, err
	}
	v, err := svc.Value(ctx, stocks, cash, r.BaseCurrency, rates, now)
	if err != nil {
		return Valuation{}, err
	}
	v.FxMissing = unionMissing(v.FxMissing, book.fxMissing())
	v.Fx = v.Fx.with(book)
	return v, nil
}
