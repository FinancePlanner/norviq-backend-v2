// Package fxrates keeps the fx_daily_rates table fresh from the ECB.
package fxrates

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/server"
	"norviq-api/internal/store/fxdb"
)

// JobName is both the Job name (V2_JOBS) and the advisory-lock name.
const JobName = "fx_ecb_daily"

const (
	tickInterval = 6 * time.Hour
	lookbackDays = 10
	// rateLookbackDays is how far back a valuation looks for the latest fixing
	// (weekends and holidays), so history is loaded that far before the oldest day.
	rateLookbackDays = 7
)

// ECBJob pulls ECB daily reference rates for every currency in use. ECB
// publishes once per TARGET day, so the 6h tick is a retry; inserts are
// idempotent.
type ECBJob struct {
	// BaseURL defaults to fx.ECBBaseURL.
	BaseURL string
	// InitialDelay defaults to 60s.
	InitialDelay time.Duration
}

// Name implements features.Job.
func (ECBJob) Name() string { return JobName }

// Run implements features.Job.
func (j ECBJob) Run(ctx context.Context, d *server.Deps) {
	base := j.BaseURL
	if base == "" {
		base = fx.ECBBaseURL
	}
	delay := j.InitialDelay
	if delay == 0 {
		delay = 60 * time.Second
	}
	client := &http.Client{Timeout: 30 * time.Second}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		joblock.RunAsLeaderWithSession(ctx, d.DB, d.LockSession, d.Logger, JobName, func(ctx context.Context) {
			if _, err := RunECBTick(ctx, d.DB, client, base, time.Now(), d.Logger); err != nil {
				d.Logger.Error("fx_ecb_daily tick failed", "error", err)
			}
		})
		timer.Reset(tickInterval)
	}
}

// RunECBTick fetches the last ten days of EUR/<c> fixings for each distinct
// currency in use and stores new rows. A currency with no stored rate on or
// before the oldest portfolio snapshot day is fetched from a week before that
// day instead, so history for a newly used currency fills in on its own. A
// currency that fails or that ECB does not publish is logged and skipped; only
// a failure to list currencies or a database write error is returned.
func RunECBTick(ctx context.Context, db fxdb.DBTX, client *http.Client, baseURL string, now time.Time, logger *slog.Logger) (int, error) {
	q := fxdb.New(db)
	currencies, err := currenciesToFetch(ctx, q)
	if err != nil {
		return 0, err
	}
	oldest, hasOldest, err := oldestSnapshotDay(ctx, q)
	if err != nil {
		return 0, err
	}

	recent := now.AddDate(0, 0, -lookbackDays)
	inserted := 0
	for _, c := range currencies {
		if ctx.Err() != nil {
			return inserted, ctx.Err()
		}
		from := recent
		if hasOldest {
			_, known, err := ratesOnOrBefore(ctx, q, c, oldest)
			if err != nil {
				return inserted, err
			}
			if !known {
				from = oldest.AddDate(0, 0, -rateLookbackDays)
			}
		}
		n, _, err := fetchAndStore(ctx, q, client, baseURL, c, from, now, logger)
		inserted += n
		if err != nil {
			return inserted, err
		}
	}
	logger.Info("fx_ecb_daily tick", "currencies", len(currencies), "inserted", inserted)
	return inserted, nil
}

// currenciesToFetch is the sorted set of ECB codes to fetch: every currency in
// use, normalised (GBp -> GBP), without EUR, deduplicated.
func currenciesToFetch(ctx context.Context, q *fxdb.Queries) ([]string, error) {
	raw, err := q.CurrenciesInUse(ctx)
	if err != nil {
		return nil, err
	}
	set := map[string]struct{}{}
	for _, c := range raw {
		iso, _, ok := fx.Normalize(c)
		if !ok || iso == "EUR" {
			continue
		}
		set[iso] = struct{}{}
	}
	currencies := make([]string, 0, len(set))
	for c := range set {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	return currencies, nil
}

// fetchAndStore fetches c over [from, to] and stores new rows, logging a
// currency that fails, is dropped or is not published. Only a database error is
// returned. failed is true when the fetch itself failed (not a 404 or empty
// answer), for callers that must tell that apart from "nothing new".
func fetchAndStore(ctx context.Context, q *fxdb.Queries, client *http.Client, baseURL, c string, from, to time.Time, logger *slog.Logger) (inserted int, failed bool, err error) {
	rates, err := fx.FetchECB(ctx, client, baseURL, c, from, to)
	if err != nil {
		var se *fx.StatusError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			// A 404 for a currency we already hold rows for means ECB
			// dropped it: warn. One never published (e.g. TWD) is unsupported.
			latest, known, kerr := ratesOnOrBefore(ctx, q, c, to)
			if kerr != nil {
				return 0, false, kerr
			}
			if known {
				logger.Warn("fx_ecb_daily no new fixings", "currency", c, "latest", latest, "status", se.Status)
			} else {
				logger.Info("fx_ecb_daily unsupported currency", "currency", c)
			}
			return 0, false, nil
		}
		logger.Warn("fx_ecb_daily fetch failed", "currency", c, "error", err)
		return 0, true, nil
	}
	if len(rates) == 0 {
		// A currency we already hold rows for that suddenly returns none
		// means the fixings stopped (or the format changed): say so loudly.
		// One never published at all (e.g. TWD) is just unsupported.
		latest, known, kerr := ratesOnOrBefore(ctx, q, c, to)
		if kerr != nil {
			return 0, false, kerr
		}
		if known {
			logger.Warn("fx_ecb_daily no new fixings", "currency", c, "latest", latest)
		} else {
			logger.Info("fx_ecb_daily unsupported currency", "currency", c)
		}
		return 0, false, nil
	}
	for _, r := range rates {
		n, err := q.InsertECBRate(ctx, fxdb.InsertECBRateParams{Date: r.Date, Quote: c, Rate: r.Rate})
		if err != nil {
			return inserted, false, err
		}
		inserted += int(n)
	}
	return inserted, false, nil
}

// oldestSnapshotDay returns the earliest portfolio_value_snapshots.captured_on,
// and false when there are no snapshots.
func oldestSnapshotDay(ctx context.Context, q *fxdb.Queries) (time.Time, bool, error) {
	v, err := q.OldestSnapshotDay(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	day, ok := v.(time.Time) // min() is NULL when there are no snapshots
	return day, ok, nil
}

// ratesOnOrBefore reports whether we already hold any ECB rate for c on or
// before day, and the date of the latest one.
func ratesOnOrBefore(ctx context.Context, q *fxdb.Queries, c string, day time.Time) (time.Time, bool, error) {
	rows, err := q.RatesOnOrBefore(ctx, fxdb.RatesOnOrBeforeParams{
		Quotes: []string{c}, Day: day, FromDay: time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		return time.Time{}, false, err
	}
	if len(rows) == 0 {
		return time.Time{}, false, nil
	}
	return rows[0].Date, true, nil
}
