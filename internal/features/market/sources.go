package market

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"norviq-api/internal/config"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"
	"norviq-api/internal/store/marketdatadb"

	"github.com/jackc/pgx/v5"
)

const (
	// providerFMP is the FMP path: the primary provider, then FMP.
	providerFMP   = "fmp"
	providerYahoo = marketdata.ProviderYahoo

	defaultYahooPause = 2 * time.Second
	// historyYears is how far back a full history goes.
	historyYears = 30
	// minRebuildShare is the least share of the stored bars that a rebuild must
	// bring. Less reads as a cut-off answer.
	minRebuildShare = 0.9
	// statusYahooDenied is Yahoo's own code for a blocked client.
	statusYahooDenied = 999
)

// Why a symbol got no update; the values of the "reason" log field.
const (
	reasonRateLimited = "rate_limited" // the provider refuses us for now
	reasonNotCovered  = "not_covered"  // our plan lacks the symbol (402)
	reasonNoData      = "no_data"      // the provider has no bars for it
	reasonSourceOff   = "source_off"   // its source is switched off
	reasonFailed      = "failed"
)

// errNoBars means a provider answered without any bar for the symbol.
var errNoBars = errors.New("provider returned no bars")

// decision is where one symbol's update comes from.
type decision struct {
	// primary is the source to ask, "" for none; fallback is asked when
	// primary yields no bars.
	primary, fallback string
	// rebuild replaces the whole stored history instead of extending it.
	rebuild bool
}

// route keeps every symbol on the source that built its history, because two
// providers' closes mixed in one series read as price moves. pinned is the
// provider of the stored history, "" when there is none to trust; every name
// but Yahoo's means the FMP path.
func route(source HistorySource, pinned string, largeCapOnly bool) decision {
	onYahoo := pinned == providerYahoo
	switch source {
	case SourceYahoo:
		return decision{primary: providerYahoo, rebuild: !onYahoo}
	case SourceFMPThenYahoo:
		switch {
		case onYahoo:
			return decision{primary: providerYahoo}
		case pinned != "":
			return decision{primary: providerFMP}
		case largeCapOnly:
			return decision{primary: providerYahoo, rebuild: true}
		}
		return decision{primary: providerFMP, fallback: providerYahoo}
	case SourceFMP:
	}
	if onYahoo {
		return decision{}
	}
	return decision{primary: providerFMP}
}

// Sweep is one pass over IngestionSymbols. A symbol that fails is logged with
// its reason and skipped; a provider that refuses us is not asked again in
// this sweep, while the others carry on.
func Sweep(ctx context.Context, d *server.Deps, svc *marketdata.Service) {
	s, err := newSweeper(d, svc)
	if err != nil {
		d.Logger.Warn("scenario_history_ingestion failed", "error", err)
		return
	}
	symbols, anchored, err := s.symbols(ctx)
	if err != nil {
		d.Logger.Warn("scenario_history_ingestion failed", "error", err)
		return
	}
	counts := map[string]int{}
	updated, skipped := 0, 0
	for _, sym := range symbols {
		if ctx.Err() != nil {
			return
		}
		source, err := s.update(ctx, sym, anchored[sym.Symbol])
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			updated++
			continue
		}
		reason := skipReason(err)
		counts[reason]++
		skipped++
		d.Logger.Warn("scenario_history_ingestion skipped", "symbol", sym.Symbol, "source", source, "reason", reason, "error", err)
	}
	attrs := []any{"source", string(s.source), "updated", updated}
	for _, reason := range []string{reasonNoData, reasonNotCovered, reasonRateLimited, reasonSourceOff, reasonFailed} {
		attrs = append(attrs, reason, counts[reason])
	}
	level := slog.LevelInfo
	if skipped > 0 {
		level = slog.LevelWarn
	}
	d.Logger.Log(ctx, level, "scenario_history_ingestion sweep done", attrs...)
}

// sweeper is the state of one sweep.
type sweeper struct {
	d       *server.Deps
	q       *marketdatadb.Queries
	svc     *marketdata.Service
	cadence bool
	source  HistorySource
	pause   time.Duration
	now     time.Time
	// refused holds the error of each source that refused us in this sweep.
	refused map[string]error
	// yahooAsked is set after the first Yahoo request: the next ones wait.
	yahooAsked bool
}

func newSweeper(d *server.Deps, svc *marketdata.Service) (*sweeper, error) {
	cfg, err := config.Load[HistoryJobSettings]()
	if err != nil {
		return nil, err
	}
	source, ok := ParseHistorySource(cfg.HistorySource)
	if !ok {
		d.Logger.Warn("unknown CADENCE_HISTORY_SOURCE, using fmp", "value", cfg.HistorySource)
	}
	pause := defaultYahooPause
	if ms, ok := parseInt(cfg.YahooPauseMS); ok && ms >= 0 {
		pause = time.Duration(ms) * time.Millisecond
	}
	return &sweeper{
		d: d, q: marketdatadb.New(d.DB), svc: svc,
		cadence: config.Bool(cfg.CadenceEnabled, false), source: source, pause: pause,
		now: time.Now(), refused: map[string]error{},
	}, nil
}

// symbols lists what to update. Symbols with a history come first: they are
// what users see, and one that FMP does not cover spends the daily cap for
// nothing.
func (s *sweeper) symbols(ctx context.Context) ([]IngestionSymbol, map[string]bool, error) {
	symbols, err := IngestionSymbols(ctx, s.q, s.cadence, s.source)
	if err != nil {
		return nil, nil, err
	}
	keys, err := s.q.AnchoredSymbols(ctx)
	if err != nil {
		return nil, nil, err
	}
	anchored := make(map[string]bool, len(keys))
	for _, k := range keys {
		anchored[k] = true
	}
	slices.SortStableFunc(symbols, func(a, b IngestionSymbol) int {
		switch {
		case anchored[a.Symbol] == anchored[b.Symbol]:
			return 0
		case anchored[a.Symbol]:
			return -1
		}
		return 1
	})
	return symbols, anchored, nil
}

// update brings one symbol up to date and reports the last source it asked.
func (s *sweeper) update(ctx context.Context, sym IngestionSymbol, anchored bool) (source string, err error) {
	pinned := ""
	if anchored {
		providers, err := s.q.LatestBarProvider(ctx, sym.Symbol)
		if err != nil {
			return "", err
		}
		if len(providers) > 0 {
			pinned = providers[0]
		}
	}
	dec := route(s.source, pinned, sym.LargeCapOnly)
	if dec.primary == "" {
		return "", errSourceOff
	}
	err = s.ask(ctx, dec.primary, sym.Symbol, dec.rebuild)
	if err == nil || dec.fallback == "" || ctx.Err() != nil {
		return dec.primary, err
	}
	s.d.Logger.Info("scenario_history_ingestion falling back", "symbol", sym.Symbol,
		"from", dec.primary, "to", dec.fallback, "reason", skipReason(err))
	return dec.fallback, s.ask(ctx, dec.fallback, sym.Symbol, true)
}

// ask updates symbol from one source, unless that source refused us earlier in
// this sweep.
func (s *sweeper) ask(ctx context.Context, source, symbol string, rebuild bool) error {
	if err := s.refused[source]; err != nil {
		return err
	}
	var err error
	if source == providerYahoo {
		err = s.ingestYahoo(ctx, symbol, rebuild)
	} else {
		err = ingest(ctx, s.d, s.q, s.svc, symbol, s.now)
	}
	if isRefusal(err) {
		s.refused[source] = err
	}
	return err
}

// ingestYahoo updates symbol from Yahoo. Without rebuild it extends the stored
// history, unless the anchor no longer matches (a split), which rebuilds it.
func (s *sweeper) ingestYahoo(ctx context.Context, symbol string, rebuild bool) error {
	today := marketdata.StartOfDay(s.now)
	full := today.AddDate(-historyYears, 0, 0)
	if !rebuild {
		anchors, err := s.q.MarketHistoryAnchor(ctx, symbol)
		if err != nil {
			return err
		}
		if len(anchors) > 0 {
			anchor := anchors[0]
			// A day early: east of UTC a session starts on the UTC day before.
			series, err := s.fetchYahoo(ctx, symbol, marketdata.StartOfDay(anchor.AnchorDate).AddDate(0, 0, -1))
			if err != nil {
				return err
			}
			if anchorHolds(anchor, series) {
				return s.storeYahoo(ctx, symbol, series, today, false)
			}
			s.d.Logger.Warn("scenario_history_ingestion rebackfill", "symbol", symbol)
		}
	}
	series, err := s.fetchYahoo(ctx, symbol, full)
	if err != nil {
		return err
	}
	return s.storeYahoo(ctx, symbol, series, today, true)
}

// anchorHolds reports whether series has the anchor day at the anchor close.
func anchorHolds(anchor marketdatadb.MarketHistoryAnchorRow, series *yahoochart.Series) bool {
	key := marketdata.FormatDateOnly(anchor.AnchorDate)
	for _, b := range series.Bars {
		if b.Date == key {
			return !HistoryDiverged(map[string]float64{key: anchor.AnchorClose}, map[string]float64{key: b.Close})
		}
	}
	return false
}

// fetchYahoo returns at least one bar or an error.
func (s *sweeper) fetchYahoo(ctx context.Context, symbol string, from time.Time) (*yahoochart.Series, error) {
	if s.svc.Daily == nil {
		return nil, errors.New("yahoo daily history is not configured")
	}
	if s.yahooAsked {
		if err := wait(ctx, s.pause); err != nil {
			return nil, err
		}
	}
	s.yahooAsked = true
	series, err := s.svc.Daily.DailyHistory(ctx, symbol, from, s.now)
	if err != nil {
		return nil, err
	}
	if series == nil || len(series.Bars) == 0 {
		return nil, errNoBars
	}
	// Yahoo quotes London in pence: without a currency a close of 250 could be
	// 2.50 pounds. Only a US listing is surely in USD.
	if series.Currency == nil && !marketdata.IsUSListing(symbol) {
		return nil, errors.New("yahoo sent no currency for a foreign listing")
	}
	return series, nil
}

// storeYahoo writes series and its anchor in one transaction, so readers never
// see half a history. rebuild also drops the bars series does not have: they
// are another provider's, or from before a split. A rebuild that would lose a
// good part of the stored history is refused, because later sweeps only extend
// it and would never bring the rest back.
//
// Like the FMP fallback it fills market_price_bars only. The daily price chart
// reads these bars, and shows Yahoo's only when MARKET_CHART_YAHOO_CLOSES is on.
func (s *sweeper) storeYahoo(ctx context.Context, symbol string, series *yahoochart.Series, today time.Time, rebuild bool) error {
	bars := make([]marketdata.PriceBarResponse, len(series.Bars))
	for i, b := range series.Bars {
		bars[i] = marketdata.PriceBarResponse{Date: b.Date, Open: b.Close, High: b.Close, Low: b.Close, Close: b.Close}
	}
	// Yahoo's own currency wins. fetchYahoo lets a series without one through
	// only for a US listing, so that USD is certain too.
	currency := "USD"
	if series.Currency != nil {
		currency = *series.Currency
	}
	return pgx.BeginFunc(ctx, s.d.DB, func(tx pgx.Tx) error {
		q := marketdatadb.New(tx)
		if rebuild {
			stored, err := q.CountBarsSince(ctx, marketdatadb.CountBarsSinceParams{InstrumentKey: symbol, FromDate: today.AddDate(-historyYears, 0, 0)})
			if err != nil {
				return err
			}
			if float64(len(bars)) < minRebuildShare*float64(stored) {
				return fmt.Errorf("yahoo sent %d bars to replace %d stored ones", len(bars), stored)
			}
			if err := q.DeleteMarketHistoryAnchor(ctx, symbol); err != nil {
				return err
			}
		}
		if err := marketdata.UpsertMarketPriceBars(ctx, q, symbol, currency, providerYahoo, true, bars); err != nil {
			return err
		}
		if rebuild {
			if err := q.DeleteStaleBars(ctx, marketdatadb.DeleteStaleBarsParams{InstrumentKey: symbol, Provider: providerYahoo}); err != nil {
				return err
			}
		}
		return storeAnchor(ctx, q, symbol, bars, today)
	})
}

// wait sleeps for d, or until ctx ends.
func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// errSourceOff means the symbol's history came from a source that is now off.
var errSourceOff = errors.New("the history's source is switched off")

// isRefusal reports an answer that the next symbol would get too: a rate
// limit, or Yahoo blocking this address.
func isRefusal(err error) bool {
	if _, ok := marketdata.AsRateLimited(err); ok {
		return true
	}
	var status *yahoochart.StatusError
	if !errors.As(err, &status) {
		return false
	}
	switch status.Code {
	case http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden, statusYahooDenied:
		return true
	}
	return false
}

func skipReason(err error) string {
	switch {
	case errors.Is(err, errSourceOff):
		return reasonSourceOff
	case errors.Is(err, errNoBars):
		return reasonNoData
	case isRefusal(err):
		return reasonRateLimited
	case marketdata.Status(err) == http.StatusPaymentRequired:
		return reasonNotCovered
	}
	return reasonFailed
}
