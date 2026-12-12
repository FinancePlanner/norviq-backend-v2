package marketbrief

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"

	"norviq-api/internal/platform/marketdata"
)

// yahooMovers ranks the fixed US large-cap universe (marketdata.USLargeCaps)
// by the session's % change from Yahoo spark (marketdata.LargeCapSession).
type yahooMovers struct {
	spark    marketdata.SparkSource
	universe []marketdata.LargeCap
	logger   *slog.Logger
}

// LargeCapMovers implements MoversSource: up to n gainers (desc,
// ChangePct > 0) and n losers (asc, ChangePct < 0).
func (y *yahooMovers) LargeCapMovers(ctx context.Context, n int) (gainers, losers []marketdata.LargeCapMover, err error) {
	rows, err := marketdata.LargeCapSession(ctx, y.spark, y.universe, y.logger, "market_movers_quotes")
	if err != nil {
		return nil, nil, fmt.Errorf("market movers: %w", err)
	}
	gainers, losers = rankMovers(rows, n)
	return gainers, losers, nil
}

// rankMovers splits rows into gainers (desc) and losers (asc), one row per
// company name, ties to the larger market cap and then the symbol, at most
// n a side.
func rankMovers(rows []marketdata.LargeCapMover, n int) (gainers, losers []marketdata.LargeCapMover) {
	gainers, losers = []marketdata.LargeCapMover{}, []marketdata.LargeCapMover{}
	if n <= 0 {
		return gainers, losers
	}
	seen := map[string]bool{}
	for _, m := range rows {
		if math.IsNaN(m.ChangePct) || math.IsInf(m.ChangePct, 0) || m.Price <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(m.Name))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(m.Symbol))
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		switch {
		case m.ChangePct > 0:
			gainers = append(gainers, m)
		case m.ChangePct < 0:
			losers = append(losers, m)
		}
	}
	tie := func(a, b marketdata.LargeCapMover) bool {
		if a.MarketCap != b.MarketCap {
			return a.MarketCap > b.MarketCap
		}
		return a.Symbol < b.Symbol
	}
	sort.SliceStable(gainers, func(i, j int) bool {
		if gainers[i].ChangePct != gainers[j].ChangePct {
			return gainers[i].ChangePct > gainers[j].ChangePct
		}
		return tie(gainers[i], gainers[j])
	})
	sort.SliceStable(losers, func(i, j int) bool {
		if losers[i].ChangePct != losers[j].ChangePct {
			return losers[i].ChangePct < losers[j].ChangePct
		}
		return tie(losers[i], losers[j])
	})
	return gainers[:min(n, len(gainers))], losers[:min(n, len(losers))]
}
