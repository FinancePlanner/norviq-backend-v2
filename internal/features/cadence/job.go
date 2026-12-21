package cadence

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/config"
	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/store/marketdatadb"

	"github.com/jackc/pgx/v5"
)

// ZonesJobLockName is the advisory-lock name of the zones job.
const ZonesJobLockName = "cadence_zones_job"

const (
	defaultZonesInterval = 21600
	minZonesInterval     = 3600
	zonesHistoryYears    = 21
)

// ZonesJobSettings are the zones job's environment variables.
type ZonesJobSettings struct {
	Enabled         string `env:"CADENCE_ENABLED"`
	IntervalSeconds string `env:"CADENCE_ZONES_INTERVAL_SECONDS"`
	// UserAllowlist limits the routes to these user IDs; see parseAllowlist.
	UserAllowlist string `env:"CADENCE_USER_ALLOWLIST"`
	// HistorySource is the history job's setting (market.ParseHistorySource):
	// both jobs must cover the same symbols.
	HistorySource string `env:"CADENCE_HISTORY_SOURCE"`
	// ZoneLens leads the monthly zone; see ParseLens.
	ZoneLens string `env:"CADENCE_ZONE_LENS"`
}

// FundamentalsSource reports the multiples of the valuation lens.
// *marketdata.Service satisfies it.
type FundamentalsSource interface {
	BasicFinancials(ctx context.Context, symbol string) (marketdata.BasicFinancialsResponse, error)
}

// ComputeOptions are the inputs of ComputeSymbol besides the stored history.
type ComputeOptions struct {
	// Growth serves the fundamentals guard; nil leaves the guard unchecked.
	Growth *marketdata.Service
	// Fundamentals serves the valuation lens; nil leaves every zone on trend.
	Fundamentals FundamentalsSource
	// Instruments says which symbols are funds (ETF, mutual fund, index),
	// which stay on trend and skip the guard. nil, a failure or an unknown
	// type means not a fund: without two valid multiples a symbol falls
	// back to trend anyway.
	// A failure with no type on file also skips the growth lookup and
	// leaves the guard unchecked: the symbol may be a fund.
	Instruments marketdata.InstrumentSource
	Rules       RuleSet
}

// fundamentalsPause spaces the calls of a sweep: the provider allows 60 a
// minute and the rest of the app uses the same key.
const fundamentalsPause = 1500 * time.Millisecond

// pacedFundamentals serves a sweep. Figures stored within their TTL cost
// nothing; a fetch waits its turn. Once the provider answers that it is rate
// limited, the rest of the sweep uses only what is stored, however old.
type pacedFundamentals struct {
	svc     *marketdata.Service
	last    time.Time
	limited error
}

func (p *pacedFundamentals) BasicFinancials(ctx context.Context, symbol string) (marketdata.BasicFinancialsResponse, error) {
	stored, fresh, ok, err := p.svc.CachedBasicFinancials(ctx, symbol)
	if err != nil || fresh {
		return stored, err
	}
	err = p.limited
	if err == nil {
		if waitErr := p.wait(ctx); waitErr != nil {
			return marketdata.BasicFinancialsResponse{}, waitErr
		}
		resp, fetchErr := p.svc.RefreshBasicFinancials(ctx, symbol)
		if fetchErr == nil {
			return resp, nil
		}
		if _, limited := marketdata.AsRateLimited(fetchErr); limited {
			p.limited = fetchErr
		}
		err = fetchErr
	}
	if ok {
		return stored, nil
	}
	return marketdata.BasicFinancialsResponse{}, err
}

// wait keeps fetches fundamentalsPause apart, and gives up when ctx ends.
func (p *pacedFundamentals) wait(ctx context.Context) error {
	if pause := fundamentalsPause - time.Since(p.last); !p.last.IsZero() && pause > 0 {
		timer := time.NewTimer(pause)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	p.last = time.Now()
	return nil
}

// ZonesJob computes the contribution zone of every market.IngestionSymbols
// symbol and stores it in cadence_zones. It is a no-op unless
// CADENCE_ENABLED is true.
type ZonesJob struct {
	// Service overrides the shared market data service (tests).
	Service *marketdata.Service
	// InitialDelay defaults to 60s.
	InitialDelay time.Duration
}

// Name implements features.Job.
func (ZonesJob) Name() string { return "cadence_zones" }

// Run implements features.Job.
func (j ZonesJob) Run(ctx context.Context, d *server.Deps) {
	s, err := config.Load[ZonesJobSettings]()
	if err != nil {
		d.Logger.Error("cadence_zones config", "error", err)
		return
	}
	if !config.Bool(s.Enabled, false) {
		return
	}
	interval := defaultZonesInterval
	if n, err := strconv.Atoi(strings.TrimSpace(s.IntervalSeconds)); err == nil {
		interval = n
	}
	interval = max(interval, minZonesInterval)
	svc := j.Service
	if svc == nil {
		if svc, err = market.SharedService(d); err != nil {
			d.Logger.Error("cadence_zones service", "error", err)
			return
		}
	}
	delay := j.InitialDelay
	if delay == 0 {
		delay = 60 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		joblock.RunAsLeaderWithSession(ctx, d.DB, d.LockSession, d.Logger, ZonesJobLockName, func(ctx context.Context) {
			sweep(ctx, d, svc, time.Now())
		})
		timer.Reset(time.Duration(interval) * time.Second)
	}
}

// sweep is one pass over every symbol; a failing symbol is logged and skipped.
//
// Growth for the fundamentals guard comes from FMP, whose daily cap is small.
// It is looked up only for symbols users follow, and never when the history
// source is Yahoo alone; the guard of the others stays unchecked.
func sweep(ctx context.Context, d *server.Deps, svc *marketdata.Service, now time.Time) {
	s, err := config.Load[ZonesJobSettings]()
	if err != nil {
		d.Logger.Warn("cadence_zones config", "error", err)
		return
	}
	// The history job warns about an unknown value.
	source, _ := market.ParseHistorySource(s.HistorySource)
	symbols, err := market.IngestionSymbols(ctx, marketdatadb.New(d.DB), true, source)
	if err != nil {
		d.Logger.Warn("cadence_zones symbols failed", "error", err)
		return
	}
	lens, ok := ParseLens(s.ZoneLens)
	if !ok {
		d.Logger.Warn("cadence_zones unknown CADENCE_ZONE_LENS, using trend", "value", s.ZoneLens)
	}
	paced := &pacedFundamentals{svc: svc}
	instruments := &cachedInstruments{q: cadencedb.New(d.DB), src: svc.Instruments, now: now}
	var fundamentals FundamentalsSource
	if lens == LensValuation {
		fundamentals = paced
	}
	var valuation, trend, skipped, fundamentalsFailed, failed, funds, typesUnknown, typesFailed int
	for _, sym := range symbols {
		if ctx.Err() != nil {
			return
		}
		growth := svc
		if sym.LargeCapOnly || source == market.SourceYahoo {
			growth = nil
		}
		res, err := computeSymbol(ctx, d, ComputeOptions{Growth: growth, Fundamentals: fundamentals, Instruments: instruments, Rules: RulesFor(lens)}, sym.Symbol, now)
		if res.fundamentalsFailed {
			fundamentalsFailed++
		}
		if res.fund {
			funds++
		}
		if res.typeUnknown {
			typesUnknown++
		}
		if res.typeFailed {
			typesFailed++
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return // shutting down, not a failure of this symbol
		case err != nil:
			failed++
			d.Logger.Warn("cadence_zones failed", "symbol", sym.Symbol, "error", err)
		case res.basis == LensValuation:
			valuation++
		case res.basis == LensTrend:
			trend++
		default:
			skipped++
		}
	}
	if instruments.refused != nil {
		d.Logger.Warn("cadence_zones instrument types refused, used stored types for the rest", "error", instruments.refused)
	}
	if paced.limited != nil {
		d.Logger.Warn("cadence_zones fundamentals rate limited, used stored figures for the rest", "error", paced.limited)
	}
	if lens == LensTrend {
		// Symbols this sweep skipped, or that nobody follows any more, would
		// go on serving the zone valuation gave them.
		n, err := cadencedb.New(d.DB).DeleteLeftoverValuationZones(ctx)
		if err != nil {
			d.Logger.Warn("cadence_zones leftover valuation zones not removed", "error", err)
		} else if n > 0 {
			d.Logger.Info("cadence_zones leftover valuation zones removed", "rows", n)
		}
	}
	d.Logger.Info("cadence_zones swept", "lens", lens, "valuation", valuation, "trend", trend,
		"skipped", skipped, "fundamentals_failed", fundamentalsFailed, "failed", failed,
		"funds", funds, "types_unknown", typesUnknown, "types_failed", typesFailed)
}

// computed is what computeSymbol did: basis is the lens of the newest monthly
// row, empty when nothing was stored.
type computed struct {
	basis              Lens
	fundamentalsFailed bool
	// fund, typeUnknown and typeFailed report the instrument lookup: a fund
	// by the provider's type, a provider that knows no type, or a lookup
	// that failed with no type on file.
	fund, typeUnknown, typeFailed bool
}

// ComputeSymbol recomputes every timeframe of one symbol and stores it in one
// transaction. The fundamentals guard applies to the newest confirmed reading
// and the newest reading (the forming one) of each timeframe, the two rows the
// API serves; every other row is stored uncapped, so a row that stopped being
// one of them loses its guard on the next run. Periods stored but no
// longer computed (the 21 year window slid forward, or the history became
// shorter for any reason) are deleted.
//
// A symbol whose stored history is not verified by the ingestion job's anchor
// is skipped with its zone rows left as they are: during a split the history
// can mix pre and post split closes, which reads as a crash. It returns nil.
// A growth lookup that fails leaves the guard unchecked; it never fails the
// symbol. A fundamentals lookup that fails leaves the zones on trend.
//
// With the valuation lens, a monthly row whose month has a valuation reading
// takes its zone, percentile and sample count from it, and the guard caps that
// zone. The price trend stays in trend, distance, trend_zone and
// trend_percentile. Every other row is led by the trend.
//
// A served row led by the trend also stores the price where each zone starts
// (price_levels); a valuation-led one has them in valuation_detail.
func ComputeSymbol(ctx context.Context, d *server.Deps, o ComputeOptions, symbol string, now time.Time) error {
	_, err := computeSymbol(ctx, d, o, symbol, now)
	return err
}

func computeSymbol(ctx context.Context, d *server.Deps, o ComputeOptions, symbol string, now time.Time) (computed, error) {
	var res computed
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	today := utcDay(now)
	closes, err := marketdatadb.New(d.DB).MarketPriceBarCloses(ctx, marketdatadb.MarketPriceBarClosesParams{
		InstrumentKey: symbol,
		FromDate:      today.AddDate(-zonesHistoryYears, 0, 0),
		ToDate:        today,
	})
	if err != nil {
		return res, err
	}
	if reason := historyInconsistent(ctx, marketdatadb.New(d.DB), symbol, closes); reason != "" {
		d.Logger.Warn("cadence_zones skipped: history inconsistent", "symbol", symbol, "reason", reason)
		return res, nil
	}
	bars := make([]Bar, len(closes))
	for i, c := range closes {
		bars[i] = Bar{Date: c.Date, Close: c.AdjustedClose}
	}
	isETF := false
	if o.Instruments != nil {
		typ, err := o.Instruments.InstrumentType(ctx, symbol)
		switch {
		case err != nil && ctx.Err() != nil:
			return res, ctx.Err()
		case errors.Is(err, errTypeUnverified):
			// The sweep logs the refusal once.
			res.typeFailed = true
		case err != nil:
			d.Logger.Warn("cadence_zones instrument type failed", "symbol", symbol, "error", err)
			res.typeFailed = typ == ""
		}
		isETF = isFundType(typ)
		res.fund, res.typeUnknown = isETF, typ == "" && !res.typeFailed
	}
	valuations := map[time.Time]Valuation{}
	if o.Rules.Lens == LensValuation && o.Fundamentals != nil && !isETF && len(bars) > 0 {
		basic, err := o.Fundamentals.BasicFinancials(ctx, symbol)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.fundamentalsFailed = true
			d.Logger.Warn("cadence_zones fundamentals unavailable", "symbol", symbol, "error", err)
		}
		for _, v := range ComputeValuation(bars, ratiosFrom(basic), o.Rules, now) {
			valuations[v.PeriodEnd] = v
		}
	}
	readings := map[Timeframe][]Reading{}
	hasReadings := false
	for _, tf := range AllTimeframes() {
		readings[tf] = Compute(bars, tf, o.Rules, now)
		// Nothing to judge when neither the newest reading nor the newest
		// confirmed one has a trend or a valuation. A gap in the history can leave the
		// newest reading insufficient while the confirmed one before it is
		// a real zone that the API still serves.
		rs := readings[tf]
		judgeable := func(r Reading) bool {
			return r.Zone != ZoneInsufficient || (tf == TimeframeMonth && valuations[r.PeriodEnd].Percentile != nil)
		}
		if len(rs) > 0 && judgeable(rs[len(rs)-1]) {
			hasReadings = true
		}
		for i := len(rs) - 1; i >= 0; i-- {
			if rs[i].Confirmed {
				if judgeable(rs[i]) {
					hasReadings = true
				}
				break
			}
		}
	}

	var reason string
	var checked bool
	if hasReadings {
		growth := o.Growth
		if res.typeFailed {
			// It may be a fund, which has no growth figures: asking would
			// spend a provider call to learn nothing. The guard stays
			// unchecked until the type is known.
			growth = nil
		}
		reason, checked = guardFor(ctx, d, growth, symbol, isETF)
	}

	err = pgx.BeginFunc(ctx, d.DB, func(tx pgx.Tx) error {
		q := cadencedb.New(tx)
		for _, tf := range AllTimeframes() {
			rs := readings[tf]
			keep := make([]time.Time, 0, len(rs))
			// The guard verdict covers the two rows the API reads: the newest
			// confirmed reading and the newest reading (the forming one).
			newestConfirmed := -1
			for i := range rs {
				if rs[i].Confirmed {
					newestConfirmed = i
				}
			}
			for i := range rs {
				r := &rs[i]
				keep = append(keep, r.PeriodEnd)
				p := zoneParams(symbol, r, o.Rules.Version)
				served := i == len(rs)-1 || i == newestConfirmed
				if tf == TimeframeMonth {
					if v, ok := valuations[r.PeriodEnd]; ok {
						if err := leadWithValuation(&p, v, o.Rules, served); err != nil {
							return err
						}
					}
					if i == len(rs)-1 {
						res.basis = Lens(p.Basis)
					}
				}
				if served && p.Basis == string(LensTrend) {
					if p.PriceLevels, err = trendLevelsJSON(*r, o.Rules); err != nil {
						return err
					}
				}
				if served {
					p.CappedZone = string(Capped(Zone(p.Zone), reason))
					p.GuardChecked = checked
					if reason != "" {
						p.GuardReason = &reason
					}
				}
				if err := q.UpsertZone(ctx, p); err != nil {
					return err
				}
			}
			if err := q.DeleteZonesNotIn(ctx, cadencedb.DeleteZonesNotInParams{
				Symbol: symbol, Timeframe: string(tf), Keep: keep,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

// ratiosFrom reads the quarterly multiples of a fundamentals response.
func ratiosFrom(basic marketdata.BasicFinancialsResponse) map[Metric][]Ratio {
	keys := map[Metric]string{MetricPE: "peTTM", MetricPS: "psTTM", MetricPFCF: "pfcfTTM", MetricEVEBITDA: "evEbitdaTTM"}
	out := map[Metric][]Ratio{}
	for metric, key := range keys {
		for _, p := range basic.Series["quarterly"][key] {
			end, err := time.Parse(dateLayout, p.Period)
			if err != nil {
				continue
			}
			out[metric] = append(out[metric], Ratio{QuarterEnd: end, Value: p.Value})
		}
	}
	return out
}

// leadWithValuation puts a valuation reading on a monthly row. Without a
// percentile the row stays on trend, but a served row still says why, unless
// no multiple has anything to show.
func leadWithValuation(p *cadencedb.UpsertZoneParams, v Valuation, r RuleSet, served bool) error {
	if served && v.hasMultiples() {
		detail, err := json.Marshal(valuationDTO(v, r, p.Close))
		if err != nil {
			return err
		}
		p.ValuationDetail = detail
	}
	if v.Percentile == nil {
		return nil
	}
	zone := string(v.Zone)
	p.ValuationZone, p.ValuationPercentile = &zone, v.Percentile
	p.Basis, p.Zone, p.CappedZone, p.Percentile = string(LensValuation), zone, zone, v.Percentile
	p.SampleCount = int32(v.sampleCount()) //nolint:gosec // at most 120 months
	// A multiple can have its 60 months before the trend has: the zone is
	// then the valuation's, ranked on a full window and not capped.
	p.ShortHistory = false
	// The touched zone is a distance from the trend.
	p.TouchZone = nil
	return nil
}

// historyInconsistent returns why the stored closes cannot be trusted, or "".
// The ingestion job keeps an anchor, the close of its newest completed day
// as the provider reported it. A stored close that is missing or differs from
// it by more than the job's tolerance means the history is half rewritten
// (a split) or was never verified.
func historyInconsistent(ctx context.Context, q *marketdatadb.Queries, symbol string, closes []marketdatadb.MarketPriceBarClosesRow) string {
	anchors, err := q.MarketHistoryAnchor(ctx, symbol)
	if err != nil {
		return "anchor lookup failed: " + err.Error()
	}
	if len(anchors) == 0 {
		return "no anchor"
	}
	key := marketdata.FormatDateOnly(anchors[0].AnchorDate)
	for _, c := range closes {
		if marketdata.FormatDateOnly(c.Date) != key {
			continue
		}
		stored := map[string]float64{key: anchors[0].AnchorClose}
		if market.HistoryDiverged(stored, map[string]float64{key: c.AdjustedClose}) {
			return "anchor close differs from stored close"
		}
		return ""
	}
	return "no stored bar on anchor date"
}

func zoneParams(symbol string, r *Reading, ruleVersion int) cadencedb.UpsertZoneParams {
	p := cadencedb.UpsertZoneParams{
		Symbol:      symbol,
		Timeframe:   string(r.Timeframe),
		PeriodEnd:   r.PeriodEnd,
		AsOf:        r.AsOf,
		Close:       r.Close,
		Trend:       r.Trend,
		Distance:    r.Distance,
		Percentile:  r.Percentile,
		SampleCount: int32(r.SampleCount), //nolint:gosec // a sample count is far below int32 range
		Zone:        string(r.Zone),
		CappedZone:  string(r.Zone),
		Confirmed:   r.Confirmed,
		RuleVersion: int32(ruleVersion), //nolint:gosec // a rule version is a small constant

		Basis:           string(LensTrend),
		TrendPercentile: r.Percentile,

		ShortHistory:  r.ShortHistory,
		HistoryMonths: int32(r.HistoryMonths), //nolint:gosec // at most 21 years of months
	}
	trendZone := string(r.Zone)
	p.TrendZone = &trendZone
	if r.TouchZone != nil {
		z := string(*r.TouchZone)
		p.TouchZone = &z
	}
	return p
}

// trendLevelsJSON is the stored form of a trend reading's price levels, nil
// when the reading is unranked.
func trendLevelsJSON(r Reading, rules RuleSet) ([]byte, error) {
	l := r.PriceLevels(rules)
	if l == (PriceLevels{}) {
		return nil, nil
	}
	return json.Marshal(PriceLevelsDTO(l))
}

// guardFor evaluates the fundamentals guard from the newest annual growth
// row. A provider that is missing, failing or silent yields ("", false).
func guardFor(ctx context.Context, d *server.Deps, svc *marketdata.Service, symbol string, isETF bool) (reason string, checked bool) {
	f := Fundamentals{IsETF: isETF}
	if !isETF {
		f.RevenueGrowth, f.FreeCashFlowGrowth = annualGrowth(ctx, d, svc, symbol)
	}
	return FundamentalsGuard(f)
}

// annualGrowth returns revenue and free cash flow growth of the newest
// annual row, nil for a figure that is absent or not a finite number.
func annualGrowth(ctx context.Context, d *server.Deps, svc *marketdata.Service, symbol string) (rev, fcf *float64) {
	if svc == nil {
		return nil, nil
	}
	limit, period := 5, "FY"
	rows, err := svc.FinancialGrowth(ctx, symbol, &limit, &period)
	if err != nil {
		d.Logger.Warn("cadence_zones growth unavailable", "symbol", symbol, "error", err)
		return nil, nil
	}
	var best *marketdata.FinancialGrowthResponse
	for i := range rows {
		if p := rows[i].Period; p != nil && !strings.EqualFold(*p, "FY") {
			continue
		}
		if best == nil || rows[i].Date > best.Date {
			best = &rows[i]
		}
	}
	if best == nil {
		return nil, nil
	}
	return finite(best.RevenueGrowth), finite(best.FreeCashFlowGrowth)
}

func finite(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}
