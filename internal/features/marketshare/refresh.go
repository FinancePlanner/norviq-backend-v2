package marketshare

import (
	"context"
	"errors"
	"time"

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
	// refreshRetry is the pause after a comparison that could not be read.
	refreshRetry = time.Hour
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
	timer := time.NewTimer(orDefault(j.InitialDelay, defaultRefreshDelay))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		joblock.RunAsLeaderWithSession(ctx, d.DB, d.LockSession, d.Logger, RefreshJobName, func(ctx context.Context) {
			refreshComparisons(ctx, d, src, now, orDefault(j.Pause, defaultRefreshPause))
		})
		timer.Reset(orDefault(j.Interval, defaultRefreshInterval))
	}
}

func orDefault(v, otherwise time.Duration) time.Duration {
	if v <= 0 {
		return otherwise
	}
	return v
}

// refreshComparisons reads the comparisons again whose prices are from before
// the last finished trading day, the ones opened last first. One that fails
// keeps its figures, which carry their date.
func refreshComparisons(ctx context.Context, d *server.Deps, src sources, now func() time.Time, pause time.Duration) {
	q := marketsharedb.New(d.DB)
	done, failed := 0, 0
	for i := range refreshesPerTick {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
		at := now()
		last, err := time.Parse(time.DateOnly, lastSession(at))
		if err != nil {
			d.Logger.Error("market_comparisons", "error", err)
			return
		}
		due, err := q.TakeStaleComparison(ctx, marketsharedb.TakeStaleComparisonParams{
			Now: at, ViewedSince: at.Add(-viewedWithin), Session: last, TriedBefore: at.Add(-refreshRetry),
		})
		if err != nil {
			if ctx.Err() == nil {
				d.Logger.Error("market_comparisons", "error", err)
			}
			return
		}
		if len(due) == 0 {
			break
		}
		if err := refreshComparison(ctx, d, src, due[0], now); err != nil {
			if ctx.Err() != nil {
				return // shutting down, not a failure of the providers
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
}

func refreshComparison(ctx context.Context, d *server.Deps, src sources, key string, now func() time.Time) error {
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
	return saveComparison(ctx, d.DB, symbols, data, now())
}
