package fxrates

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"norviq-api/internal/store/fxdb"
)

// Backfill loads ECB fixings over [from, to] for every currency in use (same
// set and logging as the daily tick) and returns how many rows were new.
// Re-running it is harmless: existing rows are kept.
func Backfill(ctx context.Context, db fxdb.DBTX, client *http.Client, baseURL string, from, to time.Time, logger *slog.Logger) (int, error) {
	q := fxdb.New(db)
	currencies, err := currenciesToFetch(ctx, q)
	if err != nil {
		return 0, err
	}
	inserted := 0
	for _, c := range currencies {
		if ctx.Err() != nil {
			return inserted, ctx.Err()
		}
		n, err := fetchAndStore(ctx, q, client, baseURL, c, from, to, logger)
		inserted += n
		if err != nil {
			return inserted, err
		}
	}
	logger.Info("fx backfill", "currencies", len(currencies), "inserted", inserted, "from", from.Format(time.DateOnly), "to", to.Format(time.DateOnly))
	return inserted, nil
}
