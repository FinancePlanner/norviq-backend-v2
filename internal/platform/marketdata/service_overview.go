package marketdata

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Overview cache keys, shared with Vapor.
const (
	OverviewFreshKey   = "market:overview:v1"
	OverviewStaleKey   = "market:overview:v1:stale"
	overviewStaleTTL   = 86400
	overviewMoverLimit = 15
	// largeCapsKey/TTL cache the heatmap's prices apart from the overview.
	largeCapsKey = "market:largecaps:v1"
	largeCapsTTL = 300
	// largeCapsTimeout bounds one fill, sixteen calls in a row.
	largeCapsTimeout = 30 * time.Second
)

var overviewIndices = []struct{ index, proxy, label string }{
	{"^DJI", "DIA", "Dow Jones"},
	{"^GSPC", "SPY", "S&P 500"},
	{"^IXIC", "QQQ", "Nasdaq"},
	{"^RUT", "IWM", "Russell 2000"},
}

func quotesBySymbol(quotes []CryptoQuoteResponse) map[string]CryptoQuoteResponse {
	out := make(map[string]CryptoQuoteResponse, len(quotes))
	for i := range quotes {
		out[strings.ToUpper(quotes[i].Symbol)] = quotes[i]
	}
	return out
}

// Overview is marketOverview: index strip, movers and a cap-weighted heatmap.
// Each part degrades to empty on its own; only a total failure falls back to
// the 24h stale snapshot (or 502), and an all-empty answer is never cached.
func (s *Service) Overview(ctx context.Context) (MarketOverviewResponse, error) {
	var resp MarketOverviewResponse
	if s.Cache.Get(ctx, OverviewFreshKey, &resp) {
		return resp, nil
	}
	if s.FMP == nil {
		if s.Cache.Get(ctx, OverviewStaleKey, &resp) {
			return resp, nil
		}
		return resp, unavailable("Market overview requires the FMP provider.")
	}
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); resp.Indices = s.overviewIndices(ctx) }()
	go func() { defer wg.Done(); resp.Gainers = s.overviewMovers(ctx, true) }()
	go func() { defer wg.Done(); resp.Losers = s.overviewMovers(ctx, false) }()
	go func() { defer wg.Done(); resp.Heatmap = s.overviewHeatmap(ctx) }()
	wg.Wait()
	resp.AsOf = formatISODateTime(s.now())

	if len(resp.Indices) == 0 && len(resp.Gainers) == 0 && len(resp.Losers) == 0 && len(resp.Heatmap) == 0 {
		var stale MarketOverviewResponse
		if s.Cache.Get(ctx, OverviewStaleKey, &stale) {
			s.logger().Warn("market.overview total failure; serving stale snapshot")
			return stale, nil
		}
		return MarketOverviewResponse{}, badGateway("Market overview is temporarily unavailable.")
	}
	s.Cache.Set(ctx, OverviewFreshKey, resp, s.Config.OverviewTTL)
	s.Cache.Set(ctx, OverviewStaleKey, resp, overviewStaleTTL)
	return resp, nil
}

func (s *Service) overviewIndices(ctx context.Context) []MarketIndexQuote {
	if s.Tier != TierFree {
		carets := make([]string, 0, len(overviewIndices))
		for _, e := range overviewIndices {
			carets = append(carets, e.index)
		}
		if quotes, err := s.FMP.StockQuotes(ctx, carets); err == nil && len(quotes) > 0 {
			by := quotesBySymbol(quotes)
			mapped := []MarketIndexQuote{}
			for _, e := range overviewIndices {
				if q, ok := by[strings.ToUpper(e.index)]; ok {
					mapped = append(mapped, MarketIndexQuote{Symbol: e.index, Label: e.label, Price: q.Price, ChangePct: q.ChangePercentage})
				}
			}
			if len(mapped) > 0 {
				return mapped
			}
		}
		s.logger().Warn("market.overview index quotes failed; falling back to ETF proxies")
	}
	proxies := make([]string, 0, len(overviewIndices))
	for _, e := range overviewIndices {
		proxies = append(proxies, e.proxy)
	}
	quotes, err := s.FMP.StockQuotes(ctx, proxies)
	if err != nil || len(quotes) == 0 {
		s.logger().Warn("market.overview proxy index quotes failed; hiding index strip")
		return []MarketIndexQuote{}
	}
	by := quotesBySymbol(quotes)
	out := []MarketIndexQuote{}
	for _, e := range overviewIndices {
		if q, ok := by[strings.ToUpper(e.proxy)]; ok {
			out = append(out, MarketIndexQuote{Symbol: e.proxy, Label: e.label, Price: q.Price, ChangePct: q.ChangePercentage, IsProxy: true})
		}
	}
	return out
}

func (s *Service) overviewMovers(ctx context.Context, gainers bool) []MarketMover {
	var (
		items []FMPMoverItem
		err   error
		kind  = "losers"
	)
	if gainers {
		kind = "gainers"
		items, err = s.FMP.BiggestGainers(ctx)
	} else {
		items, err = s.FMP.BiggestLosers(ctx)
	}
	if err != nil {
		s.logger().Warn("market.overview "+kind+" failed", "error", err)
		return []MarketMover{}
	}
	if len(items) > overviewMoverLimit {
		items = items[:overviewMoverLimit]
	}
	out := []MarketMover{}
	for _, it := range items {
		if it.Price == nil || it.ChangesPercentage == nil {
			continue
		}
		name := it.Symbol
		if it.Name != nil {
			name = *it.Name
		}
		out = append(out, MarketMover{Symbol: it.Symbol, Name: name, Price: *it.Price, ChangePct: *it.ChangesPercentage})
	}
	return out
}

// LargeCapSnapshot is the US large-cap universe priced for one session.
type LargeCapSnapshot struct {
	Rows []LargeCapMover `json:"rows"`
	// FetchedAt is when the prices were read, in unix seconds.
	FetchedAt int64 `json:"fetchedAt"`
}

// LargeCaps prices the fixed US large-cap universe (USLargeCaps) from Yahoo
// spark (LargeCapSession). It is cached on its own for largeCapsTTL, longer
// than the overview's 60 s, and concurrent misses share one fill, so the heat
// map and the share images together never turn into more than sixteen Yahoo
// calls per five minutes. An empty result is an error and is never cached.
func (s *Service) LargeCaps(ctx context.Context) (LargeCapSnapshot, error) {
	var snap LargeCapSnapshot
	if s.Cache.Get(ctx, largeCapsKey, &snap) && len(snap.Rows) > 0 {
		return snap, nil
	}
	// The fill is shared, so one caller hanging up must not fail the others.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), largeCapsTimeout)
	defer cancel()
	v, err, _ := s.largeCapsFlight.Do("", func() (any, error) {
		// A fill may have finished between the read above and this one.
		var snap LargeCapSnapshot
		if s.Cache.Get(ctx, largeCapsKey, &snap) && len(snap.Rows) > 0 {
			return snap, nil
		}
		universe, err := USLargeCaps()
		if err != nil {
			return LargeCapSnapshot{}, err
		}
		rows, err := LargeCapSession(ctx, s.Spark, universe, s.logger(), "market_overview_heatmap_quotes")
		if err != nil {
			return LargeCapSnapshot{}, err
		}
		snap = LargeCapSnapshot{Rows: rows, FetchedAt: s.now().Unix()}
		s.Cache.Set(ctx, largeCapsKey, snap, largeCapsTTL)
		return snap, nil
	})
	if err != nil {
		return LargeCapSnapshot{}, err
	}
	return v.(LargeCapSnapshot), nil
}

// overviewHeatmap is the cap-weighted heatmap of LargeCaps. It used FMP's
// screener and multi-symbol quote until our plan started answering 402 on both.
func (s *Service) overviewHeatmap(ctx context.Context) []MarketHeatmapTile {
	snap, err := s.LargeCaps(ctx)
	if err != nil {
		s.logger().Warn("market.overview heatmap failed", "error", err)
		return []MarketHeatmapTile{}
	}
	tiles := make([]MarketHeatmapTile, 0, len(snap.Rows))
	for _, r := range snap.Rows {
		sector := strings.TrimSpace(r.Sector)
		if sector == "" {
			sector = "Other"
		}
		tiles = append(tiles, MarketHeatmapTile{Symbol: r.Symbol, Name: r.Name, Sector: sector, MarketCap: r.MarketCap, ChangePct: r.ChangePct})
	}
	return tiles
}
