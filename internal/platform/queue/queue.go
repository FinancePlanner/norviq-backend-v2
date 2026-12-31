// Package queue runs background jobs on River, the Postgres job queue
// (github.com/riverqueue/river).
//
// A job is a row in river_job, so it survives a restart and is tried again
// when it fails. That is what it has over the loops in features.AllJobs, which
// suit work that may simply be done at the next tick.
package queue

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// maxWorkers is how many jobs one process works at a time. They share the pool
// with the requests.
const maxWorkers = 2

// pingTimeout is how long Start waits for the database to answer.
const pingTimeout = 5 * time.Second

// Job is one kind of background work: its workers and when it runs.
//
// Stop cancels a running job's context. The worker must then return the
// context's error, wrapped or not: River puts the job back without counting
// the attempt. A worker that returns nil has completed its job.
//
// River cancels a worker after one minute unless its Timeout says otherwise.
type Job interface {
	// Name is the V2_JOBS name.
	Name() string
	// Add registers the job's workers.
	Add(workers *river.Workers) error
	// Periodic returns what to insert on a schedule, or nil. The schedules live
	// in the leading process and start anew with each leader, so with every
	// deploy. A job that must run once a period therefore needs RunOnStart, and
	// UniqueOpts.ByPeriod to not run twice. River deletes completed jobs after
	// 24 hours, and a longer ByPeriod does not see them after that.
	Periodic() []*river.PeriodicJob
}

// Queue is the running River client. Without jobs there is none.
type Queue struct {
	client *river.Client[pgx.Tx]
}

// Start works the jobs until Stop. The end of ctx ends the wait for the
// database, and after that nothing. To hear of new jobs River takes one
// connection out of the pool for good: it comes on top of the pool's maximum,
// and only Stop closes it, not pool.Close. Without jobs Start does nothing, and
// the database is not touched.
func Start(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, jobs []Job) (*Queue, error) {
	if len(jobs) == 0 {
		return &Queue{}, nil
	}
	workers := river.NewWorkers()
	var periodic []*river.PeriodicJob
	for _, job := range jobs {
		if err := job.Add(workers); err != nil {
			return nil, fmt.Errorf("queue: job %s: %w", job.Name(), err)
		}
		periodic = append(periodic, job.Periodic()...)
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Logger:       log,
		PeriodicJobs: periodic,
		Queues:       map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: maxWorkers}},
		Workers:      workers,
	})
	if err != nil {
		return nil, fmt.Errorf("queue: %w", err)
	}
	// River's own first ping has no deadline, because the client runs on the
	// context it starts with.
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return nil, fmt.Errorf("queue: database: %w", err)
	}
	// Canceling the start context would cancel the jobs in a way that River
	// counts as a failed attempt.
	if err := client.Start(context.WithoutCancel(ctx)); err != nil {
		return nil, fmt.Errorf("queue: start: %w", err)
	}
	return &Queue{client: client}, nil
}

// Stop cancels the running jobs and returns once they have ended and their
// state is stored, or with ctx's error when that takes too long. A job cut off
// that way stays "running" until River's leader rescues it, an hour after it
// began. Call it before the pool closes.
func (q *Queue) Stop(ctx context.Context) error {
	if q.client == nil {
		return nil
	}
	return q.client.StopAndCancel(ctx)
}
