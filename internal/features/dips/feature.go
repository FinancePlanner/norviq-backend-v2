// Package dips lists how far each held or watched stock is below its own
// averages, its high and earlier closes. It reads stored data only and calls
// no market data provider.
package dips

import (
	"context"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/features/cadence"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/store/dipsdb"
	"norviq-api/internal/store/marketdatadb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

const (
	scopeHoldings  = "holdings"
	scopeWatchlist = "watchlist"

	currencyUSD = "USD"
)

// Feature mounts GET /v1/dips, open to every plan.
type Feature struct {
	// Now defaults to time.Now (tests).
	Now func() time.Time
}

// Name implements server.Feature.
func (Feature) Name() string { return "dips" }

type handlers struct {
	q *dipsdb.Queries
	// cadence has the symbol lists and the zones.
	cadence     *cadencedb.Queries
	showCadence func(userID uuid.UUID) bool
	now         func() time.Time
}

// Register implements server.Feature.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	visible, err := cadence.VisibleTo()
	if err != nil {
		return err
	}
	h := &handlers{q: dipsdb.New(d.DB), cadence: cadencedb.New(d.DB), showCadence: visible, now: f.Now}
	if h.now == nil {
		h.now = time.Now
	}
	g := r.V1.Group("/dips",
		d.Limiter.Limit(100, 60*time.Second, "ratelimit:dips"),
		d.Auth.Scoped(), auth.Guard(),
		// After auth the limiter keys per user (market does the same).
		d.Limiter.Limit(120, 60*time.Second, "ratelimit:dips"),
	)
	g.GET("", h.list)
	return nil
}

func (h *handlers) list(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	scope := scopeHoldings
	if _, ok := c.QueryParams()["scope"]; ok {
		scope = c.QueryParam("scope")
	}
	var symbols []string
	switch scope {
	case scopeHoldings:
		if err := auth.CheckScope(c, auth.ScopePortfolioRead); err != nil {
			return err
		}
		symbols, err = h.cadence.UserHoldingSymbols(ctx, s.UserID)
	case scopeWatchlist:
		if err := auth.CheckScope(c, auth.ScopeWatchlistRead); err != nil {
			return err
		}
		symbols, err = h.cadence.UserWatchlistSymbols(ctx, s.UserID)
	default:
		return httpx.BadRequest("`scope` must be holdings or watchlist.")
	}
	if err != nil {
		return err
	}
	out := ListDTO{Items: []ItemDTO{}}
	if len(symbols) == 0 {
		return httpx.OK(c, out)
	}
	today := h.now()
	stored, err := h.load(ctx, s.UserID, scope, symbols, today)
	if err != nil {
		return err
	}
	for _, symbol := range symbols {
		item := stored.item(symbol, today)
		// Days are YYYY-MM-DD, so they order as text.
		if item.Status == string(marketdata.DipReady) && (out.AsOf == nil || *item.AsOf > *out.AsOf) {
			out.AsOf = item.AsOf
		}
		out.Items = append(out.Items, item)
	}
	return httpx.OK(c, out)
}

// storedData is what is stored about the listed symbols, each map by symbol.
type storedData struct {
	bars     map[string][]marketdatadb.MarketPriceBarClosesRow
	anchors  map[string]*marketdatadb.MarketHistoryAnchorRow
	sources  map[string]dipsdb.BarSourcesForSymbolsRow
	profiles map[string]dipsdb.ProfilesForSymbolsRow
	stockIDs map[string]uuid.UUID
	zones    map[string]string
}

// load reads everything the items need, with one query per kind of data.
func (h *handlers) load(ctx context.Context, userID uuid.UUID, scope string, symbols []string, today time.Time) (storedData, error) {
	out := storedData{
		bars:     map[string][]marketdatadb.MarketPriceBarClosesRow{},
		anchors:  map[string]*marketdatadb.MarketHistoryAnchorRow{},
		sources:  map[string]dipsdb.BarSourcesForSymbolsRow{},
		profiles: map[string]dipsdb.ProfilesForSymbolsRow{},
		stockIDs: map[string]uuid.UUID{},
	}
	to := marketdata.StartOfDay(today)
	from := to.AddDate(0, 0, -marketdata.DipLookbackDays)
	// Anchors before closes: a day the nightly job adds between the two reads is
	// then after the anchor and ignored, instead of leaving the symbol without
	// the anchor's bar and so waiting.
	anchors, err := h.q.AnchorsForSymbols(ctx, symbols)
	if err != nil {
		return out, err
	}
	for _, r := range anchors {
		out.anchors[r.InstrumentKey] = &marketdatadb.MarketHistoryAnchorRow{AnchorDate: r.AnchorDate, AnchorClose: r.AnchorClose}
	}
	closes, err := h.q.ClosesForSymbols(ctx, dipsdb.ClosesForSymbolsParams{Symbols: symbols, FromDate: from, ToDate: to})
	if err != nil {
		return out, err
	}
	for _, r := range closes {
		out.bars[r.InstrumentKey] = append(out.bars[r.InstrumentKey],
			marketdatadb.MarketPriceBarClosesRow{Date: r.Date, AdjustedClose: r.AdjustedClose})
	}
	sources, err := h.q.BarSourcesForSymbols(ctx, dipsdb.BarSourcesForSymbolsParams{Symbols: symbols, FromDate: from, ToDate: to})
	if err != nil {
		return out, err
	}
	for _, r := range sources {
		out.sources[r.InstrumentKey] = r
	}
	profiles, err := h.q.ProfilesForSymbols(ctx, symbols)
	if err != nil {
		return out, err
	}
	for _, r := range profiles {
		out.profiles[r.Symbol] = r
	}
	if scope == scopeHoldings {
		ids, err := h.q.HoldingIDs(ctx, userID)
		if err != nil {
			return out, err
		}
		for _, r := range ids {
			out.stockIDs[r.Symbol] = r.ID
		}
	}
	if h.showCadence(userID) {
		if out.zones, err = cadence.CurrentZones(ctx, h.cadence, userID, symbols); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s storedData) item(symbol string, today time.Time) ItemDTO {
	r := marketdata.ComputeDip(s.bars[symbol], s.anchors[symbol], today)
	item := ItemDTO{
		Symbol:    symbol,
		Status:    string(r.Status),
		Sessions:  r.Sessions,
		Distances: DistancesDTO(r.Distances),
		Trend:     append([]float64{}, r.Trend...),
	}
	if id, ok := s.stockIDs[symbol]; ok {
		v := apijson.FormatUUID(id)
		item.StockID = &v
	}
	if name := s.profiles[symbol].Name; name != "" {
		item.Name = &name
	}
	if zone, ok := s.zones[symbol]; ok {
		item.CadenceZone = &zone
	}
	if r.Status != marketdata.DipWaiting {
		day := marketdata.FormatDateOnly(r.AsOf)
		item.AsOf, item.Close, item.Currency = &day, &r.Close, s.currency(symbol)
	}
	return item
}

// currency is the currency of symbol's stored closes, or nil when unknown. A
// US listing trades in dollars whatever its profile names, which is the
// currency the company reports in. Elsewhere only Yahoo's bars are sure to
// carry their own currency; other providers' can hold a default.
func (s storedData) currency(symbol string) *string {
	if marketdata.IsUSListing(symbol) {
		v := currencyUSD
		return &v
	}
	if b := s.sources[symbol]; b.Provider == marketdata.ProviderYahoo && b.Currency != "" {
		return &b.Currency
	}
	if p := s.profiles[symbol].Currency; p != "" {
		return &p
	}
	return nil
}
