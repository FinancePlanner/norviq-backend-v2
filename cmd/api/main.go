// Command norviq-api is the Norviq API server.
//
//	norviq-api serve [--env production] [--port 8080]
//	norviq-api migrate [--yes] | migrate status
//	norviq-api routes
//	norviq-api fx-backfill --from YYYY-MM-DD [--to YYYY-MM-DD]
//	norviq-api ownership-import --dir /work [--quarters 8] [--force]
//	norviq-api insiders-import --dir /work [--insider-quarters 8] [--other-days 365]
//
// The flags mirror the Vapor binary's so the Helm chart's command and the
// migrate job's `["migrate", "--yes"]` work unchanged.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/features"
	"norviq-api/internal/features/assistant"
	"norviq-api/internal/features/fxrates"
	"norviq-api/internal/features/ownership"
	"norviq-api/internal/middleware"
	"norviq-api/internal/migrate"
	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/platform/metrics"
	"norviq-api/internal/platform/pprof"
	"norviq-api/internal/platform/queue"
	"norviq-api/internal/platform/realtime"
	"norviq-api/internal/server"
	"norviq-api/internal/store"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
)

var gitSHA = "unknown"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "norviq-api:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}

	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	envName := fs.String("env", "", "environment (production, staging, development, testing)")
	port := fs.Int("port", 0, "listen port")
	_ = fs.String("hostname", "0.0.0.0", "accepted for Vapor compatibility; always binds all interfaces")
	fxFrom := fs.String("from", "", "fx-backfill: first day to load, YYYY-MM-DD")
	fxTo := fs.String("to", "", "fx-backfill: last day to load, YYYY-MM-DD (default today, UTC)")
	quarters := fs.Int("quarters", 8, "ownership-import: report periods to load, 2 to 8")
	dir := fs.String("dir", "", "ownership-import, insiders-import: directory for the downloaded files (required)")
	force := fs.Bool("force", false, "ownership-import: import even when nothing is new")
	insiderQuarters := fs.Int("insider-quarters", 8, "insiders-import: quarterly files the first run loads, 1 to 20")
	otherDays := fs.Int("other-days", 365, "insiders-import: days for which the first run keeps trades other than purchases and sales, at least 30")
	yes := fs.Bool("yes", false, "accepted for Vapor compatibility; migrations never prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_ = yes

	var backfillFrom, backfillTo time.Time
	if cmd == "fx-backfill" {
		var err error
		if backfillFrom, backfillTo, err = parseBackfillRange(*fxFrom, *fxTo, time.Now()); err != nil {
			return err
		}
	}

	importOptions := ownership.ImportOptions{Quarters: *quarters, Dir: *dir, Force: *force}
	if cmd == "ownership-import" {
		if err := importOptions.Validate(); err != nil {
			return fmt.Errorf("ownership-import: %w", err)
		}
	}
	insiderOptions := ownership.InsiderOptions{Quarters: *insiderQuarters, Dir: *dir, OtherDays: *otherDays}
	if cmd == "insiders-import" {
		if err := insiderOptions.Validate(); err != nil {
			return fmt.Errorf("insiders-import: %w", err)
		}
	}

	migrateStatus := false
	if cmd == "migrate" {
		var err error
		if migrateStatus, err = parseMigrateArgs(fs.Args()); err != nil {
			return err
		}
	}

	cfg, err := config.Load[config.Base]()
	if err != nil {
		return err
	}
	if *envName != "" {
		cfg.Environment = config.Environment(*envName)
	}
	if *port != 0 {
		cfg.Port = *port
	}
	if cfg.GitSHA == "" {
		cfg.GitSHA = gitSHA
	}
	logger := newLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "serve":
		return serve(ctx, cfg, logger)
	case "migrate":
		return runMigrate(ctx, cfg, logger, migrateStatus)
	case "routes":
		return printRoutes(cfg, logger)
	case "fx-backfill":
		return runFxBackfill(ctx, cfg, logger, backfillFrom, backfillTo)
	case "ownership-import":
		return runOwnershipImport(ctx, cfg, logger, importOptions)
	case "insiders-import":
		return runInsidersImport(ctx, cfg, logger, insiderOptions)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func newLogger(cfg config.Base) *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

func openDB(ctx context.Context, cfg config.Base) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, cfg.Database.DSN())
	if err != nil {
		return nil, err
	}
	// Retry for up to 30 s: on the cluster a fresh pod can get "connection
	// refused" until kube-router has applied the NetworkPolicy for its IP,
	// and failing at once costs a container restart on every rollout.
	pingCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		err := pool.Ping(pingCtx)
		if err == nil {
			return pool, nil
		}
		select {
		case <-pingCtx.Done():
			pool.Close()
			return nil, fmt.Errorf("database: %w", err)
		case <-time.After(time.Second):
		}
	}
}

func openRedis(cfg config.Base, logger *slog.Logger) redis.UniversalClient {
	if cfg.RedisURL == "" {
		logger.Warn("Redis disabled: REDIS_URL not set. IdempotencyMiddleware disabled")
		return nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		logger.Warn("Redis disabled: could not parse REDIS_URL", "error", err)
		return nil
	}
	return redis.NewClient(opts)
}

func buildDeps(ctx context.Context, cfg config.Base, logger *slog.Logger, withDB bool) (*server.Deps, func(), error) {
	d := &server.Deps{Config: cfg, Logger: logger, Health: server.NewHealth()}
	cleanup := func() {}
	if withDB {
		pool, err := openDB(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		d.DB = pool
		d.Queries = store.New(pool)
		cleanup = pool.Close
	}
	d.Redis = openRedis(cfg, logger)
	d.Auth = &auth.Authenticator{Signer: auth.NewSigner(cfg.JWTSecret), Store: auth.PGStore{Q: d.Queries}}
	d.Admin = auth.Admin{
		IDs: cfg.AdminUserIDs(),
		UserExists: func(ctx context.Context, id uuid.UUID) (bool, error) {
			return d.Queries.UserExists(ctx, id)
		},
	}
	d.Limiter = &middleware.Limiter{
		Redis:      d.Redis,
		ClientIP:   middleware.NewClientIP(cfg.TrustedProxyCIDRs, cfg.EdgeClientIPKey),
		Production: cfg.IsProduction(),
		Logger:     logger,
	}
	server.AddCoreHealthChecks(d)
	return d, cleanup, nil
}

// Shutdown budget, measured from SIGTERM. It stays inside 30 seconds, the
// kubelet's default grace period; the chart allows 45, less a 5 second preStop
// sleep. HTTP gets 15 seconds to finish requests, every drain (Telegram turns,
// jobs, detached work) shares what is left until 24 seconds, then the lock
// session and the pool get 2 and 3 seconds to close.
// Past each bound serve logs and moves on rather than being SIGKILLed with
// nothing logged.
const (
	httpShutdownBudget     = 15 * time.Second
	drainDeadline          = 24 * time.Second
	lockSessionCloseBudget = 2 * time.Second
	poolCloseBudget        = 3 * time.Second
)

// queueStopBudget is for the River jobs when the server could not listen: the
// process then ends without the drain.
const queueStopBudget = 5 * time.Second

func serve(ctx context.Context, cfg config.Base, logger *slog.Logger) error {
	d, cleanup, err := buildDeps(ctx, cfg, logger, true)
	if err != nil {
		return err
	}
	// pool.Close waits for every acquired connection; do not let one stuck
	// query hold the process past its grace period.
	defer closeWithin(poolCloseBudget, logger, "database pool", cleanup)

	// Every job lock lives on one extra connection (joblock.Session), so no
	// tick holds a pool connection while its body needs the pool.
	d.LockSession = joblock.NewSession(d.DB)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), lockSessionCloseBudget)
		defer cancel()
		d.LockSession.Close(closeCtx)
	}()

	// lifetime bounds detached work (exports, group fan-out, live achievement
	// checks). It outlives ctx so requests drained by Shutdown can still
	// start that work, and ends once the HTTP server has stopped.
	lifetime, endLifetime := context.WithCancel(context.WithoutCancel(ctx))
	defer endLifetime()

	srv, err := server.New(d, features.All(lifetime))
	if err != nil {
		return err
	}
	// Pool stats are read when Prometheus scrapes, not per request.
	metrics.Shared.SetPoolStats(func() metrics.PoolStats {
		s := d.DB.Stat()
		return metrics.PoolStats{
			AcquireCount:         s.AcquireCount(),
			AcquireDuration:      s.AcquireDuration(),
			AcquiredConns:        s.AcquiredConns(),
			IdleConns:            s.IdleConns(),
			TotalConns:           s.TotalConns(),
			MaxConns:             s.MaxConns(),
			EmptyAcquireCount:    s.EmptyAcquireCount(),
			CanceledAcquireCount: s.CanceledAcquireCount(),
		}
	})
	riverQueue, err := queue.Start(ctx, d.DB, logger, features.QueueJobs(d))
	if err != nil {
		return err
	}
	jobs := features.StartJobs(ctx, d)
	pprof.Start(ctx, cfg.PprofAddr, logger)

	httpServer := newHTTPServer(cfg.Port, srv.Handler)
	// Open realtime streams end with the process (RealtimeBus shutdown):
	// Shutdown does not wait for hijacked or long-lived SSE responses.
	httpServer.RegisterOnShutdown(realtime.FinishAll)
	errCh := make(chan error, 1)
	go func() {
		// gomaxprocs is what the runtime took from the container's CPU limit. The
		// two variables are logged because either can override it.
		procs := runtime.GOMAXPROCS(0) //nolint:forbidigo // 0 reads the value, it sets nothing
		logger.Info("listening", "port", cfg.Port, "env", cfg.Environment,
			"gomaxprocs", procs, "gomaxprocs_env", os.Getenv("GOMAXPROCS"), "godebug_env", os.Getenv("GODEBUG"))
		errCh <- httpServer.ListenAndServe()
	}()

	var shutdownStart time.Time
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			stopCtx, cancel := context.WithTimeout(context.Background(), queueStopBudget)
			defer cancel()
			stopQueue(stopCtx, riverQueue, logger)
			return err
		}
		shutdownStart = time.Now()
	case <-ctx.Done():
		shutdownStart = time.Now()
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithDeadline(context.Background(), shutdownStart.Add(httpShutdownBudget))
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("shutdown", "error", err)
		}
	}
	// Jobs (ctx) and detached work (lifetime) are both canceled now,
	// TelegramTurnDrain cancels the bot turns and riverQueue.Stop the River
	// jobs. They share one deadline to return before the pool closes; the
	// shutdown hooks also refuse new detached work from handlers that outlived
	// Shutdown.
	endLifetime()
	drainCtx, cancelDrain := context.WithDeadline(context.Background(), shutdownStart.Add(drainDeadline))
	defer cancelDrain()
	var drain sync.WaitGroup
	drain.Go(func() {
		if !assistant.DrainTelegramTurnsUntil(drainCtx) {
			logger.Warn("shutdown drain timed out; Telegram turns still running")
		}
	})
	drain.Go(func() { jobs.Wait(drainCtx, logger) })
	drain.Go(func() { stopQueue(drainCtx, riverQueue, logger) })
	drain.Go(func() { d.Health.RunShutdownHooks(drainCtx, logger) })
	drain.Wait()
	return nil
}

func stopQueue(ctx context.Context, q *queue.Queue, logger *slog.Logger) {
	if err := q.Stop(ctx); err != nil {
		logger.Warn("shutdown: River jobs still running", "error", err)
	}
}

// newHTTPServer limits how long a connection may send headers or sit idle
// between requests. IdleTimeout does not affect a response in flight, so SSE
// streams are safe. ReadTimeout stays unset because it covers the body and
// would cut slow uploads; WriteTimeout stays unset because it would cut SSE.
func newHTTPServer(port int, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// closeWithin runs closeFn and returns once it has, or after budget with a
// warning: the process is exiting, and the kernel closes what is left.
func closeWithin(budget time.Duration, logger *slog.Logger, what string, closeFn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeFn()
	}()
	select {
	case <-done:
	case <-time.After(budget):
		logger.Warn("shutdown: close timed out; exiting anyway", "resource", what)
	}
}

// parseMigrateArgs reads what follows migrate and its flags: nothing applies
// the pending migrations, "status" lists them. There is no way down.
func parseMigrateArgs(args []string) (status bool, err error) {
	switch {
	case len(args) == 0:
		return false, nil
	case len(args) == 1 && args[0] == "status":
		return true, nil
	}
	return false, fmt.Errorf("migrate: unknown arguments %q; usage: norviq-api migrate [--yes] | migrate status", args)
}

func runMigrate(ctx context.Context, cfg config.Base, logger *slog.Logger, status bool) error {
	pool, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	conn := stdlib.OpenDBFromPool(pool)
	defer conn.Close()
	if status {
		return migrate.Status(ctx, conn, logger)
	}
	return migrate.Up(ctx, conn, logger)
}

// parseBackfillRange reads the fx-backfill flags; to defaults to today (UTC).
func parseBackfillRange(from, to string, now time.Time) (time.Time, time.Time, error) {
	const usage = "usage: norviq-api fx-backfill --from YYYY-MM-DD [--to YYYY-MM-DD]"
	if from == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("fx-backfill: --from is required; %s", usage)
	}
	f, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("fx-backfill: invalid --from %q; %s", from, usage)
	}
	t := now.UTC().Truncate(24 * time.Hour)
	if to != "" {
		if t, err = time.Parse(time.DateOnly, to); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("fx-backfill: invalid --to %q; %s", to, usage)
		}
	}
	if t.Before(f) {
		return time.Time{}, time.Time{}, fmt.Errorf("fx-backfill: --to is before --from; %s", usage)
	}
	return f, t, nil
}

func runFxBackfill(ctx context.Context, cfg config.Base, logger *slog.Logger, from, to time.Time) error {
	pool, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	client := &http.Client{Timeout: 30 * time.Second}
	n, failed, err := fxrates.Backfill(ctx, pool, client, fx.ECBBaseURL, from, to, logger)
	if err != nil {
		return err
	}
	list := "none"
	if len(failed) > 0 {
		list = strings.Join(failed, ",")
	}
	fmt.Printf("inserted=%d failed=%s\n", n, list)
	if len(failed) > 0 {
		return fmt.Errorf("fx-backfill: fetch failed for %s", list)
	}
	return nil
}

func runOwnershipImport(ctx context.Context, cfg config.Base, logger *slog.Logger, opts ownership.ImportOptions) error {
	settings, err := config.Load[ownership.ImportConfig]()
	if err != nil {
		return err
	}
	pool, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	sec := edgar.New(edgar.Settings{UserAgent: settings.SECUserAgent})
	_, err = ownership.NewImporter(pool, ownership.ImporterSettings{
		SEC:        sec,
		Securities: ownership.NewSecurities(pool, ownership.SecuritiesSettings{APIKey: settings.OpenFIGIKey, SEC: sec, Log: logger}),
		Log:        logger,
	}).Run(ctx, opts)
	if err != nil {
		return fmt.Errorf("ownership-import: %w", err)
	}
	return nil
}

// runInsidersImport loads the quarterly files on its first run, and then reads
// the days since.
func runInsidersImport(ctx context.Context, cfg config.Base, logger *slog.Logger, opts ownership.InsiderOptions) error {
	settings, err := config.Load[ownership.ImportConfig]()
	if err != nil {
		return err
	}
	pool, err := openDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	in := ownership.NewInsiders(pool, ownership.InsidersSettings{SEC: edgar.New(edgar.Settings{UserAgent: settings.SECUserAgent}), Log: logger})
	if err = in.Backfill(ctx, opts); err == nil {
		err = in.CatchUp(ctx)
	}
	if errors.Is(err, ownership.ErrBusy) {
		logger.InfoContext(ctx, "insiders-import: skipped, another run holds the lock")
		return nil
	}
	if err != nil {
		return fmt.Errorf("insiders-import: %w", err)
	}
	return nil
}

func printRoutes(cfg config.Base, _ *slog.Logger) error {
	// stdout is the route list: keep features' boot logs out of it.
	logger := slog.New(slog.DiscardHandler)
	d, _, err := buildDeps(context.Background(), cfg, logger, false)
	if err != nil {
		return err
	}
	srv, err := server.New(d, features.All(context.Background()))
	if err != nil {
		return err
	}
	var lines []string
	for _, r := range srv.Echo.Router().Routes() {
		lines = append(lines, r.Method+" "+r.Path)
	}
	sort.Strings(lines)
	for _, l := range lines {
		fmt.Println(l)
	}
	return nil
}
