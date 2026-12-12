package yahoochart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// SparkMaxSymbols is how many symbols one /v8/finance/spark call takes; Yahoo
// answers 400 for more.
const SparkMaxSymbols = 20

// SparkSeries is one symbol's daily bars from /v8/finance/spark.
//
// Timestamps are each bar's session open (unix seconds) and pair with Closes;
// bars whose close is null are left out. ChartPreviousClose is the close
// before the range's first bar, 0 when absent. Spark's fulldayChange and
// fulldayChangePercent are not read: on 2026-12-11 they disagreed with the
// closes (JPM +0.29% on a day it fell 0.09%).
type SparkSeries struct {
	Symbol             string
	Timestamps         []int64
	Closes             []float64
	ChartPreviousClose float64
}

// Spark fetches daily bars over rng ("1d", "5d", ...) for at most
// SparkMaxSymbols symbols, in one request. A symbol Yahoo does not know is
// absent from the map. A non-200 answer or a body that is not the spark map
// is an error.
func (c *Client) Spark(ctx context.Context, symbols []string, rng string) (map[string]SparkSeries, error) {
	if len(symbols) == 0 {
		return map[string]SparkSeries{}, nil
	}
	if len(symbols) > SparkMaxSymbols {
		return nil, fmt.Errorf("yahoochart: spark takes at most %d symbols, got %d", SparkMaxSymbols, len(symbols))
	}
	encoded := make([]string, len(symbols))
	for i, s := range symbols {
		encoded[i] = EncodeSymbol(s)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	u := c.sparkURL() + "?symbols=" + strings.Join(encoded, ",") + "&range=" + EncodeSymbol(rng) + "&interval=1d"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("yahoochart: spark answered %d", resp.StatusCode)
	}
	return ParseSpark(body)
}

// sparkURL is the spark endpoint next to BaseURL's chart endpoint:
// ".../v8/finance/chart/" becomes ".../v8/finance/spark".
func (c *Client) sparkURL() string {
	base := strings.TrimSuffix(c.BaseURL, "/")
	base = strings.TrimSuffix(base, "/chart")
	return base + "/spark"
}

var errSparkShape = errors.New("yahoochart: spark body is not a symbol map")

// ParseSpark decodes a spark body: an object keyed by symbol. Yahoo's error
// shape ({"spark":{"result":null,"error":{...}}}) is an error.
func ParseSpark(data []byte) (map[string]SparkSeries, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if _, ok := raw["spark"]; ok {
		return nil, errSparkShape
	}
	type entry struct {
		Symbol             *string    `json:"symbol"`
		Timestamp          []int64    `json:"timestamp"`
		Close              []*float64 `json:"close"`
		ChartPreviousClose *float64   `json:"chartPreviousClose"`
	}
	out := make(map[string]SparkSeries, len(raw))
	for key, msg := range raw {
		var e entry
		if err := json.Unmarshal(msg, &e); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", errSparkShape, key, err)
		}
		s := SparkSeries{Symbol: key}
		if e.Symbol != nil && *e.Symbol != "" {
			s.Symbol = *e.Symbol
		}
		if e.ChartPreviousClose != nil && finitePositive(*e.ChartPreviousClose) {
			s.ChartPreviousClose = *e.ChartPreviousClose
		}
		for i, ts := range e.Timestamp {
			if i >= len(e.Close) || e.Close[i] == nil || !finitePositive(*e.Close[i]) {
				continue
			}
			s.Timestamps = append(s.Timestamps, ts)
			s.Closes = append(s.Closes, *e.Close[i])
		}
		out[s.Symbol] = s
	}
	return out, nil
}
