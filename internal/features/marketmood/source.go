package marketmood

import (
	"context"
	"fmt"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
)

// Yahoo's symbols for the price inputs. IEF holds 7 to 10 year Treasuries and
// HYG high-yield corporate bonds.
const (
	symbolSP500      = "^GSPC"
	symbolVIX        = "^VIX"
	symbolTreasuries = "IEF"
	symbolJunk       = "HYG"
)

// historyYears covers the trend warm-up, the rank window and more than a year
// of readings. sparkRange must match it.
const (
	historyYears = 5
	sparkRange   = "5y"
)

// PriceSource is the part of yahoochart.Client the job reads.
type PriceSource interface {
	DailyHistory(ctx context.Context, symbol string, from, to time.Time) (*yahoochart.Series, error)
	marketdata.SparkSource
}

// fetchInputs loads every input. It asks for the four single series first and
// stops when one of them has no bar for session yet, before the larger
// large-cap requests. A failed large-cap chunk is an error: minCaps would
// often still be met, and the breadth of a partial list is not comparable.
func fetchInputs(ctx context.Context, src PriceSource, universe []marketdata.LargeCap, session string, now time.Time) (Inputs, error) {
	var in Inputs
	from := now.AddDate(-historyYears, 0, 0)
	for _, s := range []struct {
		symbol string
		into   *map[string]float64
	}{
		{symbolSP500, &in.SP500},
		{symbolVIX, &in.VIX},
		{symbolTreasuries, &in.Treasuries},
		{symbolJunk, &in.Junk},
	} {
		series, err := src.DailyHistory(ctx, s.symbol, from, now)
		if err != nil {
			return Inputs{}, fmt.Errorf("%s: %w", s.symbol, err)
		}
		if series == nil {
			return Inputs{}, fmt.Errorf("%s: no history", s.symbol)
		}
		closes := make(map[string]float64, len(series.Bars))
		for _, b := range series.Bars {
			closes[b.Date] = b.Close
		}
		if _, ok := closes[session]; !ok {
			return Inputs{}, fmt.Errorf("%s: no close for %s yet", s.symbol, session)
		}
		*s.into = closes
	}
	for start := 0; start < len(universe); start += yahoochart.SparkMaxSymbols {
		chunk := universe[start:min(start+yahoochart.SparkMaxSymbols, len(universe))]
		symbols := make([]string, len(chunk))
		for i, c := range chunk {
			symbols[i] = c.Symbol
		}
		got, err := src.Spark(ctx, symbols, sparkRange)
		if err != nil {
			return Inputs{}, fmt.Errorf("large caps: %w", err)
		}
		for _, sym := range symbols {
			s, ok := got[sym]
			if !ok {
				continue
			}
			closes := make(map[string]float64, len(s.Closes))
			for i, ts := range s.Timestamps {
				closes[time.Unix(ts, 0).In(newYork).Format(time.DateOnly)] = s.Closes[i]
			}
			in.Caps = append(in.Caps, closes)
		}
	}
	return in, nil
}
