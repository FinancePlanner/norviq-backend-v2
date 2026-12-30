package marketshare

import (
	"context"
	"errors"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/server"
	"norviq-api/internal/store/marketsharedb"
)

const (
	// RefreshJobName is the job's V2_JOBS name; the lock has the same one.
	RefreshJobName = "market_comparisons"

	defaultRefreshDelay    = 3 * time.Minute
	defaultRefreshInterval = 15 * time.Minute
	// defaultRefreshPause is between two comparisons. Each asks the market data
	// provider up to nine questions, out of the 60 a minute that all users share.
	defaultRefreshPause = 30 * time.Second
	refreshesPerTick    = 20
	// viewedWithin is how long after its last visitor a comparison is kept
	// current. A later visitor sees the old figures, with their date, and
	// brings it back.
	viewedWithin = 30 * 24 * time.Hour
)

// RefreshJob reads the figures of public comparisons again after each trading
// day: the prices, and with them whatever the companies have reported since.
type RefreshJob struct {
	Feature Feature
	// InitialDelay, Interval and Pause override the defaults (tests).
	InitialDelay, Interval, Pause time.Duration
}

// Name implements features.Job.
func (RefreshJob) Name() string { return RefreshJobName }

// Run implements features.Job.
func (j RefreshJob) Run(ctx context.Context, d *server.Deps) {
	src, err := j.Feature.sources(d)
	if err != nil {
		d.Logger.Error("market_comparisons setup", "error", err)
		return
	}
	now := j.Feature.Now
	if now == nil {
		now = time.Now
	}
	logos := newLogos(j.Feature.LogoTransport, newStore(d), d.Logger)
	pause := orDefault(j.Pause, defaultRefreshPause)
	timer := time.NewTimer(orDefault(j.InitialDelay, defaultRefreshDelay))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		next := orDefault(j.Interval, defaultRefreshInterval)
		joblock.RunAsLeaderWithSession(ctx, d.DB, d.LockSession, d.Logger, RefreshJobName, func(ctx context.Context) {
			if refreshComparisons(ctx, d, src, logos, now, pause) {
				next = pause
			}
		})
		timer.Reset(next)
	}
}

func orDefault(v, otherwise time.Duration) time.Duration {
	if v <= 0 {
		return otherwise
	}
	return v
}

// inSession reports that prices are moving, or have not settled yet.
func inSession(now time.Time) bool {
	ny := now.In(newYork())
	day := ny.Format(time.DateOnly)
	opens := time.Date(ny.Year(), ny.Month(), ny.Day(), 9, 30, 0, 0, ny.Location())
	return marketbrief.NYSETradingDay(day) && !ny.Before(opens) && day != lastSession(now)
}

// refreshComparisons reads the comparisons again that do not have the closing
// prices of the last finished trading day. One that fails keeps its figures,
// which carry their date. more says that others may be waiting.
func refreshComparisons(ctx context.Context, d *server.Deps, src sources, logos *logos, now func() time.Time, pause time.Duration) (more bool) {
	q := marketsharedb.New(d.DB)
	done, failed := 0, 0
	for i := range refreshesPerTick {
		if i > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(pause):
			}
		}
		at := now()
		if inSession(at) {
			return false
		}
		last, err := time.Parse(time.DateOnly, lastSession(at))
		if err != nil {
			d.Logger.Error("market_comparisons", "error", err)
			return false
		}
		due, err := q.TakeStaleComparison(ctx, marketsharedb.TakeStaleComparisonParams{
			Now: at, ViewedSince: at.Add(-viewedWithin), Session: last,
		})
		if err != nil {
			if ctx.Err() == nil {
				d.Logger.Error("market_comparisons", "error", err)
			}
			return false
		}
		more = len(due) > 0
		if !more {
			break
		}
		if err := refreshComparison(ctx, d, src, logos, due[0], now); err != nil {
			if ctx.Err() != nil {
				return false // shutting down, not a failure of the providers
			}
			failed++
			d.Logger.Warn("market_comparisons not refreshed", "symbols", due[0], "error", err)
			continue
		}
		done++
	}
	if done+failed > 0 {
		d.Logger.Info("market_comparisons ok", "refreshed", done, "failed", failed)
	}
	return more
}

func refreshComparison(ctx context.Context, d *server.Deps, src sources, logos *logos, key string, now func() time.Time) error {
	symbols, err := parseSymbols(key)
	if err != nil {
		return errors.New("a stored comparison has a bad address")
	}
	ctx, cancel := context.WithTimeout(ctx, comparisonTimeout)
	defer cancel()
	data, err := src.compare(ctx, symbols, now)
	if err != nil {
		return err
	}
	// The public page draws only the logos that are kept already.
	logos.all(ctx, data.columns, logos.get)
	return saveComparison(ctx, d.DB, symbols, data, now())
}
