package yahoochart

import (
	"context"
	"encoding/json"
	"fmt"
)

// InstrumentType is what Yahoo calls the symbol: "EQUITY", "ETF",
// "MUTUALFUND", "INDEX", "CRYPTOCURRENCY", "FUTURE" and so on. A symbol Yahoo
// does not know, or an answer without the field, is ("", nil). A refusal
// (429, Yahoo's own 999, a server error) is an error.
func (c *Client) InstrumentType(ctx context.Context, symbol string) (string, error) {
	u := c.BaseURL + EncodeSymbol(ChartSymbol(symbol)) + "?range=5d&interval=1d"
	body, err := c.getChecked(ctx, u, requestTimeout)
	if err != nil || len(body) == 0 {
		return "", err
	}
	var r struct {
		Chart struct {
			Result []struct {
				Meta struct {
					InstrumentType string `json:"instrumentType"`
				} `json:"meta"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("yahoochart: instrument type of %s: %w", symbol, err)
	}
	if len(r.Chart.Result) == 0 {
		return "", nil
	}
	return r.Chart.Result[0].Meta.InstrumentType, nil
}
