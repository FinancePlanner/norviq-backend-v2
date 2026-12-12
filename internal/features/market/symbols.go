package market

import (
	"context"
	"sort"
	"strings"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/marketdatadb"
)

// HistorySource is CADENCE_HISTORY_SOURCE: where the history job gets daily
// bars.
type HistorySource string

const (
	// SourceFMP is the primary provider, then FMP. The default.
	SourceFMP HistorySource = "fmp"
	// SourceFMPThenYahoo adds Yahoo for symbols the FMP path has no bars for.
	SourceFMPThenYahoo HistorySource = "fmp_then_yahoo"
	// SourceYahoo uses Yahoo only. The environment then spends no FMP or
	// Finnhub request on history or on Cadence's growth guard.
	SourceYahoo HistorySource = "yahoo"
)

// ParseHistorySource reads CADENCE_HISTORY_SOURCE. ok is false for a value it
// does not know, which falls back to SourceFMP.
func ParseHistorySource(raw string) (source HistorySource, ok bool) {
	switch s := HistorySource(strings.ToLower(strings.TrimSpace(raw))); s {
	case SourceFMP, SourceFMPThenYahoo, SourceYahoo:
		return s, true
	case "":
		return SourceFMP, true
	}
	return SourceFMP, false
}

// IngestionSymbol is one symbol the history and zones jobs cover.
type IngestionSymbol struct {
	Symbol string
	// LargeCapOnly means no user row refers to the symbol: it is here for the
	// large-cap list alone.
	LargeCapOnly bool
}

// IngestionSymbols is the symbol set of the history and zones jobs: what users
// hold (and, with Cadence on, watch or buy regularly), then the US large caps,
// each group sorted. The large caps join only with Cadence on and a source
// that includes Yahoo, because FMP's daily cap cannot carry them.
//
// A user's symbol is kept as written, because every reader looks bars up by
// that spelling: a user's BRK-B has its own history beside the large cap BRK.B.
func IngestionSymbols(ctx context.Context, q *marketdatadb.Queries, cadence bool, source HistorySource) ([]IngestionSymbol, error) {
	raw, err := q.HistoryIngestionSymbols(ctx, cadence)
	if err != nil {
		return nil, err
	}
	large := map[string]bool{}
	if cadence && source != SourceFMP {
		caps, err := marketdata.USLargeCaps()
		if err != nil {
			return nil, err
		}
		for _, c := range caps {
			large[dotShareClass(c.Symbol)] = true
		}
	}
	held := map[string]bool{}
	for _, s := range raw {
		held[s] = true
	}
	out := make([]IngestionSymbol, 0, len(held)+len(large))
	for s := range held {
		out = append(out, IngestionSymbol{Symbol: s})
	}
	for s := range large {
		if !held[s] {
			out = append(out, IngestionSymbol{Symbol: s, LargeCapOnly: true})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LargeCapOnly != out[j].LargeCapOnly {
			return !out[i].LargeCapOnly
		}
		return out[i].Symbol < out[j].Symbol
	})
	return out, nil
}

// dotShareClass turns Yahoo's share class dash into the app's dot
// ("BRK-B" to "BRK.B").
func dotShareClass(symbol string) string {
	for _, class := range []string{"A", "B"} {
		if base, ok := strings.CutSuffix(symbol, "-"+class); ok && base != "" {
			return base + "." + class
		}
	}
	return symbol
}
