package marketbrief

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"norviq-api/internal/platform/marketdata"
)

const (
	// moversPerSide is how many gainers and how many losers the Close
	// edition lists.
	moversPerSide = 5
	// moversTimeout bounds the movers fetch: it must never hold up the brief.
	moversTimeout = 10 * time.Second
	// moversUniverse is the edition's id for the ranked universe.
	moversUniverse = "us_large_cap"
)

// MissingMovers is the EditionQuality.Missing key of the movers block.
const MissingMovers = "movers"

// MoversSource ranks the US large caps by the session's % change.
type MoversSource interface {
	LargeCapMovers(ctx context.Context, n int) (gainers, losers []marketdata.LargeCapMover, err error)
}

// sessionMovers are the day's movers that passed the trading-date check.
type sessionMovers struct{ gainers, losers []marketdata.LargeCapMover }

// fetchMovers returns nil and "" when off or not the evening slot; nil and a
// Reason* when the block must be missing; the movers otherwise. It never
// fails the brief.
func (g *LLMGenerator) fetchMovers(ctx context.Context, due Due, sessions []MarketSession) (*sessionMovers, string) {
	if g.Movers == nil || due.Slot != SlotEvening {
		return nil, ""
	}
	for _, s := range sessions {
		if s.Market == "nyse" && s.Status == SessionClosed {
			return nil, ReasonHoliday
		}
	}
	logger := g.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithTimeout(ctx, moversTimeout)
	defer cancel()
	gainers, losers, err := g.Movers.LargeCapMovers(ctx, moversPerSide)
	if err != nil {
		logger.Warn("market_brief_movers_failed", "error", err.Error())
		return nil, ReasonUnavailable
	}
	if len(gainers)+len(losers) == 0 {
		logger.Warn("market_brief_movers_failed", "error", "movers source returned no rows")
		return nil, ReasonUnavailable
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		logger.Warn("market_brief_movers_failed", "error", err.Error())
		return nil, ReasonUnavailable
	}
	today := func(rows []marketdata.LargeCapMover) []marketdata.LargeCapMover {
		var kept []marketdata.LargeCapMover
		for _, m := range rows {
			if time.Unix(m.Timestamp, 0).In(ny).Format("2006-01-02") == due.TradingDate {
				kept = append(kept, m)
			}
		}
		return kept
	}
	out := &sessionMovers{gainers: today(gainers), losers: today(losers)}
	if len(out.gainers)+len(out.losers) == 0 {
		return nil, ReasonPreviousSession
	}
	return out, ""
}

// facts is the movers block of FACTS. Symbols use the dot spelling a model
// copies into tickers ("BRK.B", not FMP's "BRK-B"), which isTicker accepts;
// the edition keeps FMP's symbol and the join normalises both sides.
func (m *sessionMovers) facts() *FactMovers {
	side := func(rows []marketdata.LargeCapMover) []FactMover {
		out := make([]FactMover, 0, len(rows))
		for _, r := range rows {
			out = append(out, FactMover{Symbol: catalystTicker(r.Symbol), Name: r.Name, Price: round2(r.Price), ChangePercent: round2(r.ChangePct)})
		}
		return out
	}
	return &FactMovers{Gainers: side(m.gainers), Losers: side(m.losers)}
}

// edition is the edition's movers block; CatalystItem is set by linkCatalysts.
func (m *sessionMovers) edition() *EditionMovers {
	var newest int64
	side := func(rows []marketdata.LargeCapMover) []EditionMover {
		out := make([]EditionMover, 0, len(rows))
		for _, r := range rows {
			newest = max(newest, r.Timestamp)
			out = append(out, EditionMover{Symbol: r.Symbol, Name: r.Name, Price: roundTo(r.Price, 2), ChangePct: roundTo(r.ChangePct, 2)})
		}
		return out
	}
	gainers, losers := side(m.gainers), side(m.losers)
	return &EditionMovers{
		Universe: moversUniverse, AsOf: formatISOSeconds(time.Unix(newest, 0)),
		Gainers: gainers, Losers: losers,
	}
}

// catalystTicker is the spelling the join compares: upper-case, no "$", and
// "." for the class separator ("BRK-B" and "BRK.B" are one name).
func catalystTicker(s string) string {
	return strings.ReplaceAll(strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "$", "")), "-", ".")
}

// linkCatalysts sets each mover's CatalystItem to the first item that lists
// its ticker and cites a verified source (web search or headline). Items
// are the English narrative's; pt-PT items share their indexes.
func linkCatalysts(m *EditionMovers, items []NarrativeItem, sources []EditionSource) {
	if m == nil {
		return
	}
	verified := map[string]bool{}
	for _, s := range sources {
		if s.Via != SourceViaWebSearch && s.Via != SourceViaHeadline {
			continue
		}
		if key, ok := canonicalSourceURL(s.URL); ok {
			verified[key] = true
		}
	}
	link := func(rows []EditionMover) {
		for i := range rows {
			symbol := catalystTicker(rows[i].Symbol)
			for idx, it := range items {
				if it.SourceURL == nil {
					continue
				}
				if key, ok := canonicalSourceURL(*it.SourceURL); !ok || !verified[key] {
					continue
				}
				for _, t := range it.Tickers {
					if catalystTicker(t) == symbol {
						n := idx
						rows[i].CatalystItem = &n
						break
					}
				}
				if rows[i].CatalystItem != nil {
					break
				}
			}
		}
	}
	link(m.Gainers)
	link(m.Losers)
}
