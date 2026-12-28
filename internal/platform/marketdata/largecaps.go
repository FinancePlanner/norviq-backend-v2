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

// closeTolerance is how far apart, as a fraction, two readings of the previous
// close and of the last price may be and still agree. Below agreeCents they
// always do: Yahoo rounds one series to cents and the other to tenths of a cent.
type closeTolerance struct{ prev, last float64 }

const agreeCents = 0.015

var (
	// sessionTolerance is for a closed market, when the readings match.
	sessionTolerance = closeTolerance{prev: 1e-4, last: 1e-4}
	// liveTolerance is for prices shown while the market is open. Then the
	// official previous close and the previous daily bar differ by up to 0.15%
	// for many NYSE names (2026-12-28: sessionTolerance dropped 81 of 150; one
	// was over 0.15%, and it was ex-dividend), and the last price moves between
	// the two calls. A previous close that is wrong but within the limit moves the day's
	// change by a quarter of a point at most.
	liveTolerance = closeTolerance{prev: 2.5e-3, last: 1e-2}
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
	p, err := priceLargeCaps(ctx, spark, universe, logger, logKey)
	if err != nil {
		return nil, err
	}
	if len(p.agreed) == 0 {
		return nil, fmt.Errorf("large caps: no usable quotes (%d disagreed)", len(p.live))
	}
	return p.agreed, nil
}

// pricedLargeCaps is one reading of the universe.
type pricedLargeCaps struct {
	// agreed holds the names within sessionTolerance, live those within
	// liveTolerance: agreed and more.
	agreed, live []LargeCapMover
	// failed is how many chunks Yahoo did not answer for.
	failed int
}

// best is agreed, unless that lost over a tenth of the names, as it does while
// the market is open. After the close the wider limit would only let in names
// that went ex-dividend, whose change it can turn from a loss into a gain.
func (p pricedLargeCaps) best() []LargeCapMover {
	if 10*len(p.agreed) >= 9*len(p.live) {
		return p.agreed
	}
	return p.live
}

// priceLargeCaps reads universe as LargeCapSession describes. It errors when no
// name at all is within liveTolerance.
func priceLargeCaps(ctx context.Context, spark SparkSource, universe []LargeCap, logger *slog.Logger, logKey string) (out pricedLargeCaps, err error) {
	if spark == nil {
		return out, errors.New("large caps: no spark source")
	}
	if len(universe) == 0 {
		return out, errors.New("large caps: empty universe")
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		return out, err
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
			out.failed++
			lastErr = err
			continue
		}
		fiveDay, err := spark.Spark(ctx, symbols, "5d")
		if err != nil {
			out.failed++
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
				!liveTolerance.agree(b.Closes[lastB], price, b.Closes[lastB-1], prev) {
				disagreed++
				continue
			}
			row := LargeCapMover{
				Symbol: c.Symbol, Name: c.Name, Sector: c.Sector, Price: price,
				ChangePct: (price/prev - 1) * 100, MarketCap: c.MarketCap, Timestamp: ts,
			}
			out.live = append(out.live, row)
			if sessionTolerance.agree(b.Closes[lastB], price, b.Closes[lastB-1], prev) {
				out.agreed = append(out.agreed, row)
			}
		}
	}
	logger.Info(logKey, "requested", len(universe), "received", received,
		"agreed", len(out.agreed), "live", len(out.live), "disagreed", disagreed, "failed_chunks", out.failed)
	if len(out.live) == 0 {
		return out, errors.Join(fmt.Errorf("large caps: no usable quotes (%d of %d chunks failed, %d disagreed)", out.failed, chunks, disagreed), lastErr)
	}
	return out, nil
}

// agree is whether both pairs of readings, last price and previous close, are
// within the tolerance.
func (tol closeTolerance) agree(lastA, lastB, prevA, prevB float64) bool {
	return closesAgree(lastA, lastB, tol.last) && closesAgree(prevA, prevB, tol.prev)
}

// closesAgree is whether a and b are within the fraction tol of each other, or
// within agreeCents.
func closesAgree(a, b, tol float64) bool {
	return b > 0 && math.Abs(a-b) <= max(tol*b, agreeCents)
}
