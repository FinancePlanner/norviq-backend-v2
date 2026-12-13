package portfolio

import (
	"context"
	"maps"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// SnapshotValuation is PortfolioSnapshotValuation: what one portfolio list
// was worth on one day, for storage.
type SnapshotValuation struct {
	// MarketValue sums shares × price over priced positions only.
	MarketValue float64
	// CostBasis sums shares × buy price over every position; while converting,
	// over the priced positions only, as the live valuation's TotalCost.
	CostBasis      float64
	CashBalance    float64
	PositionCount  int
	PricedSymbols  int
	MissingSymbols int
	// Currency is the list's base currency: every amount above is in it.
	Currency string
	// FxAsOf is the oldest fixing date any conversion used; nil when nothing
	// was converted.
	FxAsOf *time.Time
	// FxMissing lists the currencies that had no rate (within the lookback),
	// sorted and unique. Their positions count as missing.
	FxMissing []string
	// ListingMismatches are the symbols left out because their quote is in a
	// different currency than the holding. The caller logs them.
	ListingMismatches []ListingMismatch
	// Unpriced lists the symbols (sorted) left out for want of a usable
	// price, the live valuation's Unpriced; converting only, else nil.
	Unpriced []string
}

// ListingMismatch is a symbol whose quote currency differs from the currency
// of the holding, so the price is for another listing.
type ListingMismatch struct {
	Symbol          string
	HoldingCurrency string
	QuoteCurrency   string
}

// Price is a stored price with its currency. Value is the raw quoted price,
// Currency its ISO code, and Factor converts the quoted (minor) unit to the
// ISO unit: 0.01 for GBp, 1 for ISO codes. Valuate applies Factor only when
// converting; a Factor of 0 or less counts as 1.
type Price struct {
	Value    float64
	Currency string
	Factor   float64
}

// newPrice normalises a quoted currency code; an invalid code leaves Currency
// empty and Factor 1.
func newPrice(value float64, code string) Price {
	iso, factor, ok := fx.Normalize(code)
	if !ok {
		return Price{Value: value, Factor: 1}
	}
	return Price{Value: value, Currency: iso, Factor: factor}
}

// IsFullyPriced reports whether every held position resolved a price.
func (v SnapshotValuation) IsFullyPriced() bool { return v.MissingSymbols == 0 }

// TotalValue is market value plus cash.
func (v SnapshotValuation) TotalValue() float64 { return v.MarketValue + v.CashBalance }

// IsEmpty is true with no positions and no cash.
func (v SnapshotValuation) IsEmpty() bool { return v.PositionCount == 0 && v.CashBalance == 0 }

// SnapshotPricing is PortfolioSnapshotPricing: where prices come from.
type SnapshotPricing int

const (
	// PricingLive is today: the quote cache, with the latest bar as fallback.
	PricingLive SnapshotPricing = iota
	// PricingHistorical is a past day: bars only.
	PricingHistorical
)

// SeriesDay is one trading day of HistoricalSeries.
type SeriesDay struct {
	Day       time.Time
	Valuation SnapshotValuation
}

// SnapshotValuator is PortfolioSnapshotValuator: values a portfolio as of a
// day from stored price data only (market_price_bars, quote_cache), never a
// network call, and never values an unpriced position at cost.
type SnapshotValuator struct {
	DB portfoliodb.DBTX
	// Rates converts holdings into the base currency. Nil (or Passthrough)
	// values them as before, with no conversion.
	Rates fx.Rates
}

func (v SnapshotValuator) rates() fx.Rates {
	if v.Rates == nil {
		return fx.Passthrough{}
	}
	return v.Rates
}

// closeLookbackDays covers weekends and holiday runs.
const closeLookbackDays = 10

// maxCloseAgeDays is how old a stored close may be, while converting, and
// still price a holding with no live quote; an older one leaves it unpriced.
const maxCloseAgeDays = 31

// Value is value(userId:portfolioListId:asOf:pricing:on:), in the list's base
// currency.
func (v SnapshotValuator) Value(ctx context.Context, userID, listID uuid.UUID, asOf time.Time, pricing SnapshotPricing, base string) (SnapshotValuation, error) {
	day := StartOfDay(asOf)
	var heldOn *time.Time
	if pricing == PricingHistorical {
		heldOn = &day
	}
	stocks, err := v.holdings(ctx, userID, listID, heldOn)
	if err != nil {
		return SnapshotValuation{}, err
	}
	cash, err := v.listCash(ctx, userID, listID)
	if err != nil {
		return SnapshotValuation{}, err
	}
	amount, cashMissing, cashAsOf, err := cash.on(ctx, v.rates(), base, day)
	if err != nil {
		return SnapshotValuation{}, err
	}
	if len(stocks) == 0 {
		return SnapshotValuation{CashBalance: round2(amount), Currency: base, FxMissing: cashMissing, FxAsOf: cashAsOf}, nil
	}
	prices, closes, err := v.prices(ctx, stockSymbols(stocks), day, pricing)
	if err != nil {
		return SnapshotValuation{}, err
	}
	out, err := valuate(ctx, stocks, prices, closes, amount, base, v.rates(), day)
	if err != nil {
		return SnapshotValuation{}, err
	}
	out.FxMissing = unionMissing(out.FxMissing, cashMissing)
	out.FxAsOf = olderAsOf(out.FxAsOf, cashAsOf)
	return out, nil
}

// snapshotCash is a list's cash as the valuator reads it: the raw total
// (TotalCashBalance) when not converting, else the amounts per currency.
type snapshotCash struct {
	raw   float64
	byCcy map[string]float64 // non-nil when converting
}

// listCash reads the list's cash once; on values it on a day.
func (v SnapshotValuator) listCash(ctx context.Context, userID, listID uuid.UUID) (snapshotCash, error) {
	if !fx.Converting(v.rates()) {
		raw, err := v.CashBalance(ctx, userID, listID)
		return snapshotCash{raw: raw}, err
	}
	byCcy, err := portfolios.CashByCurrency(ctx, v.DB, userID, listID)
	if err != nil {
		return snapshotCash{}, err
	}
	if byCcy == nil {
		byCcy = map[string]float64{}
	}
	return snapshotCash{byCcy: byCcy}, nil
}

// on is the cash in base on day: converting, per currency at day's rates
// (ConvertCashInto), with the currencies it could not convert and the oldest
// fixing it used (nil when it converted nothing); otherwise the raw total, as
// before.
func (c snapshotCash) on(ctx context.Context, rates fx.Rates, base string, day time.Time) (amount float64, missing []string, asOf *time.Time, err error) {
	if c.byCcy == nil {
		return c.raw, nil, nil, nil
	}
	amount, book, err := convertCashBook(ctx, rates, c.byCcy, base, day)
	if err != nil {
		return 0, nil, nil, err
	}
	return amount, book.fxMissing(), book.fxAsOf(), nil
}

// HistoricalSeries is historicalSeries(userId:portfolioListId:from:to:on:):
// a valuation per trading day (a day any held symbol has a bar), each
// symbol's bars loaded once.
func (v SnapshotValuator) HistoricalSeries(ctx context.Context, userID, listID uuid.UUID, from, to time.Time, base string) ([]SeriesDay, error) {
	start, end := StartOfDay(from), StartOfDay(to)
	if start.After(end) {
		return []SeriesDay{}, nil
	}
	stocks, err := v.holdings(ctx, userID, listID, &end)
	if err != nil {
		return nil, err
	}
	if len(stocks) == 0 {
		return []SeriesDay{}, nil
	}
	cash, err := v.listCash(ctx, userID, listID)
	if err != nil {
		return nil, err
	}
	symbols := UniqueSymbols(stockSymbols(stocks))
	converting := fx.Converting(v.rates())
	lookback := AddDays(start, -closeLookbackDays)
	if converting {
		lookback = AddDays(start, -maxCloseAgeDays)
	}
	q := portfoliodb.New(v.DB)
	series := map[string][]portfoliodb.AdjustedClosesRow{}
	for _, sym := range symbols {
		rows, err := q.AdjustedCloses(ctx, portfoliodb.AdjustedClosesParams{InstrumentKey: strings.ToUpper(sym), FromDay: lookback, ToDay: end})
		if err != nil {
			return nil, err
		}
		series[sym] = rows
	}
	trading := map[time.Time]bool{}
	for _, rows := range series {
		for _, bar := range rows {
			d := StartOfDay(bar.Date)
			if d.Before(start) || d.After(end) {
				continue
			}
			trading[d] = true
		}
	}
	days := make([]time.Time, 0, len(trading))
	for d := range trading {
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })

	// One query for the whole window instead of one per day and currency.
	if store, ok := v.rates().(*fx.Store); ok {
		quotes := seriesQuotes(stocks, series, base)
		for code := range cash.byCcy {
			quotes = append(quotes, code)
		}
		if err := store.Preload(ctx, quotes, start, end); err != nil {
			return nil, err
		}
	}
	rates := v.rates()
	out := make([]SeriesDay, 0, len(days))
	for _, day := range days {
		held := make([]portfoliodb.Stock, 0, len(stocks))
		for i := range stocks {
			if !StartOfDay(stocks[i].BuyDate).After(day) {
				held = append(held, stocks[i])
			}
		}
		prices := map[string]Price{}
		for sym, rows := range series {
			if converting {
				if p, ok := lastClose(rows, day); ok {
					prices[sym] = p
				}
				continue
			}
			for i := len(rows) - 1; i >= 0; i-- {
				if !StartOfDay(rows[i].Date).After(day) {
					prices[sym] = newPrice(rows[i].AdjustedClose, rows[i].Currency)
					break
				}
			}
		}
		amount, cashMissing, cashAsOf, err := cash.on(ctx, rates, base, day)
		if err != nil {
			return nil, err
		}
		val, err := Valuate(ctx, held, prices, amount, base, rates, day)
		if err != nil {
			return nil, err
		}
		val.FxMissing = unionMissing(val.FxMissing, cashMissing)
		val.FxAsOf = olderAsOf(val.FxAsOf, cashAsOf)
		out = append(out, SeriesDay{Day: day, Valuation: val})
	}
	return out, nil
}

// seriesQuotes are the currencies a series may convert from or to.
func seriesQuotes(stocks []portfoliodb.Stock, series map[string][]portfoliodb.AdjustedClosesRow, base string) []string {
	set := map[string]bool{}
	add := func(code string) {
		if iso, _, ok := fx.Normalize(code); ok {
			set[iso] = true
		}
	}
	add(base)
	for i := range stocks {
		if stocks[i].Currency != nil {
			add(*stocks[i].Currency)
		}
	}
	for _, rows := range series {
		for i := range rows {
			add(rows[i].Currency)
		}
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Valuate is the valuation rule itself: pure apart from rates.
//
// With rates not converting (the flag is off) every priced holding is summed
// raw, exactly as before: no listing guard, no minor-unit factor, no lookup.
//
// Converting, rows are merged per symbol and the holding currency is the first
// non-null stocks.currency among them. A symbol counts as missing when it has
// no price or its price is for another listing (a currency mismatch), both
// listed in Unpriced with no rate looked up, or when no rate exists; otherwise
// its value is shares x price x factor x rate. Cost basis covers the priced
// positions only, at the same rate, so a left-out holding counts in neither,
// as in the live valuation. Only fx.ErrMissing is absorbed; any other error
// from rates is returned.
func Valuate(ctx context.Context, stocks []portfoliodb.Stock, prices map[string]Price, cash float64, base string, rates fx.Rates, day time.Time) (SnapshotValuation, error) {
	return valuate(ctx, stocks, prices, nil, cash, base, rates, day)
}

// valuate is Valuate with closes, the stored closes alone, behind prices:
// converting, a symbol whose price is missing or for another listing takes
// its close when that close is in the holding's currency, as the live
// valuation does. Not converting, closes is ignored.
func valuate(ctx context.Context, stocks []portfoliodb.Stock, prices, closes map[string]Price, cash float64, base string, rates fx.Rates, day time.Time) (SnapshotValuation, error) {
	if !fx.Converting(rates) {
		return valuateRaw(stocks, prices, cash, base), nil
	}
	type held struct {
		symbol string
		rows   []int
	}
	var order []*held
	bySymbol := map[string]*held{}
	for i := range stocks {
		key := NormalizeSymbol(stocks[i].Symbol)
		h, ok := bySymbol[key]
		if !ok {
			h = &held{symbol: key}
			bySymbol[key] = h
			order = append(order, h)
		}
		h.rows = append(h.rows, i)
	}

	var marketValue, costBasis float64
	out := SnapshotValuation{PositionCount: len(stocks), Currency: base}
	book := newRateBook(rates, base, day)

	for _, h := range order {
		price, hasPrice := prices[h.symbol]
		hasPrice = hasPrice && price.Value > 0
		var stockCcy *string
		for _, i := range h.rows {
			if stocks[i].Currency != nil {
				stockCcy = stocks[i].Currency
				break
			}
		}
		quoteCcy := ""
		if hasPrice {
			quoteCcy = price.Currency
		}
		holding, mismatch := HoldingCurrency(stockCcy, quoteCcy, base)
		if !hasPrice || mismatch {
			if c, ok := closes[h.symbol]; ok && c.Value > 0 {
				if ccy, mm := HoldingCurrency(stockCcy, c.Currency, base); !mm {
					price, hasPrice, holding, mismatch = c, true, ccy, false
				}
			}
		}
		if mismatch && hasPrice {
			out.ListingMismatches = append(out.ListingMismatches, ListingMismatch{Symbol: h.symbol, HoldingCurrency: holding, QuoteCurrency: quoteCcy})
		}
		if !hasPrice || mismatch {
			out.MissingSymbols += len(h.rows)
			out.Unpriced = append(out.Unpriced, h.symbol)
			continue
		}
		rate, haveRate, err := book.lookup(ctx, holding)
		if err != nil {
			return SnapshotValuation{}, err
		}
		if !haveRate {
			out.MissingSymbols += len(h.rows)
			continue
		}
		factor := price.Factor
		if factor <= 0 {
			factor = 1
		}
		for _, i := range h.rows {
			st := &stocks[i]
			// A stored minor-unit currency (GBX) means buy_price is in minor
			// units too; scale it to the ISO unit like a quote.
			costBasis += float64(st.Shares * st.BuyPrice * storedCostFactor(st.Currency) * rate.Value)
			marketValue += float64(st.Shares * price.Value * factor * rate.Value)
		}
		out.PricedSymbols += len(h.rows)
	}
	sort.Strings(out.Unpriced)
	out.FxMissing = book.fxMissing()
	out.MarketValue = round2(marketValue)
	out.CostBasis = round2(costBasis)
	out.CashBalance = round2(cash)
	out.FxAsOf = book.fxAsOf()
	return out, nil
}

// valuateRaw is Valuate with conversion off: every priced position summed at
// its raw quote.
func valuateRaw(stocks []portfoliodb.Stock, prices map[string]Price, cash float64, base string) SnapshotValuation {
	var marketValue, costBasis float64
	priced, missing := 0, 0
	for i := range stocks {
		st := &stocks[i]
		costBasis += float64(st.Shares * st.BuyPrice)
		if price, ok := prices[NormalizeSymbol(st.Symbol)]; ok && price.Value > 0 {
			marketValue += float64(st.Shares * price.Value)
			priced++
		} else {
			missing++
		}
	}
	return SnapshotValuation{
		MarketValue:    round2(marketValue),
		CostBasis:      round2(costBasis),
		CashBalance:    round2(cash),
		PositionCount:  len(stocks),
		PricedSymbols:  priced,
		MissingSymbols: missing,
		Currency:       base,
	}
}

// Prices is prices(for:asOf:pricing:on:): the best stored price per
// symbol; a symbol absent from the result could not be priced. Each price
// carries its currency and minor-unit factor, applied by Valuate only when
// converting.
func (v SnapshotValuator) Prices(ctx context.Context, symbols []string, asOf time.Time, pricing SnapshotPricing) (map[string]Price, error) {
	prices, _, err := v.prices(ctx, symbols, asOf, pricing)
	return prices, err
}

// prices is Prices plus the closes alone (before quotes replace them), which
// back a quote for another listing while converting.
func (v SnapshotValuator) prices(ctx context.Context, symbols []string, asOf time.Time, pricing SnapshotPricing) (prices, closes map[string]Price, err error) {
	day := StartOfDay(asOf)
	normalized := UniqueSymbols(symbols)
	closes, err = v.closes(ctx, normalized, day)
	if err != nil {
		return nil, nil, err
	}
	if pricing != PricingLive {
		return closes, closes, nil
	}
	quotes, err := v.latestQuotes(ctx, normalized)
	if err != nil {
		return nil, nil, err
	}
	resolved := maps.Clone(closes)
	for _, q := range quotes {
		resolved[q.symbol] = newPrice(q.price, q.currency)
	}
	return resolved, closes, nil
}

// CashBalance is cashBalance(userId:portfolioListId:on:): the same rule as
// PortfolioCashResolver for a named portfolio.
func (v SnapshotValuator) CashBalance(ctx context.Context, userID, listID uuid.UUID) (float64, error) {
	return portfolios.TotalCashBalance(ctx, v.DB, userID, &listID)
}

func (v SnapshotValuator) holdings(ctx context.Context, userID, listID uuid.UUID, heldOn *time.Time) ([]portfoliodb.Stock, error) {
	stocks, err := portfoliodb.New(v.DB).StocksForUserList(ctx, portfoliodb.StocksForUserListParams{UserID: userID, PortfolioListID: listID})
	if err != nil || heldOn == nil {
		return stocks, err
	}
	out := stocks[:0]
	for i := range stocks {
		if !StartOfDay(stocks[i].BuyDate).After(*heldOn) {
			out = append(out, stocks[i])
		}
	}
	return out, nil
}

type cachedQuote struct {
	symbol, currency string
	price            float64
}

// latestQuotes is the latest cached quote per symbol with a positive price.
func (v SnapshotValuator) latestQuotes(ctx context.Context, symbols []string) ([]cachedQuote, error) {
	if len(symbols) == 0 {
		return nil, nil
	}
	rows, err := portfoliodb.New(v.DB).LatestCachedQuotes(ctx, symbols)
	if err != nil {
		return nil, err
	}
	out := make([]cachedQuote, 0, len(rows))
	seen := map[string]int{}
	for _, r := range rows {
		if r.Price <= 0 {
			continue
		}
		q := cachedQuote{symbol: NormalizeSymbol(r.Symbol), currency: r.Currency, price: r.Price}
		if i, ok := seen[q.symbol]; ok {
			out[i] = q
			continue
		}
		seen[q.symbol] = len(out)
		out = append(out, q)
	}
	return out, nil
}

// LastCloses is the converting close rule, shared by the snapshot and the live
// valuation (CloseSource): per symbol, the latest stored adjusted close on or
// before day, if it is at most maxCloseAgeDays old, positive, and in a
// currency fx.Normalize accepts (a minor unit such as GBp carries its factor).
// Otherwise the symbol has no close.
func (v SnapshotValuator) LastCloses(ctx context.Context, symbols []string, day time.Time) (map[string]Price, error) {
	day = StartOfDay(day)
	out := map[string]Price{}
	syms := UniqueSymbols(symbols)
	if len(syms) == 0 {
		return out, nil
	}
	keys := make([]string, len(syms))
	for i, sym := range syms {
		keys[i] = strings.ToUpper(sym)
	}
	rows, err := portfoliodb.New(v.DB).AdjustedClosesForKeys(ctx, portfoliodb.AdjustedClosesForKeysParams{InstrumentKeys: keys, FromDay: AddDays(day, -maxCloseAgeDays), ToDay: day})
	if err != nil {
		return nil, err
	}
	// Rows arrive ordered by key then date, so each key's bars are contiguous.
	byKey := map[string][]portfoliodb.AdjustedClosesRow{}
	for _, r := range rows {
		byKey[r.InstrumentKey] = append(byKey[r.InstrumentKey], portfoliodb.AdjustedClosesRow{Date: r.Date, AdjustedClose: r.AdjustedClose, Currency: r.Currency})
	}
	for i, sym := range syms {
		if p, ok := lastClose(byKey[keys[i]], day); ok {
			out[sym] = p
		}
	}
	return out, nil
}

// lastClose applies the LastCloses rule to one symbol's bars (ascending).
func lastClose(rows []portfoliodb.AdjustedClosesRow, day time.Time) (Price, bool) {
	for i := len(rows) - 1; i >= 0; i-- {
		d := StartOfDay(rows[i].Date)
		if d.After(day) {
			continue
		}
		if d.Before(AddDays(day, -maxCloseAgeDays)) {
			return Price{}, false
		}
		p := newPrice(rows[i].AdjustedClose, rows[i].Currency)
		if p.Currency == "" || p.Value <= 0 {
			return Price{}, false
		}
		return p, true
	}
	return Price{}, false
}

// closes is the adjusted close on or before day, per symbol; while converting,
// the LastCloses rule.
func (v SnapshotValuator) closes(ctx context.Context, symbols []string, day time.Time) (map[string]Price, error) {
	if fx.Converting(v.rates()) {
		return v.LastCloses(ctx, symbols, day)
	}
	out := map[string]Price{}
	from := AddDays(day, -closeLookbackDays)
	q := portfoliodb.New(v.DB)
	for _, sym := range symbols {
		rows, err := q.AdjustedCloses(ctx, portfoliodb.AdjustedClosesParams{InstrumentKey: strings.ToUpper(sym), FromDay: from, ToDay: day})
		if err != nil {
			return nil, err
		}
		if n := len(rows); n > 0 && rows[n-1].AdjustedClose > 0 {
			out[sym] = newPrice(rows[n-1].AdjustedClose, rows[n-1].Currency)
		}
	}
	return out, nil
}

func stockSymbols(stocks []portfoliodb.Stock) []string {
	out := make([]string, len(stocks))
	for i := range stocks {
		out[i] = stocks[i].Symbol
	}
	return out
}

// UniqueSymbols normalizes, drops blanks and keeps the first of duplicates.
func UniqueSymbols(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range values {
		s := NormalizeSymbol(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// StartOfDay is the UTC calendar day containing t.
func StartOfDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// AddDays adds calendar days in UTC.
func AddDays(t time.Time, days int) time.Time { return t.UTC().AddDate(0, 0, days) }
