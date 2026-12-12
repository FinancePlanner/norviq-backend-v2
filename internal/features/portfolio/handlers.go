package portfolio

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/entitlements"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/server"
	"norviq-api/internal/store/portfoliocoredb"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
)

type handlers struct {
	d            *server.Deps
	filters      FilterResolver
	valuation    ValuationService
	fx           FxSource // flag-off realized P&L; nil converts 1:1
	entitlements *entitlements.Service
}

// resolveFilter is PortfolioController.resolveFilter: portfolioId wins over
// portfolioListId.
func (h *handlers) resolveFilter(c *echo.Context, userID uuid.UUID) (ResolvedFilter, error) {
	requested := httpx.QueryString(c, "portfolioId")
	if requested == nil {
		requested = httpx.QueryString(c, "portfolioListId")
	}
	return h.filters.Resolve(c.Request().Context(), h.d.DB, requested, userID, false)
}

// loadValuation is the filter's live valuation. While FX valuation is enabled
// the all-portfolios filter reads the cross-portfolio run, in the display
// currency, and takes that currency as its base (so realized P&L converts into
// it too); cross reports that it did. Otherwise it is the filter's own
// valuation, as before.
func (h *handlers) loadValuation(c *echo.Context, filter *ResolvedFilter, rates fx.Rates) (v Valuation, cross bool, err error) {
	ctx := c.Request().Context()
	if filter.PortfolioID == nil && FxValuationEnabled() {
		cv, err := h.valuation.ValueAcross(ctx, h.d.DB, filter.DataOwnerUserID, c.Request().Header.Get("Accept-Language"), rates, portfolios.Now())
		if err != nil {
			return Valuation{}, false, err
		}
		filter.BaseCurrency = cv.BaseCurrency
		return cv.Valuation, true, nil
	}
	v, err = filter.LoadValuation(ctx, h.d.DB, h.valuation, rates)
	return v, false, err
}

// MARK: - DTOs (StockPlanShared.PortfolioDTOs)

type allocationItem struct {
	Symbol string `json:"symbol"`
	// Value is in Currency, the instrument currency (CASH: the base).
	Value    float64 `json:"value"`
	Currency string  `json:"currency"`
	// ValueInBase is Value in BaseCurrency; null when no rate exists.
	ValueInBase  *float64 `json:"valueInBase"`
	BaseCurrency string   `json:"baseCurrency"`
}

type summaryResponse struct {
	BaseCurrency         string           `json:"baseCurrency"`
	TotalValue           float64          `json:"totalValue"`
	TotalCost            float64          `json:"totalCost"`
	UnrealizedPnl        float64          `json:"unrealizedPnl"`
	RealizedPnl          float64          `json:"realizedPnl"`
	CashBalance          float64          `json:"cashBalance"`
	Allocation           []allocationItem `json:"allocation"`
	DayChange            *float64         `json:"dayChange,omitempty"`
	DayChangePercent     *float64         `json:"dayChangePercent,omitempty"`
	UnrealizedPnlPercent *float64         `json:"unrealizedPnlPercent,omitempty"`
	AsOf                 *string          `json:"asOf,omitempty"`
	Fx                   Provenance       `json:"fx"`
	FxMissing            []string         `json:"fxMissing,omitempty"`
	// Unpriced is the holdings left out for want of a quote or stored close
	// (FX valuation enabled only); omitted when empty.
	Unpriced []string `json:"unpriced,omitempty"`
}

type dividendProjectedItem struct {
	Symbol         string  `json:"symbol"`
	ExDividendDate string  `json:"exDividendDate"`
	PaymentDate    string  `json:"paymentDate"`
	AmountPerShare float64 `json:"amountPerShare"`
	ProjectedTotal float64 `json:"projectedTotal"`
}

type dividendMonthlyBreakdown struct {
	Month  string  `json:"month"`
	Amount float64 `json:"amount"`
}

type dividendsResponse struct {
	AnnualProjectedIncome float64                    `json:"annualProjectedIncome"`
	UpcomingDividends     []dividendProjectedItem    `json:"upcomingDividends"`
	MonthlyBreakdown      []dividendMonthlyBreakdown `json:"monthlyBreakdown"`
}

type sectorHolding struct {
	Symbol        string  `json:"symbol"`
	Value         float64 `json:"value"`
	WeightPercent float64 `json:"weightPercent"`
}

type sectorItem struct {
	Sector                 string          `json:"sector"`
	Value                  float64         `json:"value"`
	WeightPercent          float64         `json:"weightPercent"`
	BenchmarkWeightPercent *float64        `json:"benchmarkWeightPercent,omitempty"`
	OverweightPercent      *float64        `json:"overweightPercent,omitempty"`
	Holdings               []sectorHolding `json:"holdings"`
}

type sectorExposureResponse struct {
	BaseCurrency  string       `json:"baseCurrency"`
	TotalValue    float64      `json:"totalValue"`
	InvestedValue float64      `json:"investedValue"`
	CashBalance   float64      `json:"cashBalance"`
	BenchmarkName string       `json:"benchmarkName"`
	BenchmarkAsOf string       `json:"benchmarkAsOf"`
	Sectors       []sectorItem `json:"sectors"`
	// FxMissing and Unpriced are the holdings left out, as on summaryResponse
	// (FX valuation enabled only); each omitted when empty.
	FxMissing []string `json:"fxMissing,omitempty"`
	Unpriced  []string `json:"unpriced,omitempty"`
}

type lotResponse struct {
	ID                string   `json:"id"`
	AccountID         string   `json:"accountId"`
	InstrumentID      string   `json:"instrumentId"`
	OpenDate          string   `json:"openDate"`
	CloseDate         *string  `json:"closeDate,omitempty"`
	OpenQuantity      float64  `json:"openQuantity"`
	RemainingQuantity float64  `json:"remainingQuantity"`
	OpenPrice         float64  `json:"openPrice"`
	Currency          string   `json:"currency"`
	RealizedPnl       *float64 `json:"realizedPnl,omitempty"`
	Status            string   `json:"status"`
}

type pnlBySymbol struct {
	Symbol string `json:"symbol"`
	// Currency is the instrument currency; unrealizedPnl, buyPrice, costBasis,
	// currentPrice and marketValue are in it. realizedPnl is in BaseCurrency.
	Currency             string   `json:"currency"`
	BaseCurrency         string   `json:"baseCurrency"`
	RealizedPnl          float64  `json:"realizedPnl"`
	UnrealizedPnlInBase  *float64 `json:"unrealizedPnlInBase"`
	ValueInBase          *float64 `json:"valueInBase"`
	UnrealizedPnl        float64  `json:"unrealizedPnl"`
	Shares               *float64 `json:"shares,omitempty"`
	BuyPrice             *float64 `json:"buyPrice,omitempty"`
	CostBasis            *float64 `json:"costBasis,omitempty"`
	CurrentPrice         *float64 `json:"currentPrice,omitempty"`
	MarketValue          *float64 `json:"marketValue,omitempty"`
	UnrealizedPnlPercent *float64 `json:"unrealizedPnlPercent,omitempty"`
	DayChange            *float64 `json:"dayChange,omitempty"`
	DayChangePercent     *float64 `json:"dayChangePercent,omitempty"`
	WeightPercent        *float64 `json:"weightPercent,omitempty"`
}

type pnlResponse struct {
	BaseCurrency string        `json:"baseCurrency"`
	Items        []pnlBySymbol `json:"items"`
}

type portfolioListResponse struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	IsDefault bool    `json:"isDefault"`
	CreatedAt *string `json:"createdAt,omitempty"`
	UpdatedAt *string `json:"updatedAt,omitempty"`
}

func ptr[T any](v T) *T { return &v }

// MARK: - dividends

func (h *handlers) dividends(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	filter, err := h.resolveFilter(c, s.UserID)
	if err != nil {
		return err
	}
	stocks, err := filter.Stocks(ctx, h.d.DB)
	if err != nil {
		return err
	}
	upcoming := []dividendProjectedItem{}
	annual := 0.0
	for iSt := range stocks {
		st := &stocks[iSt]
		qty := st.Shares
		if qty <= 0 {
			continue
		}
		// Vapor's placeholder: a flat 5% yield on cost, with fixed dates.
		projected := float64(float64(st.BuyPrice*0.05) * qty)
		if projected > 0 {
			annual += projected
			upcoming = append(upcoming, dividendProjectedItem{
				Symbol:         st.Symbol,
				ExDividendDate: "2026-07-01",
				PaymentDate:    "2026-07-15",
				AmountPerShare: projected / qty,
				ProjectedTotal: projected,
			})
		}
	}
	q := annual / 4
	return httpx.OK(c, dividendsResponse{
		AnnualProjectedIncome: annual,
		UpcomingDividends:     upcoming,
		MonthlyBreakdown: []dividendMonthlyBreakdown{
			{Month: "2026-07", Amount: q},
			{Month: "2026-10", Amount: q},
			{Month: "2027-01", Amount: q},
			{Month: "2027-04", Amount: q},
		},
	})
}

// MARK: - sector exposure

func (h *handlers) sectorExposure(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	filter, err := h.resolveFilter(c, s.UserID)
	if err != nil {
		return err
	}
	// Vapor valued each stock row at cost (shares × buy price) and did not
	// merge rows of the same symbol. v2 uses the portfolio valuation the
	// summary uses: one position per symbol at its live price (unpriced: at
	// cost while FX valuation is off; at the stored close, else left out,
	// while it is on), in the base currency.
	rates := RatesFor(h.d.DB)
	v, cross, err := h.loadValuation(c, &filter, rates)
	if err != nil {
		return err
	}
	cash := v.CashBalance
	symbols := make([]string, 0, len(v.Holdings))
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		symbols = append(symbols, hd.Symbol)
	}
	notesBySymbol := map[string][]portfoliodb.ResearchNote{}
	if len(symbols) > 0 {
		notes, err := portfoliodb.New(h.d.DB).ResearchNotesForSymbols(ctx, portfoliodb.ResearchNotesForSymbolsParams{UserID: filter.DataOwnerUserID, Symbols: symbols})
		if err != nil {
			return err
		}
		for iN := range notes {
			n := &notes[iN]
			k := NormalizeSymbol(n.Symbol)
			notesBySymbol[k] = append(notesBySymbol[k], *n)
		}
	}

	// Swift kept these in dictionaries, so sectors of equal value came out
	// in arbitrary order; v2 breaks ties by first appearance.
	sectorValues := map[string]float64{}
	var sectorOrder []string
	holdingsBySector := map[string][]sectorHolding{}
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		if hd.MarketValueInBase == nil {
			continue // no rate: left out, as the totals leave it out
		}
		value := *hd.MarketValueInBase
		sector := inferSector(hd.Symbol, notesBySymbol[hd.Symbol])
		if _, ok := sectorValues[sector]; !ok {
			sectorOrder = append(sectorOrder, sector)
		}
		sectorValues[sector] += value
		holdingsBySector[sector] = append(holdingsBySector[sector], sectorHolding{Symbol: hd.Symbol, Value: round2(value)})
	}
	invested := 0.0
	for _, sector := range sectorOrder {
		invested += sectorValues[sector]
	}
	total := invested + math.Max(0, cash)
	if cross {
		// The run's own amounts, so investedValue + cashBalance = totalValue.
		invested, total = v.HoldingsMarketValue, v.TotalValue
	}

	sectors := make([]sectorItem, 0, len(sectorOrder))
	for _, sector := range sectorOrder {
		sv := sectorValues[sector]
		holdings := make([]sectorHolding, 0, len(holdingsBySector[sector]))
		for _, hd := range holdingsBySector[sector] {
			holdings = append(holdings, sectorHolding{Symbol: hd.Symbol, Value: hd.Value, WeightPercent: percentage(hd.Value, math.Max(sv, 0))})
		}
		sort.SliceStable(holdings, func(i, j int) bool { return holdings[i].Value > holdings[j].Value })
		sectors = append(sectors, sectorItem{
			Sector:        sector,
			Value:         round2(sv),
			WeightPercent: percentage(sv, math.Max(invested, 0)),
			Holdings:      holdings,
		})
	}
	sort.SliceStable(sectors, func(i, j int) bool { return sectors[i].Value > sectors[j].Value })

	return httpx.OK(c, sectorExposureResponse{
		BaseCurrency:  filter.BaseCurrency,
		TotalValue:    round2(total),
		InvestedValue: round2(invested),
		CashBalance:   round2(math.Max(0, cash)),
		BenchmarkName: "S&P 500",
		BenchmarkAsOf: portfolios.FormatDateOnly(portfolios.Now()),
		Sectors:       sectors,
		FxMissing:     v.FxMissing,
		Unpriced:      v.Unpriced,
	})
}

// inferSector is PortfolioController.inferSector: keywords in the user's
// research notes, then a few sector-ETF prefixes.
func inferSector(symbol string, notes []portfoliodb.ResearchNote) string {
	var parts []string
	for iN := range notes {
		n := &notes[iN]
		for _, p := range []*string{n.Title, &n.Thesis, n.Risks, n.Catalysts} {
			if p != nil {
				parts = append(parts, *p)
			}
		}
	}
	blob := strings.ToLower(strings.Join(parts, " "))
	words := strings.FieldsFunc(blob, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	// Vapor matched every keyword as a substring, so "ai" made any note
	// containing "retail", "said" or "maintain" Technology. Short keywords
	// now match whole words only.
	has := func(keywords ...string) bool {
		for _, k := range keywords {
			if len(k) > 2 {
				if strings.Contains(blob, k) {
					return true
				}
				continue
			}
			if slices.Contains(words, k) {
				return true
			}
		}
		return false
	}
	switch {
	case has("bank", "insurance", "financial"):
		return "Financials"
	case has("semiconductor", "software", "cloud", "ai"):
		return "Technology"
	case has("oil", "gas", "energy"):
		return "Energy"
	case has("health", "pharma", "biotech"):
		return "Healthcare"
	case has("retail", "consumer"):
		return "Consumer"
	case has("industrial", "manufacturing"):
		return "Industrials"
	case strings.HasPrefix(symbol, "XLE"):
		return "Energy"
	case strings.HasPrefix(symbol, "XLK"):
		return "Technology"
	case strings.HasPrefix(symbol, "XLF"):
		return "Financials"
	case strings.HasPrefix(symbol, "XLV"):
		return "Healthcare"
	}
	return "Unknown"
}

// MARK: - summary

func (h *handlers) summary(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	filter, err := h.resolveFilter(c, s.UserID)
	if err != nil {
		return err
	}
	rates := RatesFor(h.d.DB)
	v, _, err := h.loadValuation(c, &filter, rates)
	if err != nil {
		return err
	}
	realized, err := filter.realizedPnl(ctx, h.d.DB, rates, h.fx, v.AsOf, h.d.Logger)
	if err != nil {
		return err
	}
	allocation := make([]allocationItem, 0, len(v.Holdings)+1)
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		allocation = append(allocation, allocationItem{
			Symbol: hd.Symbol, Value: round2(hd.MarketValue), Currency: hd.Currency,
			ValueInBase: round2Ptr(hd.MarketValueInBase), BaseCurrency: filter.BaseCurrency,
		})
	}
	if v.CashBalance > 0 {
		cash := round2(v.CashBalance)
		allocation = append(allocation, allocationItem{Symbol: "CASH", Value: cash, Currency: filter.BaseCurrency, ValueInBase: &cash, BaseCurrency: filter.BaseCurrency})
	}
	sort.SliceStable(allocation, func(i, j int) bool { return lessInBase(allocation[i].ValueInBase, allocation[j].ValueInBase) })
	return httpx.OK(c, summaryResponse{
		BaseCurrency:         filter.BaseCurrency,
		TotalValue:           round2(v.TotalValue),
		TotalCost:            round2(v.TotalCost),
		UnrealizedPnl:        round2(v.UnrealizedPnl),
		RealizedPnl:          round2(realized.Total),
		CashBalance:          round2(v.CashBalance),
		Allocation:           allocation,
		DayChange:            ptr(round2(v.DayChange)),
		DayChangePercent:     round2Ptr(v.DayChangePercent),
		UnrealizedPnlPercent: round2Ptr(v.UnrealizedPnlPercent),
		AsOf:                 ptr(portfolios.FormatDateOnly(v.AsOf)),
		Fx:                   mergeProvenance(v.Fx, realized.Fx),
		FxMissing:            unionSorted(v.FxMissing, realized.FxMissing),
		Unpriced:             v.Unpriced,
	})
}

// mergeProvenance combines the valuation's and the realized P&L's rate usage:
// converted if either converted, the oldest fixing date, the first source.
func mergeProvenance(a, b Provenance) Provenance {
	out := a
	if !b.Converted {
		return out
	}
	if !a.Converted {
		return b
	}
	if b.AsOf != nil && (a.AsOf == nil || *b.AsOf < *a.AsOf) {
		out.AsOf = b.AsOf
	}
	return out
}

// lessInBase orders base-currency values descending, unconverted (nil) last.
func lessInBase(a, b *float64) bool {
	if a == nil || b == nil {
		return a != nil && b == nil
	}
	return *a > *b
}

// unionSorted merges currency lists into one sorted, unique list; nil when
// both are empty.
func unionSorted(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, c := range l {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MARK: - performance

func (h *handlers) performance(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	filter, err := h.resolveFilter(c, s.UserID)
	if err != nil {
		return err
	}
	rng := ParsePerformanceRange(httpx.QueryString(c, "range"))
	if filter.PortfolioID == nil && FxValuationEnabled() {
		return h.crossPerformance(c, filter.DataOwnerUserID, rng)
	}
	snapshots, err := portfoliodb.New(h.d.DB).SnapshotsForUserLists(ctx, portfoliodb.SnapshotsForUserListsParams{UserID: filter.DataOwnerUserID, ListIds: filter.PortfolioIDs})
	if err != nil {
		return err
	}
	days := PerformanceDays(snapshots, filter.PortfolioIDs)
	return httpx.OK(c, BuildPerformanceResponse(days, rng, filter.BaseCurrency, portfolios.Now()))
}

// crossPerformance is the all-portfolios series while FX valuation is
// enabled: in the display currency, each day converted at its own rate. The
// whole history is read, as changes need it.
func (h *handlers) crossPerformance(c *echo.Context, userID uuid.UUID, rng PerformanceRange) error {
	ctx := c.Request().Context()
	display, _, err := ResolveDisplayCurrency(ctx, h.d.DB, userID, c.Request().Header.Get("Accept-Language"))
	if err != nil {
		return err
	}
	now := portfolios.Now()
	series, err := CrossSeries(ctx, h.d.DB, userID, display, RatesFor(h.d.DB), time.Time{}, now)
	if err != nil {
		return err
	}
	return httpx.OK(c, BuildCrossPerformanceResponse(series, rng, display, now))
}

// MARK: - lots

// lotAccountIDs is the accounts /v1/lots reads. Vapor ignored the portfolio
// filter and always read every account of the caller; v2 still does when no
// portfolioId (or portfolioListId) is sent, and otherwise reads the named
// portfolio's accounts after the usual access check.
func (h *handlers) lotAccountIDs(c *echo.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	ctx := c.Request().Context()
	q := portfoliocoredb.New(h.d.DB)
	if httpx.QueryString(c, "portfolioId") == nil && httpx.QueryString(c, "portfolioListId") == nil {
		return q.AccountIDsForUser(ctx, userID)
	}
	filter, err := h.resolveFilter(c, userID)
	if err != nil {
		return nil, err
	}
	return q.AccountIDsForUserPortfolio(ctx, portfoliocoredb.AccountIDsForUserPortfolioParams{UserID: filter.DataOwnerUserID, PortfolioID: filter.PortfolioID})
}

func (h *handlers) lots(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	accountIDs, err := h.lotAccountIDs(c, s.UserID)
	if err != nil {
		return err
	}
	out := []lotResponse{}
	if len(accountIDs) == 0 {
		return httpx.OK(c, out)
	}
	q := portfoliodb.New(h.d.DB)
	lots, err := q.LotsForAccounts(ctx, accountIDs)
	if err != nil {
		return err
	}
	// Vapor loaded every instrument; only the lots' ones can be looked up.
	ids := make([]uuid.UUID, 0, len(lots))
	for iL := range lots {
		l := &lots[iL]
		ids = append(ids, l.InstrumentID)
	}
	symbolByID := map[uuid.UUID]string{}
	if len(ids) > 0 {
		rows, err := q.InstrumentSymbols(ctx, ids)
		if err != nil {
			return err
		}
		for _, r := range rows {
			symbolByID[r.ID] = r.Symbol
		}
	}
	for iL := range lots {
		l := &lots[iL]
		instrument, ok := symbolByID[l.InstrumentID]
		if !ok {
			instrument = apijson.FormatUUID(l.InstrumentID)
		}
		var closeDate *string
		if l.CloseDate != nil {
			closeDate = ptr(portfolios.FormatDateOnly(*l.CloseDate))
		}
		out = append(out, lotResponse{
			ID:                apijson.FormatUUID(l.ID),
			AccountID:         apijson.FormatUUID(l.AccountID),
			InstrumentID:      instrument,
			OpenDate:          portfolios.FormatDateOnly(l.OpenDate),
			CloseDate:         closeDate,
			OpenQuantity:      l.OpenQuantity,
			RemainingQuantity: l.RemainingQuantity,
			OpenPrice:         l.OpenPrice,
			Currency:          l.Currency,
			RealizedPnl:       l.RealizedPnl,
			Status:            l.Status,
		})
	}
	return httpx.OK(c, out)
}

// MARK: - pnl

func (h *handlers) pnl(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	filter, err := h.resolveFilter(c, s.UserID)
	if err != nil {
		return err
	}
	rates := RatesFor(h.d.DB)
	v, _, err := h.loadValuation(c, &filter, rates)
	if err != nil {
		return err
	}
	realized, err := filter.realizedPnl(ctx, h.d.DB, rates, h.fx, v.AsOf, h.d.Logger)
	if err != nil {
		return err
	}
	items := make([]pnlBySymbol, 0, len(v.Holdings))
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		item := pnlBySymbol{
			Symbol:               hd.Symbol,
			Currency:             hd.Currency,
			BaseCurrency:         filter.BaseCurrency,
			UnrealizedPnl:        round2(hd.UnrealizedPnl),
			UnrealizedPnlInBase:  round2Ptr(hd.UnrealizedPnlInBase),
			ValueInBase:          round2Ptr(hd.MarketValueInBase),
			Shares:               ptr(hd.Shares),
			BuyPrice:             ptr(round2(hd.AverageBuyPrice)),
			CostBasis:            ptr(round2(hd.CostBasis)),
			CurrentPrice:         hd.CurrentPrice,
			MarketValue:          ptr(round2(hd.MarketValue)),
			UnrealizedPnlPercent: round2Ptr(hd.UnrealizedPnlPercent),
			DayChange:            round2Ptr(hd.DayChange),
			DayChangePercent:     hd.DayChangePercent,
		}
		if v.TotalValue > 0 && hd.MarketValueInBase != nil {
			item.WeightPercent = ptr(percentage(*hd.MarketValueInBase, v.TotalValue))
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return lessInBase(items[i].ValueInBase, items[j].ValueInBase) })
	// Realized P&L is per symbol: across portfolios a symbol held in two
	// currencies is two rows, and only the first carries it, so the rows sum
	// to the summary's realizedPnl. One row per symbol otherwise.
	seen := map[string]bool{}
	for i := range items {
		if !seen[items[i].Symbol] {
			seen[items[i].Symbol] = true
			items[i].RealizedPnl = round2(realized.BySymbol[items[i].Symbol])
		}
	}
	return httpx.OK(c, pnlResponse{BaseCurrency: filter.BaseCurrency, Items: items})
}

// MARK: - portfolio lists

func listResponse(l portfoliocoredb.PortfolioList) portfolioListResponse {
	return portfolioListResponse{
		ID:        apijson.FormatUUID(l.ID),
		Name:      l.Name,
		IsDefault: l.IsDefault,
		CreatedAt: ptr(portfolios.FormatISODateTime(l.CreatedAt)),
		UpdatedAt: portfolios.FormatISODateTimePtr(l.UpdatedAt),
	}
}

func (h *handlers) listPortfolioLists(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	q := portfoliodb.New(h.d.DB)
	n, err := q.CountPortfolioListsForUser(ctx, s.UserID)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := portfolios.EnsureDefaultPortfolioListID(ctx, h.d.DB, s.UserID); err != nil {
			return err
		}
	}
	lists, err := q.PortfolioListsForUser(ctx, s.UserID)
	if err != nil {
		return err
	}
	out := make([]portfolioListResponse, 0, len(lists))
	for iL := range lists {
		l := &lists[iL]
		out = append(out, listResponse(portfoliocoredb.PortfolioList(*l)))
	}
	return httpx.OK(c, out)
}

func (h *handlers) createPortfolioList(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	raw, err := decodeListName(c)
	if err != nil {
		return err
	}
	name, err := portfolios.NormalizeListName(raw, "name")
	if err != nil {
		return err
	}
	n, err := portfoliodb.New(h.d.DB).CountPortfolioListsForUser(ctx, s.UserID)
	if err != nil {
		return err
	}
	if err := h.entitlements.EnforceResourceLimit(ctx, entitlements.FeaturePortfolioLists, s.UserID, int(n), 1); err != nil {
		return err
	}
	list, err := portfoliocoredb.New(h.d.DB).InsertPortfolioList(ctx, portfolios.NewPortfolioListParams(s.UserID, name, false))
	if err != nil {
		return portfolios.ListNameConflict(err)
	}
	// Vapor also bumped an in-process Prometheus counter
	// (businessMetrics.incrementPortfoliosCreated); v2 has none.
	return httpx.Created(c, listResponse(list))
}

func listIDParam(c *echo.Context) (uuid.UUID, error) {
	id, ok := portfolios.ParseSwiftUUID(c.Param("portfolioListId"))
	if !ok {
		return uuid.Nil, httpx.BadRequest("Invalid portfolio list ID")
	}
	return id, nil
}

func errListNotFound() *httpx.Error { return httpx.NotFound("Portfolio list not found.") }

func (h *handlers) updatePortfolioList(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	listID, err := listIDParam(c)
	if err != nil {
		return err
	}
	raw, err := decodeListName(c)
	if err != nil {
		return err
	}
	name, err := portfolios.NormalizeListName(raw, "name")
	if err != nil {
		return err
	}
	if _, err := portfoliocoredb.New(h.d.DB).GetOwnedPortfolioList(ctx, portfoliocoredb.GetOwnedPortfolioListParams{ID: listID, UserID: s.UserID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errListNotFound()
		}
		return err
	}
	// Assigning a Fluent field marks it changed, so save() always writes
	// name and bumps updated_at, even for the same name.
	now := portfolios.Now()
	list, err := portfoliodb.New(h.d.DB).RenamePortfolioList(ctx, portfoliodb.RenamePortfolioListParams{ID: listID, Name: name, UpdatedAt: &now})
	if err != nil {
		return portfolios.ListNameConflict(err)
	}
	return httpx.OK(c, listResponse(portfoliocoredb.PortfolioList(list)))
}

func (h *handlers) deletePortfolioList(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	listID, err := listIDParam(c)
	if err != nil {
		return err
	}
	tx, err := h.d.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := deleteListTx(c, tx, s.UserID, listID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return httpx.NoContent(c)
}

func deleteListTx(c *echo.Context, tx pgx.Tx, userID, listID uuid.UUID) error {
	ctx := c.Request().Context()
	core := portfoliocoredb.New(tx)
	q := portfoliodb.New(tx)
	list, err := core.GetOwnedPortfolioList(ctx, portfoliocoredb.GetOwnedPortfolioListParams{ID: listID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errListNotFound()
	}
	if err != nil {
		return err
	}
	if list.IsDefault {
		return httpx.BadRequest("Default portfolio list cannot be deleted.")
	}
	if err := portfolios.EnsureNotFollowed(ctx, tx, listID); err != nil {
		return err
	}
	connected, err := q.CountNonPilotAccountsForPortfolio(ctx, portfoliodb.CountNonPilotAccountsForPortfolioParams{PortfolioID: &listID, PilotBroker: portfolios.PilotBroker})
	if err != nil {
		return err
	}
	if connected != 0 {
		return httpx.Conflict("Move connected accounts to another portfolio before deleting this portfolio.")
	}
	if err := portfolios.RemovePilotLeftovers(ctx, tx, listID); err != nil {
		return err
	}
	defaultID, err := portfolios.ResolvePortfolioListID(ctx, tx, nil, userID, true)
	if err != nil {
		return err
	}
	if defaultID == nil {
		return httpx.Abort(500, "Failed to resolve default portfolio list.")
	}
	stocks, err := q.StocksForUserList(ctx, portfoliodb.StocksForUserListParams{UserID: userID, PortfolioListID: listID})
	if err != nil {
		return err
	}
	for iSt := range stocks {
		st := &stocks[iSt]
		dups, err := q.DuplicateStockInList(ctx, portfoliodb.DuplicateStockInListParams{UserID: userID, PortfolioListID: *defaultID, Symbol: st.Symbol, ExcludeID: st.ID})
		if err != nil {
			return err
		}
		now := portfolios.Now()
		// Only a row of the same currency (or either unset) takes the
		// holding in; two currencies have no common cost to average, so
		// they stay two rows.
		var dup *portfoliodb.Stock
		var mergedCurrency *string
		currencies := make([]*string, len(dups))
		for i := range dups {
			currencies[i] = dups[i].Currency
		}
		if i := FirstFit(currencies, st.Currency); i >= 0 {
			dup = &dups[i]
			mergedCurrency, _ = MergeCurrency(dup.Currency, st.Currency)
		}
		if dup != nil {
			mergedShares := dup.Shares + st.Shares
			mergedCost := float64(dup.Shares*dup.BuyPrice) + float64(st.Shares*st.BuyPrice)
			buyPrice := 0.0
			if mergedShares != 0 {
				buyPrice = mergedCost / mergedShares
			}
			buyDate := dup.BuyDate
			if st.BuyDate.Before(buyDate) {
				buyDate = st.BuyDate
			}
			notes := dup.Notes
			if notes == nil {
				notes = st.Notes
			}
			if err := q.UpdateMergedStock(ctx, portfoliodb.UpdateMergedStockParams{
				ID: dup.ID, Shares: mergedShares, BuyPrice: buyPrice, BuyDate: buyDate,
				Notes: notes, Category: st.Category, UpdatedAt: &now, Currency: mergedCurrency,
			}); err != nil {
				return err
			}
			if err := q.DeleteStock(ctx, st.ID); err != nil {
				return err
			}
			continue
		}
		if err := q.MoveStockToList(ctx, portfoliodb.MoveStockToListParams{ID: st.ID, PortfolioListID: *defaultID, UpdatedAt: &now}); err != nil {
			return err
		}
	}
	return q.DeletePortfolioList(ctx, listID)
}
