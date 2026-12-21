package yahoochart

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/fx"
)

// dailyTimeout is longer than requestTimeout: thirty years of daily bars is
// about 1 MB.
const dailyTimeout = 20 * time.Second

// StatusError is an HTTP status DailyHistory cannot use. Code 429 means Yahoo
// is throttling this address.
type StatusError struct{ Code int }

func (e *StatusError) Error() string {
	return "yahoochart: daily history answered " + strconv.Itoa(e.Code)
}

// DailyHistory fetches symbol's daily closes from `from` to `to`, oldest
// first. symbol is in the app's spelling (ChartSymbol converts it). Closes are
// adjusted for splits but not for dividends, and are in the currency's major
// unit: London's pence come back as pounds. Currency is nil when Yahoo sends
// none. A symbol Yahoo does not know, or has no bars for, is (nil, nil).
//
// It asks by date range on purpose: range=max answers with monthly bars and
// does not say so in the status.
func (c *Client) DailyHistory(ctx context.Context, symbol string, from, to time.Time) (*Series, error) {
	chartSymbol := ChartSymbol(symbol)
	body, err := c.getDaily(ctx, chartSymbol, from, to)
	if err != nil || body == nil {
		return nil, err
	}
	s, err := ParseSeries(body)
	if err != nil || s == nil {
		return nil, err
	}
	if !strings.EqualFold(s.Symbol, chartSymbol) {
		return nil, fmt.Errorf("yahoochart: asked for %s, got %s", chartSymbol, s.Symbol)
	}
	if g := dataGranularity(body); g != "1d" {
		return nil, fmt.Errorf("yahoochart: %s came back with %q bars, want 1d", chartSymbol, g)
	}
	toMajorUnit(s)
	return s, nil
}

// getDaily is get with the status code checked. A 404 is (nil, nil).
func (c *Client) getDaily(ctx context.Context, chartSymbol string, from, to time.Time) ([]byte, error) {
	u := fmt.Sprintf("%s%s?period1=%d&period2=%d&interval=1d", c.BaseURL, EncodeSymbol(chartSymbol), from.Unix(), to.Unix())
	return c.getChecked(ctx, u, dailyTimeout)
}

// getChecked fetches u with the status code checked: 200 is the body, 404 is
// (nil, nil), anything else a *StatusError.
func (c *Client) getChecked(ctx context.Context, u string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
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
	switch resp.StatusCode {
	case http.StatusOK:
		return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	case http.StatusNotFound:
		return nil, nil
	}
	return nil, &StatusError{Code: resp.StatusCode}
}

// dataGranularity is the bar size Yahoo says it sent, "" when absent.
func dataGranularity(body []byte) string {
	var v struct {
		Chart struct {
			Result []struct {
				Meta struct {
					DataGranularity string `json:"dataGranularity"`
				} `json:"meta"`
			} `json:"result"`
		} `json:"chart"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Chart.Result) == 0 {
		return ""
	}
	return v.Chart.Result[0].Meta.DataGranularity
}

// toMajorUnit converts a series quoted in a minor unit ("GBp") to its ISO
// currency. A currency that is missing or not a code becomes nil.
func toMajorUnit(s *Series) {
	if s.Currency == nil {
		return
	}
	iso, factor, ok := fx.Normalize(*s.Currency)
	if !ok {
		s.Currency = nil
		return
	}
	s.Currency = &iso
	if factor == 1 {
		return
	}
	for i := range s.Bars {
		s.Bars[i].Close *= factor
	}
}

// ChartSymbol is symbol in Yahoo's spelling. Yahoo writes a share class with a
// dash ("BRK-B"); .A and .B are the only suffixes that are classes, every
// other one names an exchange ("VOD.L").
func ChartSymbol(symbol string) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	for _, class := range []string{"A", "B"} {
		if base, ok := strings.CutSuffix(s, "."+class); ok && base != "" {
			return base + "-" + class
		}
	}
	return s
}
