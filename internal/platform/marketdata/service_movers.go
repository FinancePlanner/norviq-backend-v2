package marketdata

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// moversQuoteChunk is how many symbols go into one /stable/quote call.
const moversQuoteChunk = 50

// LargeCapMovers ranks the US large-cap universe by today's % change: up to
// n gainers (desc, ChangePct > 0) and n losers (asc, ChangePct < 0). Quote
// chunks that fail are skipped; it errors when the universe is empty or no
// quote at all came back (every chunk failed, or answered with nothing).
func (s *Service) LargeCapMovers(ctx context.Context, n int) (gainers, losers []LargeCapMover, err error) {
	if _, err := s.RequireFMP(); err != nil {
		return nil, nil, err
	}
	universe, err := s.largeCapUniverse(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(universe) == 0 {
		return nil, nil, errors.New("market movers: empty large-cap universe")
	}
	gainers, losers = []LargeCapMover{}, []LargeCapMover{}
	if n <= 0 {
		return gainers, losers, nil
	}

	by := make(map[string]CryptoQuoteResponse, len(universe))
	failed, chunks := 0, 0
	var lastErr error
	for start := 0; start < len(universe); start += moversQuoteChunk {
		end := min(start+moversQuoteChunk, len(universe))
		symbols := make([]string, 0, end-start)
		for _, it := range universe[start:end] {
			symbols = append(symbols, it.Symbol)
		}
		chunks++
		quotes, qerr := s.FMP.StockQuotes(ctx, symbols)
		if qerr != nil {
			failed++
			lastErr = qerr
			continue
		}
		for i := range quotes {
			by[strings.ToUpper(quotes[i].Symbol)] = quotes[i]
		}
	}
	s.logger().Info("market_movers_quotes", "requested", len(universe), "received", len(by), "failed_chunks", failed)
	if len(by) == 0 {
		return nil, nil, errors.Join(fmt.Errorf("market movers: no usable quotes (%d of %d chunks failed)", failed, chunks), lastErr)
	}

	var ranked []LargeCapMover
	seen := map[string]bool{}
	for _, it := range universe {
		q, ok := by[strings.ToUpper(strings.TrimSpace(it.Symbol))]
		if !ok || !finite(q.Price) || !finite(q.ChangePercentage) || q.Price <= 0 || q.Timestamp <= 0 {
			continue
		}
		name := it.Symbol
		if it.CompanyName != nil && strings.TrimSpace(*it.CompanyName) != "" {
			name = strings.TrimSpace(*it.CompanyName)
		}
		key := strings.ToLower(name)
		if it.CompanyName == nil || strings.TrimSpace(*it.CompanyName) == "" {
			key = strings.ToLower(strings.TrimSpace(it.Symbol))
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		ranked = append(ranked, LargeCapMover{
			Symbol: it.Symbol, Name: name, Price: q.Price, ChangePct: q.ChangePercentage,
			MarketCap: orDefault(it.MarketCap, 0), Timestamp: int64(q.Timestamp),
		})
	}

	tie := func(a, b LargeCapMover) bool {
		if a.MarketCap != b.MarketCap {
			return a.MarketCap > b.MarketCap
		}
		return a.Symbol < b.Symbol
	}
	for _, m := range ranked {
		if m.ChangePct > 0 {
			gainers = append(gainers, m)
		} else if m.ChangePct < 0 {
			losers = append(losers, m)
		}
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
	return gainers[:min(n, len(gainers))], losers[:min(n, len(losers))], nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
