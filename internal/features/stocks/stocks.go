package stocks

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/features/activity"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/jsonx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliodb"
	"norviq-api/internal/store/stocksdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
	"golang.org/x/text/currency"
)

// StockServiceError reasons.
func errStockNotFound() *httpx.Error     { return httpx.NotFound("Stock not found.") }
func errInvalidSymbol() *httpx.Error     { return httpx.BadRequest("Invalid stock symbol.") }
func errValuationNotFound() *httpx.Error { return httpx.NotFound("Stock valuation not found.") }
func errValuationExists() *httpx.Error   { return httpx.Conflict("Stock valuation already exists.") }

// StockRequest is StockPlanShared.StockRequest.
type StockRequest struct {
	Symbol          string  `json:"symbol"`
	Shares          float64 `json:"shares"`
	BuyPrice        float64 `json:"buyPrice"`
	BuyDate         string  `json:"buyDate"`
	Notes           *string `json:"notes"`
	Category        string  `json:"category"`
	PortfolioListID *string `json:"portfolioListId"`
	// Currency is the optional currency the user declares for a manually
	// entered holding. Omitted on update keeps the stored value; null clears it.
	Currency jsonx.OptionalString `json:"currency,omitempty"`
}

// StockResponse is StockPlanShared.StockResponse (and StockListItem, which
// has the same keys).
type StockResponse struct {
	ID              string  `json:"id"`
	Symbol          string  `json:"symbol"`
	Shares          float64 `json:"shares"`
	BuyPrice        float64 `json:"buyPrice"`
	BuyDate         string  `json:"buyDate"`
	Notes           *string `json:"notes,omitempty"`
	Category        string  `json:"category"`
	PortfolioListID *string `json:"portfolioListId,omitempty"`
	CreatedAt       string  `json:"createdAt"`
	// Currency is the raw code stored on the holding, null when unset.
	Currency *string `json:"currency"`
}

type bulkStockRequest struct {
	Stocks []StockRequest `json:"stocks"`
}

type bulkStockResultItem struct {
	Index int            `json:"index"`
	Stock *StockResponse `json:"stock,omitempty"`
	Error *string        `json:"error,omitempty"`
}

type bulkStockResponse struct {
	Created int                   `json:"created"`
	Failed  int                   `json:"failed"`
	Results []bulkStockResultItem `json:"results"`
}

type sellStockRequest struct {
	SharesToSell float64 `json:"sharesToSell"`
	SellPrice    float64 `json:"sellPrice"`
	SellDate     string  `json:"sellDate"`
}

// stockResponse is StockResponse(from: Stock).
func stockResponse(s stocksdb.Stock) StockResponse {
	list := apijson.FormatUUID(s.PortfolioListID)
	return StockResponse{
		ID:              apijson.FormatUUID(s.ID),
		Symbol:          s.Symbol,
		Shares:          s.Shares,
		BuyPrice:        s.BuyPrice,
		BuyDate:         portfolios.FormatDateOnly(s.BuyDate),
		Notes:           s.Notes,
		Category:        string(s.Category),
		PortfolioListID: &list,
		CreatedAt:       portfolios.FormatISODateTime(s.CreatedAt),
		Currency:        s.Currency,
	}
}

// errInvalidCurrency is the 400 for a currency the valuation cannot read.
func errInvalidCurrency() *httpx.Error { return httpx.BadRequest("Invalid currency code.") }

// validateCurrency accepts a canonical uppercase ISO 4217 code (not XXX or
// XTS, which are not currencies) or one of the minor-unit spellings the
// valuation reads (GBX, GBp, ZAc, ILA), stored raw. Nothing is trimmed or
// case-folded, and the code need not be an ECB-published one.
func validateCurrency(c jsonx.OptionalString) error {
	if !c.Set || c.Value == nil {
		return nil
	}
	if !isHoldingCurrency(*c.Value) {
		return errInvalidCurrency()
	}
	return nil
}

// isHoldingCurrency reports whether a holding may store code: an ISO 4217 code
// as written, or a minor unit quotes come in.
func isHoldingCurrency(code string) bool {
	switch code {
	case "GBX", "GBp", "ZAc", "ILA":
		return true
	case "XXX", "XTS":
		return false
	}
	u, err := currency.ParseISO(code)
	return err == nil && u.String() == code
}

// mergedCurrency is the currency of one row made from two: the first that is
// set, held before incoming. Two different stored codes are a 400, since their
// costs cannot be averaged; that includes GBP and GBp, whose costs are in
// different units.
func mergedCurrency(held, incoming *string) (*string, error) {
	merged, ok := portfolio.MergeCurrency(held, incoming)
	if !ok {
		return nil, errInvalidCurrency()
	}
	return merged, nil
}

// validateSymbol is StockServiceImpl.validateSymbol.
func validateSymbol(raw string) (string, error) {
	n := trim(raw)
	if n == "" {
		return "", errInvalidSymbol()
	}
	return swiftUpper(n), nil
}

// requireStockID is requireUUIDParameter(name: "stockId").
func requireStockID(c *echo.Context) (uuid.UUID, error) {
	id, ok := portfolios.ParseSwiftUUID(pathParam(c, "stockId"))
	if !ok {
		return uuid.Nil, httpx.BadRequest("Invalid stock ID")
	}
	return id, nil
}

// requireSymbolParam is requireStringParameter(name: "symbol").
func requireSymbolParam(c *echo.Context) (string, error) {
	s := trim(pathParam(c, "symbol"))
	if s == "" {
		return "", httpx.BadRequest("Invalid stock symbol")
	}
	return s, nil
}

func (h *handlers) findStock(ctx context.Context, db stocksdb.DBTX, id, userID uuid.UUID) (*stocksdb.Stock, error) {
	rows, err := stocksdb.New(db).GetUserStock(ctx, stocksdb.GetUserStockParams{ID: id, UserID: userID})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (h *handlers) findStockBySymbol(ctx context.Context, symbol string, userID uuid.UUID) (*stocksdb.Stock, error) {
	rows, err := stocksdb.New(h.db).StockBySymbol(ctx, stocksdb.StockBySymbolParams{UserID: userID, Symbol: normalizeSymbol(symbol)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (h *handlers) countStocks(ctx context.Context, userID uuid.UUID) (int, error) {
	n, err := stocksdb.New(h.db).CountUserStocks(ctx, userID)
	return int(n), err
}

// syncHoldings is `try? syncResourceCount(.holdings, count: <user's stocks>)`
// (the count itself was a `try`).
func (h *handlers) syncHoldings(ctx context.Context, userID uuid.UUID) error {
	n, err := h.countStocks(ctx, userID)
	if err != nil {
		return err
	}
	if err := h.ent.SyncResourceCount(ctx, entitlements.FeatureHoldings, userID, n); err != nil {
		h.logger.Warn("holdings count sync failed", "user", userID.String(), "error", err)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// ---- GET /v1/stocks -------------------------------------------------------------

func (h *handlers) listStocks(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	// req.query.decode(StocksListQuery.self): a malformed limit throws.
	limitRaw, err := queryDecodeInt(c, "limit")
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	listID, err := portfolios.ResolvePortfolioListID(ctx, h.db, queryDecodeString(c, "portfolioListId"), s.UserID, true)
	if err != nil {
		return err
	}
	cursor := ParseStockListCursor(queryDecodeString(c, "cursor"))
	limit := 50
	if limitRaw != nil {
		limit = *limitRaw
	}
	limit = max(1, min(limit, 200))

	params := stocksdb.ListStocksParams{UserID: s.UserID, PortfolioListID: listID, RowLimit: int32(limit + 1)}
	if cursor != nil {
		params.CursorAt = &cursor.CreatedAt
		params.CursorID = cursor.ID
	}
	rows, err := stocksdb.New(h.db).ListStocks(ctx, params)
	if err != nil {
		return err
	}
	page := rows
	if len(page) > limit {
		page = page[:limit]
	}
	items := make([]StockResponse, 0, len(page))
	for i := range page {
		items = append(items, stockResponse(page[i]))
	}
	// Vapor only handed the cursor out below the 200 cap, so a full 200-row
	// page hid the next one; v2 sends it whenever more rows exist.
	if len(rows) > limit && len(page) > 0 {
		last := page[len(page)-1]
		c.Response().Header().Set("X-Next-Cursor", EncodeStockListCursor(last.CreatedAt, last.ID))
	}
	return httpx.OK(c, items)
}

// ---- POST /v1/stocks ------------------------------------------------------------

func (h *handlers) createStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var p StockRequest
	if err := decodeBody(c, stockRequestSpec, &p); err != nil {
		return err
	}
	created, err := h.create(c.Request().Context(), p, s.UserID)
	if err != nil {
		return err
	}
	// Vapor also bumped an in-process businessMetrics counter (stocks
	// created); v2 has no business metrics registry.
	return httpx.Created(c, created)
}

// create is StockServiceImpl.create.
func (h *handlers) create(ctx context.Context, p StockRequest, userID uuid.UUID) (StockResponse, error) {
	symbol, err := validateSymbol(p.Symbol)
	if err != nil {
		return StockResponse{}, err
	}
	if err := validateCurrency(p.Currency); err != nil {
		return StockResponse{}, err
	}
	listID, err := portfolios.ResolvePortfolioListID(ctx, h.db, p.PortfolioListID, userID, true)
	if err != nil {
		return StockResponse{}, err
	}
	if err := portfolios.EnsureNotFollowed(ctx, h.db, *listID); err != nil {
		return StockResponse{}, err
	}
	existing, err := stocksdb.New(h.db).StockInList(ctx, stocksdb.StockInListParams{UserID: userID, PortfolioListID: *listID, Symbol: symbol})
	if err != nil {
		return StockResponse{}, err
	}
	if len(existing) == 0 {
		n, err := h.countStocks(ctx, userID)
		if err != nil {
			return StockResponse{}, err
		}
		if err := h.ent.EnforceResourceLimit(ctx, entitlements.FeatureHoldings, userID, n, 1); err != nil {
			return StockResponse{}, err
		}
	}
	stock, err := h.repoCreate(ctx, p, userID)
	if err != nil {
		return StockResponse{}, err
	}
	if err := h.syncHoldings(ctx, userID); err != nil {
		return StockResponse{}, err
	}
	h.recordActivity(ctx, h.db, activity.Record{
		UserID: userID, Type: activity.TypeStockAdded, Title: stock.Symbol, Subtitle: "Added to portfolio",
		Amount: ptr(stock.Shares * stock.BuyPrice), IsGrowth: true, Symbol: "plus.circle.fill",
	})
	h.reconcileBadges(ctx, userID)
	if stock.Category != stocksdb.AssetCategoryCrypto {
		h.latchHolding(ctx, userID)
	}
	return stockResponse(stock), nil
}

// resolveRequestedList is resolveRequestedPortfolioListId.
func (h *handlers) resolveRequestedList(ctx context.Context, raw *string, userID uuid.UUID) (uuid.UUID, error) {
	id, err := portfolios.ResolvePortfolioListID(ctx, h.db, raw, userID, true)
	if err != nil {
		return uuid.Nil, err
	}
	return *id, nil
}

// editList is the list an update leaves a holding in: the sent one, or, with
// none (missing, null or blank), the one it is in. Unlike a create, an update
// never falls back to the default list: that would move the holding.
func (h *handlers) editList(ctx context.Context, raw *string, holding stocksdb.Stock, userID uuid.UUID) (uuid.UUID, error) {
	if raw == nil || portfolios.TrimSwift(*raw) == "" {
		return holding.PortfolioListID, nil
	}
	return h.resolveRequestedList(ctx, raw, userID)
}

// repoCreate is DatabaseStocksRepository.create: a symbol already in the list
// is merged (shares add, weighted average cost, earliest buy date, notes
// only when sent, category always), but only with rows whose currency fits.
// Rows are taken in buy-date order: the first that fits the request's
// currency takes the lot, each other row that fits the running merged
// currency is folded in and deleted, and the rest are left untouched. Rows
// exist but none fits: a 400 before any write.
func (h *handlers) repoCreate(ctx context.Context, p StockRequest, userID uuid.UUID) (stocksdb.Stock, error) {
	buyDate, err := parseBuyDate(p.BuyDate)
	if err != nil {
		return stocksdb.Stock{}, err
	}
	symbol := normalizeSymbol(p.Symbol)
	listID, err := h.resolveRequestedList(ctx, p.PortfolioListID, userID)
	if err != nil {
		return stocksdb.Stock{}, err
	}
	var saved stocksdb.Stock
	err = pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		q := stocksdb.New(tx)
		existing, err := q.StocksInList(ctx, stocksdb.StocksInListParams{UserID: userID, PortfolioListID: listID, Symbol: symbol})
		if err != nil {
			return err
		}
		now := portfolios.Now()
		if len(existing) == 0 {
			saved, err = q.InsertManualStock(ctx, stocksdb.InsertManualStockParams{
				ID: uuid.New(), UserID: userID, PortfolioListID: listID, Symbol: symbol,
				Shares: p.Shares, BuyPrice: p.BuyPrice, BuyDate: buyDate, Notes: p.Notes,
				Category: stocksdb.AssetCategory(p.Category), Currency: p.Currency.Value, Now: now,
			})
			return err
		}
		sort.SliceStable(existing, func(i, j int) bool { return existing[i].BuyDate.Before(existing[j].BuyDate) })
		currencies := make([]*string, len(existing))
		for i := range existing {
			currencies[i] = existing[i].Currency
		}
		target := portfolio.FirstFit(currencies, p.Currency.Value)
		if target < 0 {
			return errInvalidCurrency()
		}
		primary := existing[target]
		merged, _ := portfolio.MergeCurrency(primary.Currency, p.Currency.Value)
		shares, cost := primary.Shares, primary.Shares*primary.BuyPrice
		var folded []uuid.UUID
		for i := range existing {
			if i == target {
				continue
			}
			c, ok := portfolio.MergeCurrency(merged, existing[i].Currency)
			if !ok {
				continue
			}
			merged = c
			shares += existing[i].Shares
			cost += existing[i].Shares * existing[i].BuyPrice
			if existing[i].BuyDate.Before(primary.BuyDate) {
				primary.BuyDate = existing[i].BuyDate
			}
			folded = append(folded, existing[i].ID)
		}
		newShares := shares + p.Shares
		newCost := cost + p.Shares*p.BuyPrice
		primary.Currency = merged
		primary.Shares = newShares
		primary.BuyPrice = 0
		if newShares != 0 {
			primary.BuyPrice = newCost / newShares
		}
		if buyDate.Before(primary.BuyDate) {
			primary.BuyDate = buyDate
		}
		if p.Notes != nil {
			primary.Notes = p.Notes
		}
		primary.Category = stocksdb.AssetCategory(p.Category)
		saved, err = q.UpdateManualStock(ctx, updateManualParams(primary, now))
		if err != nil {
			return err
		}
		for _, id := range folded {
			if err := q.DeleteStock(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return stocksdb.Stock{}, err
	}
	return saved, nil
}

func updateManualParams(s stocksdb.Stock, now time.Time) stocksdb.UpdateManualStockParams {
	return stocksdb.UpdateManualStockParams{
		ID: s.ID, Symbol: s.Symbol, Shares: s.Shares, BuyPrice: s.BuyPrice, BuyDate: s.BuyDate,
		Notes: s.Notes, Category: s.Category, PortfolioListID: s.PortfolioListID, UpdatedAt: &now,
		Currency: s.Currency,
	}
}

// ---- POST /v1/stocks/bulk -------------------------------------------------------

func (h *handlers) bulkCreateStocks(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var p bulkStockRequest
	if err := decodeBody(c, bulkStockRequestSpec, &p); err != nil {
		return err
	}
	ctx := c.Request().Context()
	userID := s.UserID
	// Every target list is checked before any row is written; a list that
	// does not resolve is left to the per-item create.
	for _, item := range p.Stocks {
		listID, err := portfolios.ResolvePortfolioListID(ctx, h.db, item.PortfolioListID, userID, true)
		if err != nil {
			continue // try? resolvePortfolioListId
		}
		if err := portfolios.EnsureNotFollowed(ctx, h.db, *listID); err != nil {
			return err
		}
	}
	res := bulkStockResponse{Results: make([]bulkStockResultItem, 0, len(p.Stocks))}
	countsTowardHolding := false
	for i, item := range p.Stocks {
		// Vapor skipped the single create's symbol check and holdings limit
		// here; v2 applies both per item.
		stock, err := h.bulkCreateOne(ctx, item, userID)
		if err != nil {
			msg := localizedDescription(err)
			res.Results = append(res.Results, bulkStockResultItem{Index: i, Error: &msg})
			res.Failed++
			continue
		}
		resp := stockResponse(stock)
		res.Results = append(res.Results, bulkStockResultItem{Index: i, Stock: &resp})
		res.Created++
		if stock.Category != stocksdb.AssetCategoryCrypto {
			countsTowardHolding = true
		}
	}
	if res.Created > 0 {
		if err := h.syncHoldings(ctx, userID); err != nil {
			return err
		}
		h.recordActivity(ctx, h.db, activity.Record{
			UserID: userID, Type: activity.TypeStockAdded, Title: fmt.Sprintf("%d Stocks", res.Created),
			Subtitle: "Bulk imported", IsGrowth: true, Symbol: "arrow.down.doc.fill",
		})
		h.reconcileBadges(ctx, userID)
		if countsTowardHolding {
			h.latchHolding(ctx, userID)
		}
	}
	return httpx.OK(c, res)
}

// bulkCreateOne is one bulk item: create's symbol check and holdings limit
// (a symbol already in the target list merges and adds no holding), then the
// repository create.
func (h *handlers) bulkCreateOne(ctx context.Context, item StockRequest, userID uuid.UUID) (stocksdb.Stock, error) {
	symbol, err := validateSymbol(item.Symbol)
	if err != nil {
		return stocksdb.Stock{}, err
	}
	if err := validateCurrency(item.Currency); err != nil {
		return stocksdb.Stock{}, err
	}
	listID, err := h.resolveRequestedList(ctx, item.PortfolioListID, userID)
	if err != nil {
		return stocksdb.Stock{}, err
	}
	existing, err := stocksdb.New(h.db).StockInList(ctx, stocksdb.StockInListParams{UserID: userID, PortfolioListID: listID, Symbol: symbol})
	if err != nil {
		return stocksdb.Stock{}, err
	}
	if len(existing) == 0 {
		n, err := h.countStocks(ctx, userID)
		if err != nil {
			return stocksdb.Stock{}, err
		}
		if err := h.ent.EnforceResourceLimit(ctx, entitlements.FeatureHoldings, userID, n, 1); err != nil {
			return stocksdb.Stock{}, err
		}
	}
	return h.repoCreate(ctx, item, userID)
}

// localizedDescription is `error.localizedDescription` for the errors a
// per-item create throws: Vapor's Abort describes itself as
// "Abort.<code>: <reason>" (the holdings limit's upgrade error uses the same
// shape). Anything else (a database error) is Foundation's generic text,
// which names the Swift error type; v2 cannot reproduce that name, so it
// uses the same shape with a generic type.
func localizedDescription(err error) string {
	var he *httpx.Error
	if errors.As(err, &he) {
		return fmt.Sprintf("Abort.%d: %s", he.Status, he.Reason)
	}
	var ue *entitlements.UpgradeRequiredError
	if errors.As(err, &ue) {
		return fmt.Sprintf("Abort.%d: %s", ue.StatusCode(), ue.Reason())
	}
	return "The operation couldn’t be completed. (PostgresNIO.PSQLError error 1.)"
}

// ---- GET/PUT/DELETE /v1/stocks/id/:stockId ---------------------------------------

func (h *handlers) getStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, err := requireStockID(c)
	if err != nil {
		return err
	}
	stock, err := h.findStock(c.Request().Context(), h.db, id, s.UserID)
	if err != nil {
		return err
	}
	if stock == nil {
		return errStockNotFound()
	}
	return httpx.OK(c, stockResponse(*stock))
}

func (h *handlers) updateStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, err := requireStockID(c)
	if err != nil {
		return err
	}
	var p StockRequest
	if err := decodeBody(c, stockRequestSpec, &p); err != nil {
		return err
	}
	ctx := c.Request().Context()
	userID := s.UserID
	if _, err := validateSymbol(p.Symbol); err != nil {
		return err
	}
	if err := validateCurrency(p.Currency); err != nil {
		return err
	}
	// Both ends of an edit: the list the holding is in and the one it may move to.
	current, err := h.findStock(ctx, h.db, id, userID)
	if err != nil {
		return err
	}
	if current != nil {
		if err := portfolios.EnsureNotFollowed(ctx, h.db, current.PortfolioListID); err != nil {
			return err
		}
		if target, err := h.editList(ctx, p.PortfolioListID, *current, userID); err == nil {
			if err := portfolios.EnsureNotFollowed(ctx, h.db, target); err != nil {
				return err
			}
		}
	}
	stock, err := h.repoUpdate(ctx, id, p, userID)
	if err != nil {
		return err
	}
	if stock == nil {
		return errStockNotFound()
	}
	// A move onto the same symbol in another list merges two rows into one;
	// Vapor never re-synced the holdings count after it.
	if err := h.syncHoldings(ctx, userID); err != nil {
		return err
	}
	amount := costChange(current, p)
	h.recordActivity(ctx, h.db, activity.Record{
		UserID: userID, Type: activity.TypeStockUpdated, Title: stock.Symbol, Subtitle: "Updated holding",
		Amount: amount, IsGrowth: amount != nil && *amount > 0, Symbol: "pencil.circle.fill",
	})
	return httpx.OK(c, stockResponse(*stock))
}

// costChange is an edit's change in cost (shares × buy price), rounded to
// cents, or nil when the cost did not change. It compares the request with
// the row before the edit, so a merge into another row still reports this
// edit's change rather than the merged total.
func costChange(before *stocksdb.Stock, p StockRequest) *float64 {
	if before == nil {
		return nil
	}
	delta := math.Round((p.Shares*p.BuyPrice-before.Shares*before.BuyPrice)*100) / 100
	if delta == 0 {
		return nil
	}
	return &delta
}

// repoUpdate is DatabaseStocksRepository.update: moving onto a row with the
// same symbol in the target list merges into that row and deletes this one.
// An in-place edit (same list, same symbol), or a move or rename that sends a
// currency, merges only into a row whose currency fits; with none this row
// stays its own row.
func (h *handlers) repoUpdate(ctx context.Context, id uuid.UUID, p StockRequest, userID uuid.UUID) (*stocksdb.Stock, error) {
	stock, err := h.findStock(ctx, h.db, id, userID)
	if err != nil || stock == nil {
		return nil, err
	}
	listID, err := h.editList(ctx, p.PortfolioListID, *stock, userID)
	if err != nil {
		return nil, err
	}
	symbol := normalizeSymbol(p.Symbol)
	buyDate, err := parseBuyDate(p.BuyDate)
	if err != nil {
		return nil, err
	}
	var saved stocksdb.Stock
	err = pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		q := stocksdb.New(tx)
		now := portfolios.Now()
		dups, err := q.DuplicateStockInList(ctx, stocksdb.DuplicateStockInListParams{UserID: userID, PortfolioListID: listID, Symbol: symbol, ExcludedID: stock.ID})
		if err != nil {
			return err
		}
		// An edit that neither moves nor renames the holding (stored values
		// compared) is not a merge request, and neither is a move or rename
		// that says which currency the holding is in: with no row that fits,
		// the other same-symbol rows are a pair of another currency, left
		// alone.
		inPlace := listID == stock.PortfolioListID && symbol == stock.Symbol
		sent := p.Currency.Set && p.Currency.Value != nil
		// The row to merge into is the first whose currency fits the one the
		// update carries: the sent code, else the holding's own. A move or
		// rename sent with an explicit null falls back to the holding's own
		// code for this choice only. In place, an explicit null carries none:
		// it fits every row, so on a two-currency pair the merge rules answer
		// with the 400.
		carried := stock.Currency
		if sent || (p.Currency.Set && inPlace) {
			carried = p.Currency.Value
		}
		currencies := make([]*string, len(dups))
		for i := range dups {
			currencies[i] = dups[i].Currency
		}
		fit := portfolio.FirstFit(currencies, carried)
		if len(dups) > 0 && (fit >= 0 || (!inPlace && !sent)) {
			// A move or rename that sends no code and fits no row takes the
			// first, so the rules below answer with the 400.
			d := dups[0]
			if fit >= 0 {
				d = dups[fit]
			}
			// A currency the request sends is the user's correction of this
			// holding's, and d fits it, so it is the merged row's. An explicit
			// null is not a currency and cannot choose between two different
			// stored ones. Otherwise the two rows must agree. Checked before
			// any write.
			merged, err := mergedCurrency(d.Currency, stock.Currency)
			switch {
			case sent:
				d.Currency = p.Currency.Value
			case err != nil:
				return err
			case p.Currency.Set:
				d.Currency = nil
			default:
				d.Currency = merged
			}
			mergedShares := d.Shares + p.Shares
			mergedCost := d.Shares*d.BuyPrice + p.Shares*p.BuyPrice
			d.Shares = mergedShares
			d.BuyPrice = 0
			if mergedShares != 0 {
				d.BuyPrice = mergedCost / mergedShares
			}
			if buyDate.Before(d.BuyDate) {
				d.BuyDate = buyDate
			}
			if p.Notes != nil {
				d.Notes = p.Notes
			}
			d.Category = stocksdb.AssetCategory(p.Category)
			d.PortfolioListID = listID
			if saved, err = q.UpdateManualStock(ctx, updateManualParams(d, now)); err != nil {
				return err
			}
			return q.DeleteStock(ctx, stock.ID)
		}
		edit := *stock
		edit.Symbol = symbol
		edit.Shares = p.Shares
		edit.BuyPrice = p.BuyPrice
		edit.BuyDate = buyDate
		edit.Notes = p.Notes
		edit.Category = stocksdb.AssetCategory(p.Category)
		edit.PortfolioListID = listID
		if p.Currency.Set {
			edit.Currency = p.Currency.Value
		}
		saved, err = q.UpdateManualStock(ctx, updateManualParams(edit, now))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (h *handlers) deleteStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, err := requireStockID(c)
	if err != nil {
		return err
	}
	if err := h.remove(c.Request().Context(), id, s.UserID); err != nil {
		return err
	}
	return httpx.NoContent(c)
}

// remove is StockServiceImpl.delete.
func (h *handlers) remove(ctx context.Context, id, userID uuid.UUID) error {
	current, err := h.findStock(ctx, h.db, id, userID)
	if err != nil {
		return err
	}
	if current == nil {
		return errStockNotFound()
	}
	if err := portfolios.EnsureNotFollowed(ctx, h.db, current.PortfolioListID); err != nil {
		return err
	}
	if err := stocksdb.New(h.db).DeleteStock(ctx, current.ID); err != nil {
		return err
	}
	return h.syncHoldings(ctx, userID)
}

// ---- POST /v1/stocks/id/:stockId/sell -------------------------------------------

func (h *handlers) sellStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	id, err := requireStockID(c)
	if err != nil {
		return err
	}
	var p sellStockRequest
	if err := decodeBody(c, sellStockRequestSpec, &p); err != nil {
		return err
	}
	out, err := h.sell(c.Request().Context(), id, p, s.UserID)
	if err != nil {
		return err
	}
	return httpx.OK(c, out)
}

// sell is StockServiceImpl.sell.
func (h *handlers) sell(ctx context.Context, id uuid.UUID, p sellStockRequest, userID uuid.UUID) (StockResponse, error) {
	stock, err := h.findStock(ctx, h.db, id, userID)
	if err != nil {
		return StockResponse{}, err
	}
	if stock == nil {
		return StockResponse{}, errStockNotFound()
	}
	if err := portfolios.EnsureNotFollowed(ctx, h.db, stock.PortfolioListID); err != nil {
		return StockResponse{}, err
	}
	tradeDate, err := parseRequiredDate(p.SellDate, "sellDate")
	if err != nil {
		return StockResponse{}, err
	}
	if !(p.SharesToSell > 0) {
		return StockResponse{}, httpx.BadRequest("Shares to sell must be greater than 0.")
	}
	if !(p.SellPrice > 0) {
		return StockResponse{}, httpx.BadRequest("Sell price must be greater than 0.")
	}
	if !(p.SharesToSell <= stock.Shares) {
		return StockResponse{}, httpx.BadRequest("Cannot sell more shares than owned.")
	}
	proceeds := p.SharesToSell * p.SellPrice
	// Record books the proceeds in the sale currency's cash row.
	saleCurrency, err := saleCurrencyOf(ctx, h.db, stock)
	if err != nil {
		return StockResponse{}, err
	}

	// Resolved before the transaction opens: a failure here must not abort
	// the sale, and a failed statement inside the transaction would.
	var instrumentID *uuid.UUID
	if inst, err := ResolveImportInstrument(ctx, h.db, h.search(), stock.Symbol); err != nil {
		h.logger.Error("stock.sell instrument_unresolved", "symbol", stock.Symbol, "user_id", apijson.FormatUUID(userID), "error", err)
	} else {
		instrumentID = &inst.ID
	}

	err = pgx.BeginFunc(ctx, h.db, func(tx pgx.Tx) error {
		results, err := LedgerTradeRecorder{}.Record(ctx, tx, []LedgerTrade{{
			Symbol: stock.Symbol, Side: LedgerSell, Quantity: p.SharesToSell, Price: p.SellPrice,
			TradeDate: tradeDate, InstrumentID: instrumentID, ExternalID: NewManualExternalID(), StockID: &id,
			Currency: saleCurrency,
		}}, userID, stock.PortfolioListID, nil, portfolios.AccountForManualEdit)
		if err != nil {
			return err
		}
		stock.Shares = 0
		if len(results) > 0 {
			stock.Shares = results[0].RemainingShares
		}
		h.recordActivity(ctx, tx, activity.Record{
			UserID: userID, Type: activity.TypeStockUpdated, Title: stock.Symbol,
			Subtitle: "Sold " + swiftDouble(p.SharesToSell) + " shares",
			Amount:   ptr(proceeds), IsGrowth: true, Symbol: "minus.circle.fill",
		})
		return nil
	})
	if err != nil {
		return StockResponse{}, ledgerHTTPError(err)
	}
	return stockResponse(*stock), nil
}

// saleCurrencyOf is the currency a sale of the holding is in, by the rule the
// valuation prices it with (portfolio.HoldingCurrency): its stored currency,
// else its latest cached quote's, else the currency of the portfolio's manual
// account. The quote is read from the quote cache only, never the provider.
// The winning code is kept as written, so a minor unit (GBp, GBX) reaches the
// ledger, which scales the proceeds into the major unit's cash row.
func saleCurrencyOf(ctx context.Context, db stocksdb.DBTX, stock *stocksdb.Stock) (string, error) {
	if stock.Currency != nil {
		if _, _, ok := fx.Normalize(*stock.Currency); ok {
			return strings.TrimSpace(*stock.Currency), nil
		}
	}
	quoted, err := cachedQuoteCurrency(ctx, db, stock.Symbol)
	if err != nil {
		return "", err
	}
	base, err := portfolios.ManualAccountCurrency(ctx, db, stock.PortfolioListID)
	if err != nil {
		return "", err
	}
	currency, _ := portfolio.HoldingCurrency(stock.Currency, quoted, base)
	if iso, _, ok := fx.Normalize(quoted); ok && iso == currency {
		return quoted, nil
	}
	return currency, nil
}

// cachedQuoteCurrency is the currency of the symbol's latest cached quote, ""
// when it has none with a price.
func cachedQuoteCurrency(ctx context.Context, db stocksdb.DBTX, symbol string) (string, error) {
	rows, err := portfoliodb.New(db).LatestCachedQuotes(ctx, []string{portfolio.NormalizeSymbol(symbol)})
	if err != nil || len(rows) == 0 || !(rows[0].Price > 0) {
		return "", err
	}
	return strings.TrimSpace(rows[0].Currency), nil
}

// emptyNotFound is `Response(status: .notFound)`: a 404 with no body.
func emptyNotFound(c *echo.Context) error { return c.NoContent(http.StatusNotFound) }
