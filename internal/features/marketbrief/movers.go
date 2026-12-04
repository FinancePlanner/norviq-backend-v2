package marketbrief

import (
	"context"
	"log/slog"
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

// facts is the movers block of FACTS.
func (m *sessionMovers) facts() *FactMovers {
	side := func(rows []marketdata.LargeCapMover) []FactMover {
		out := make([]FactMover, 0, len(rows))
		for _, r := range rows {
			out = append(out, FactMover{Symbol: r.Symbol, Name: r.Name, Price: round2(r.Price), ChangePercent: round2(r.ChangePct)})
		}
		return out
	}
	return &FactMovers{Gainers: side(m.gainers), Losers: side(m.losers)}
}

// edition is the edition's movers block; CatalystItem is left unset.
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
