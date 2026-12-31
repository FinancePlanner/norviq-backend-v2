package queue_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/queue"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

// patience is how long a test waits for something that must happen. Passing
// runs do not come near it.
const patience = 30 * time.Second

type testArgs struct {
	Name string `json:"name"`
}

func (testArgs) Kind() string { return "queue_test" }

// testJob is a queue.Job that runs work and has the given periodic jobs.
type testJob struct {
	river.WorkerDefaults[testArgs]
	work     func(ctx context.Context, args testArgs) error
	periodic []*river.PeriodicJob
}

func (j *testJob) Name() string                   { return "queue_test" }
func (j *testJob) Add(w *river.Workers) error     { return river.AddWorkerSafely(w, j) }
func (j *testJob) Periodic() []*river.PeriodicJob { return j.periodic }
func (j *testJob) Work(ctx context.Context, job *river.Job[testArgs]) error {
	return j.work(ctx, job.Args)
}

// start starts a queue that t stops at its end, if the test has not.
func start(t *testing.T, ctx context.Context, pool *pgxpool.Pool, jobs ...queue.Job) *queue.Queue {
	t.Helper()
	q, err := queue.Start(ctx, pool, slog.New(slog.DiscardHandler), jobs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, q) })
	return q
}

func stop(t *testing.T, q *queue.Queue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := q.Stop(ctx); err != nil {
		t.Errorf("stop: %v", err)
	}
}

// inserter is a client that adds and reads jobs and never works them.
func inserter(t *testing.T, pool *pgxpool.Pool) *river.Client[pgx.Tx] {
	t.Helper()
	c, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func insert(t *testing.T, c *river.Client[pgx.Tx]) int64 {
	t.Helper()
	res, err := c.Insert(context.Background(), testArgs{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.Job.ID
}

func job(t *testing.T, c *river.Client[pgx.Tx], id int64) *rivertype.JobRow {
	t.Helper()
	row, err := c.JobGet(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func wait(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(patience):
		t.Fatalf("waited %v for %s", patience, what)
	}
}

// Without jobs the queue must not need the database at all: there is no pool
// here to touch.
func TestStartWithoutJobs(t *testing.T) {
	q, err := queue.Start(context.Background(), nil, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	if q == nil {
		t.Fatal("no queue")
	}
	// Stop has nothing to wait for, so it does not notice that its time is up.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

// Two jobs with the same kind of arguments are a mistake that Start reports.
func TestStartNamesTheJobItCannotAdd(t *testing.T) {
	_, err := queue.Start(context.Background(), nil, slog.New(slog.DiscardHandler), []queue.Job{&testJob{}, &testJob{}})
	if err == nil || !strings.Contains(err.Error(), "queue_test") {
		t.Fatalf("error %v, want one that names the job", err)
	}
}

func TestJobRuns(t *testing.T) {
	pool := testutil.DB(t)
	ran := make(chan struct{}, 1)
	q := start(t, context.Background(), pool, &testJob{work: func(context.Context, testArgs) error {
		ran <- struct{}{}
		return nil
	}})
	client := inserter(t, pool)
	id := insert(t, client)
	wait(t, "the job to run", ran)
	// Stop waits until the result is stored.
	stop(t, q)
	if row := job(t, client, id); row.State != rivertype.JobStateCompleted {
		t.Fatalf("job is %s, want completed", row.State)
	}
}

// SIGTERM cancels the context the process started with, while requests may
// still finish for a while. Only Stop cancels the jobs.
func TestCanceledStartContextDoesNotEndTheJobs(t *testing.T) {
	pool := testutil.DB(t)
	started, release, ended := make(chan struct{}, 1), make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start(t, ctx, pool, &testJob{work: func(ctx context.Context, _ testArgs) error {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		err := ctx.Err()
		ended <- err
		return err
	}})
	insert(t, inserter(t, pool))
	wait(t, "the job to start", started)
	// If the job's context came from ctx, it is canceled once cancel returns.
	cancel()
	close(release)
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("the job's context: %v", err)
		}
	case <-time.After(patience):
		t.Fatalf("waited %v for the job to end", patience)
	}
}

// A SIGTERM while the database does not answer ends the start.
func TestStartStopsWaitingForTheDatabase(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q, err := queue.Start(ctx, testutil.DB(t), slog.New(slog.DiscardHandler), []queue.Job{&testJob{}})
	if q != nil {
		stop(t, q)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want context canceled", err)
	}
}

func TestStopCancelsAndKeepsTheJob(t *testing.T) {
	pool := testutil.DB(t)
	client := inserter(t, pool)

	started := make(chan struct{}, 1)
	first := start(t, context.Background(), pool, &testJob{work: func(ctx context.Context, _ testArgs) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}})
	id := insert(t, client)
	wait(t, "the job to start", started)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := first.Stop(ctx); err != nil {
		t.Fatalf("stop within 5 s: %v", err)
	}
	// Ready for the next process at once, and the attempt was not used up.
	row := job(t, client, id)
	if row.State != rivertype.JobStateAvailable || row.Attempt != 0 || len(row.Errors) != 0 {
		t.Fatalf("job is %s after %d attempts with errors %v, want available, 0 and none", row.State, row.Attempt, row.Errors)
	}

	again := make(chan struct{}, 1)
	second := start(t, context.Background(), pool, &testJob{work: func(context.Context, testArgs) error {
		again <- struct{}{}
		return nil
	}})
	wait(t, "the job to run again", again)
	stop(t, second)
	if row := job(t, client, id); row.State != rivertype.JobStateCompleted {
		t.Fatalf("job is %s after the second run, want completed", row.State)
	}
}

// A worker that ignores its context holds Stop only until Stop's deadline.
func TestStopGivesUpOnAWorkerThatIgnoresIt(t *testing.T) {
	pool := testutil.DB(t)
	client := inserter(t, pool)
	started, block := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	q := start(t, context.Background(), pool, &testJob{work: func(context.Context, testArgs) error {
		started <- struct{}{}
		<-block
		return nil
	}})
	t.Cleanup(release) // before the cleanup that stops q
	id := insert(t, client)
	wait(t, "the job to start", started)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := q.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop with a stuck worker: %v, want deadline exceeded", err)
	}
	if row := job(t, client, id); row.State != rivertype.JobStateRunning {
		t.Fatalf("job is %s while its worker is stuck, want running", row.State)
	}

	release()
	stop(t, q)
	if row := job(t, client, id); row.State != rivertype.JobStateCompleted {
		t.Fatalf("job is %s after its worker returned, want completed", row.State)
	}
}

// Two processes overlap in every rollout. Only the leader adds periodic jobs,
// but when it stops the other one takes over and starts its schedules anew, so
// the period has to be in the job's unique options too.
func TestPeriodicInsertsOnce(t *testing.T) {
	pool := testutil.DB(t)
	const period = 1000 * time.Hour
	onStart := func(name string, unique river.UniqueOpts) *river.PeriodicJob {
		return river.NewPeriodicJob(river.PeriodicInterval(period), func() (river.JobArgs, *river.InsertOpts) {
			return testArgs{Name: name}, &river.InsertOpts{UniqueOpts: unique}
		}, &river.PeriodicJobOpts{RunOnStart: true})
	}
	// River adds both in one transaction. "leading" has no unique options, so
	// each new leader's one runs, and then "periodic" has been tried as well.
	leading := make(chan struct{}, 2)
	job := &testJob{
		work: func(_ context.Context, args testArgs) error {
			if args.Name == "leading" {
				leading <- struct{}{}
			}
			return nil
		},
		periodic: []*river.PeriodicJob{
			onStart("periodic", river.UniqueOpts{ByArgs: true, ByPeriod: period}),
			onStart("leading", river.UniqueOpts{}),
		},
	}

	first := start(t, context.Background(), pool, job)
	wait(t, "the first queue to lead", leading)
	second := start(t, context.Background(), pool, job)
	stop(t, first)
	wait(t, "the second queue to take over", leading)
	stop(t, second)

	var jobs int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM river_job WHERE args->>'name' = 'periodic'`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 1 {
		t.Fatalf("%d jobs for one period, want 1", jobs)
	}
}
