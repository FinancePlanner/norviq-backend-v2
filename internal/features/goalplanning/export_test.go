package goalplanning

import (
	"context"

	"norviq-api/internal/server"
)

// RunDailyJob is one run of the daily job, with f and pub in place of what the
// environment gives it.
func RunDailyJob(ctx context.Context, d *server.Deps, f Feature, pub Publisher) error {
	svc, err := f.service(d)
	if err != nil {
		return err
	}
	return (&dailyRunner{svc: svc, pub: pub}).runOnce(ctx)
}
