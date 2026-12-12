package marketbrief

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
)

// moversUniverseJSON is the US large-cap universe the movers rank: the 150
// largest US-domiciled S&P 500 companies by market cap, one share class
// each, in Yahoo's spelling ("BRK-B"). It is a fixed list because our FMP
// plan answers 402 on /stable/company-screener and on multi-symbol quotes.
// Regenerate it every quarter or so (scripts/gen-movers-universe.py); the
// file records its asOf date.
//
//go:embed movers_universe.json
var moversUniverseJSON []byte

// largeCap is one row of the universe; MarketCap (USD) only breaks ties.
type largeCap struct {
	Symbol    string  `json:"symbol"`
	Name      string  `json:"name"`
	MarketCap float64 `json:"marketCap"`
}

type moversUniverseFile struct {
	AsOf   string     `json:"asOf"`
	Source string     `json:"source"`
	Rows   []largeCap `json:"rows"`
}

// loadMoversUniverse decodes the embedded universe; an empty or broken file
// is an error, so the source is never wired without one.
func loadMoversUniverse(data []byte) ([]largeCap, error) {
	var f moversUniverseFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if len(f.Rows) == 0 {
		return nil, errors.New("movers universe is empty")
	}
	return f.Rows, nil
}

// SparkSource is Yahoo's spark endpoint (yahoochart.Client).
type SparkSource interface {
	Spark(ctx context.Context, symbols []string, rng string) (map[string]yahoochart.SparkSeries, error)
}

// yahooMovers ranks the fixed universe by the session's % change from Yahoo
// spark: two calls per chunk of yahoochart.SparkMaxSymbols (a 1d and a 5d
// range), eight chunks for 150 names.
type yahooMovers struct {
	spark    SparkSource
	universe []largeCap
	logger   *slog.Logger
}

// prevCloseTolerance and prevCloseCents are how far apart the two
// previous-close readings, and the two last-close readings, may be and still
// agree: 0.01% or 1.5 cents, whichever is larger (Yahoo rounds one series to
// cents and the other to tenths of a cent).
const (
	prevCloseTolerance = 1e-4
	prevCloseCents     = 0.015
)

// LargeCapMovers implements MoversSource: up to n gainers (desc,
// ChangePct > 0) and n losers (asc, ChangePct < 0).
//
// A name counts only when two readings of its previous close agree: the 1d
// range's chartPreviousClose and the 5d range's second-to-last close, with
// both ranges ending on the same bar. chartPreviousClose alone has been two
// sessions back (Hang Seng, 2026-11-26), and the 5d series can skip a
// session (NFLX had no 2026-12-08 bar), so a name where they disagree is
// dropped rather than guessed. On an ex-dividend day chartPreviousClose is
// dividend-adjusted and the 5d close is not, so those names drop out too
// (WMT, ADP, CME and WMB on 2026-12-11: 6 of 150). Chunks that fail are skipped; it errors when
// no name at all came back.
func (y *yahooMovers) LargeCapMovers(ctx context.Context, n int) (gainers, losers []marketdata.LargeCapMover, err error) {
	if len(y.universe) == 0 {
		return nil, nil, errors.New("market movers: empty large-cap universe")
	}
	logger := y.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, nil, err
	}
	day := func(ts int64) string { return time.Unix(ts, 0).In(ny).Format("2006-01-02") }

	var rows []marketdata.LargeCapMover
	failed, chunks, received, disagreed := 0, 0, 0, 0
	var lastErr error
	for start := 0; start < len(y.universe); start += yahoochart.SparkMaxSymbols {
		chunk := y.universe[start:min(start+yahoochart.SparkMaxSymbols, len(y.universe))]
		symbols := make([]string, len(chunk))
		for i, c := range chunk {
			symbols[i] = c.Symbol
		}
		chunks++
		oneDay, err := y.spark.Spark(ctx, symbols, "1d")
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		fiveDay, err := y.spark.Spark(ctx, symbols, "5d")
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		for _, c := range chunk {
			a, okA := oneDay[c.Symbol]
			b, okB := fiveDay[c.Symbol]
			if !okA || !okB || len(a.Closes) == 0 || len(b.Closes) < 2 {
				continue
			}
			received++
			price, ts := a.Closes[len(a.Closes)-1], a.Timestamps[len(a.Timestamps)-1]
			lastB := len(b.Closes) - 1
			prev := a.ChartPreviousClose
			if prev <= 0 || day(b.Timestamps[lastB]) != day(ts) ||
				!near(b.Closes[lastB], price) || !near(b.Closes[lastB-1], prev) {
				disagreed++
				continue
			}
			rows = append(rows, marketdata.LargeCapMover{
				Symbol: c.Symbol, Name: c.Name, Price: price,
				ChangePct: (price/prev - 1) * 100, MarketCap: c.MarketCap, Timestamp: ts,
			})
		}
	}
	logger.Info("market_movers_quotes", "requested", len(y.universe), "received", received,
		"kept", len(rows), "disagreed", disagreed, "failed_chunks", failed)
	if len(rows) == 0 {
		return nil, nil, errors.Join(fmt.Errorf("market movers: no usable quotes (%d of %d chunks failed, %d disagreed)", failed, chunks, disagreed), lastErr)
	}
	gainers, losers = rankMovers(rows, n)
	return gainers, losers, nil
}

// near is whether a and b agree within prevCloseTolerance or prevCloseCents.
func near(a, b float64) bool {
	return b > 0 && math.Abs(a-b) <= max(prevCloseTolerance*b, prevCloseCents)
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
