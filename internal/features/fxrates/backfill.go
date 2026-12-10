package fxrates

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"norviq-api/internal/store/fxdb"
)

// Backfill loads ECB fixings over [from, to] for every supported currency (same
// set and logging as the daily tick) and returns how many rows were new.
// failed lists currencies whose fetch failed (network or non-404 HTTP error);
// a currency ECB does not publish is not a failure. Re-running is harmless:
// existing rows are kept.
func Backfill(ctx context.Context, db fxdb.DBTX, client *http.Client, baseURL string, from, to time.Time, logger *slog.Logger) (int, []string, error) {
	q := fxdb.New(db)
	currencies, err := currenciesToFetch(ctx, q, logger)
	if err != nil {
		return 0, nil, err
	}
	inserted := 0
	var failed []string
	for _, c := range currencies {
		if ctx.Err() != nil {
			return inserted, failed, ctx.Err()
		}
		n, didFail, err := fetchAndStore(ctx, q, client, baseURL, c, from, to, logger)
		inserted += n
		if err != nil {
			return inserted, failed, err
		}
		if didFail {
			failed = append(failed, c)
		}
	}
	logger.Info("fx backfill", "currencies", len(currencies), "inserted", inserted, "failed", failed, "from", from.Format(time.DateOnly), "to", to.Format(time.DateOnly))
	return inserted, failed, nil
}
