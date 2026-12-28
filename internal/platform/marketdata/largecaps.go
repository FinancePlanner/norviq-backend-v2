package marketdata

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"norviq-api/internal/platform/yahoochart"
)

// usLargeCapsJSON is the fixed US large-cap universe behind the brief's
// movers and the market overview heatmap: the 150 largest US-domiciled S&P
// 500 companies by market cap, one share class each, in Yahoo's spelling
// ("BRK-B"), with their GICS sector. It is a fixed list because our FMP plan
// answers 402 on /stable/company-screener and on multi-symbol quotes.
// Regenerate it every quarter or so (scripts/gen-us-large-caps.py); the
// file records its asOf date.
//
//go:embed us_large_caps.json
var usLargeCapsJSON []byte

// LargeCap is one row of the universe. MarketCap (USD) sizes heatmap tiles
// and breaks movers ties.
type LargeCap struct {
	Symbol    string  `json:"symbol"`
	Name      string  `json:"name"`
	Sector    string  `json:"sector"`
	MarketCap float64 `json:"marketCap"`
}

type largeCapsFile struct {
	AsOf   string     `json:"asOf"`
	Source string     `json:"source"`
	Rows   []LargeCap `json:"rows"`
}

var (
	largeCapsOnce sync.Once
	largeCaps     []LargeCap
	largeCapsErr  error
)

// USLargeCaps is the embedded universe, biggest first. An empty or broken
// file is an error, so nothing is wired without one.
func USLargeCaps() ([]LargeCap, error) {
	largeCapsOnce.Do(func() { largeCaps, largeCapsErr = parseLargeCaps(usLargeCapsJSON) })
	return largeCaps, largeCapsErr
}

func parseLargeCaps(data []byte) ([]LargeCap, error) {
	var f largeCapsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if len(f.Rows) == 0 {
		return nil, errors.New("us large-cap universe is empty")
	}
	return f.Rows, nil
}

// SparkSource is Yahoo's spark endpoint (yahoochart.Client).
type SparkSource interface {
	Spark(ctx context.Context, symbols []string, rng string) (map[string]yahoochart.SparkSeries, error)
}

// prevCloseTolerance and prevCloseCents are how far apart the two
// previous-close readings, and the two last-close readings, may be and still
// agree: 0.01% or 1.5 cents, whichever is larger (Yahoo rounds one series to
// cents and the other to tenths of a cent).
const (
	prevCloseTolerance = 1e-4
	prevCloseCents     = 0.015
)

// LargeCapSession prices universe for its latest session from Yahoo spark:
// two calls per chunk of yahoochart.SparkMaxSymbols (a 1d and a 5d range),
// sixteen for 150 names. Rows keep the universe's order; Timestamp is the
// session bar's open. logKey names the log line.
//
// A name counts only when two readings of its previous close agree: the 1d
// range's chartPreviousClose and the 5d range's second-to-last close, with
// both ranges ending on the same bar. chartPreviousClose alone has been two
// sessions back (Hang Seng, 2026-11-26), and the 5d series can skip a
// session (NFLX had no 2026-12-08 bar), so a name where they disagree is
// dropped rather than guessed. On an ex-dividend day chartPreviousClose is
// dividend-adjusted and the 5d close is not, so those names drop out too
// (WMT, ADP, CME and WMB on 2026-12-11: 6 of 150). Spark's fullday* fields
// are never read. Chunks that fail are skipped; it errors when no name at
// all came back.
func LargeCapSession(ctx context.Context, spark SparkSource, universe []LargeCap, logger *slog.Logger, logKey string) ([]LargeCapMover, error) {
	rows, _, err := largeCapSession(ctx, spark, universe, logger, logKey)
	return rows, err
}

// largeCapSession is LargeCapSession that also says how many chunks failed,
// for a caller that must not pass a part of the universe off as all of it.
func largeCapSession(ctx context.Context, spark SparkSource, universe []LargeCap, logger *slog.Logger, logKey string) (rows []LargeCapMover, failed int, err error) {
	if spark == nil {
		return nil, 0, errors.New("large caps: no spark source")
	}
	if len(universe) == 0 {
		return nil, 0, errors.New("large caps: empty universe")
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, 0, err
	}
	day := func(ts int64) string { return time.Unix(ts, 0).In(ny).Format("2006-01-02") }

	chunks, received, disagreed := 0, 0, 0
	var lastErr error
	for start := 0; start < len(universe); start += yahoochart.SparkMaxSymbols {
		chunk := universe[start:min(start+yahoochart.SparkMaxSymbols, len(universe))]
		symbols := make([]string, len(chunk))
		for i, c := range chunk {
			symbols[i] = c.Symbol
		}
		chunks++
		oneDay, err := spark.Spark(ctx, symbols, "1d")
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		fiveDay, err := spark.Spark(ctx, symbols, "5d")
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
				!closesAgree(b.Closes[lastB], price) || !closesAgree(b.Closes[lastB-1], prev) {
				disagreed++
				continue
			}
			rows = append(rows, LargeCapMover{
				Symbol: c.Symbol, Name: c.Name, Sector: c.Sector, Price: price,
				ChangePct: (price/prev - 1) * 100, MarketCap: c.MarketCap, Timestamp: ts,
			})
		}
	}
	logger.Info(logKey, "requested", len(universe), "received", received,
		"kept", len(rows), "disagreed", disagreed, "failed_chunks", failed)
	if len(rows) == 0 {
		return nil, failed, errors.Join(fmt.Errorf("large caps: no usable quotes (%d of %d chunks failed, %d disagreed)", failed, chunks, disagreed), lastErr)
	}
	return rows, failed, nil
}

// closesAgree is whether a and b agree within prevCloseTolerance or prevCloseCents.
func closesAgree(a, b float64) bool {
	return b > 0 && math.Abs(a-b) <= max(prevCloseTolerance*b, prevCloseCents)
}
