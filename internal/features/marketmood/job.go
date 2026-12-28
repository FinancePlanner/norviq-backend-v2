package marketmood

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/push"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"
	"norviq-api/internal/store/marketmooddb"
)

const (
	// JobName is the job's V2_JOBS name; the lock has the same one.
	JobName = "market_mood"

	defaultInitialDelay = 90 * time.Second
	defaultInterval     = 15 * time.Minute

	// maxAttempts caps the provider calls a session can cost one process:
	// two hours of ticks.
	maxAttempts = 8
)

var newYork = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic("marketmood: America/New_York time zone unavailable: " + err.Error())
	}
	return loc
}()

// sessionClose is the regular close of a session day.
func sessionClose(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), 16, 0, 0, 0, newYork)
}

// settleTime is how long after the close the day's bars count as final: the
// VIX trades for 15 minutes more, and Yahoo's prices run 15 minutes late.
const settleTime = 45 * time.Minute

// LastSession is the newest New York session whose closes are final at now.
func LastSession(now time.Time) string {
	day := now.In(newYork)
	if now.Before(sessionClose(day).Add(settleTime)) {
		day = day.AddDate(0, 0, -1)
	}
	return tradingDayUpTo(day)
}

// tradingDayUpTo is day, or the closest New York session before it.
func tradingDayUpTo(day time.Time) string {
	for !marketbrief.NYSETradingDay(day.Format(time.DateOnly)) {
		day = day.AddDate(0, 0, -1)
	}
	return day.Format(time.DateOnly)
}

// sessionBefore is the New York session before date, "" when date is malformed.
func sessionBefore(date string) string {
	day, err := sessionDay(date)
	if err != nil {
		return ""
	}
	return tradingDayUpTo(day.AddDate(0, 0, -1))
}

// Job computes the newest session's reading once its closes are final, then
// sends the alert it calls for. It does nothing unless MARKET_MOOD_ENABLED is
// on.
type Job struct {
	Feature Feature
	// Source overrides Yahoo (tests).
	Source PriceSource
	// InitialDelay and Interval override the defaults (tests).
	InitialDelay, Interval time.Duration
}

// Name implements features.Job.
func (Job) Name() string { return JobName }

// Run implements features.Job.
func (j Job) Run(ctx context.Context, d *server.Deps) {
	s, err := j.Feature.settings()
	if err != nil {
		d.Logger.Error("market_mood config", "error", err)
		return
	}
	if !s.enabled() {
		return
	}
	t, err := j.ticker(d, s)
	if err != nil {
		d.Logger.Error("market_mood setup", "error", err)
		return
	}
	delay, interval := j.InitialDelay, j.Interval
	if delay <= 0 {
		delay = defaultInitialDelay
	}
	if interval <= 0 {
		interval = defaultInterval
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		t.tick(ctx, j.Feature.now())
		timer.Reset(interval)
	}
}

func (j Job) ticker(d *server.Deps, s Settings) (*ticker, error) {
	universe, err := marketdata.USLargeCaps()
	if err != nil {
		return nil, err
	}
	t := &ticker{d: d, source: j.Source, universe: universe, alerts: alerter{db: d.DB, logger: d.Logger}}
	if t.source == nil {
		t.source = yahoochart.New(yahoochart.Settings{BaseURL: s.YahooBaseURL}.ResolveBaseURL(), &http.Client{}, d.Logger)
	}
	if s.alertsEnabled() {
		// Without push the readings still run; bands are recorded unsent.
		if t.alerts.push, err = push.From(d); err != nil {
			t.alerts.push = nil
			d.Logger.Error("market_mood push setup", "error", err)
		}
	}
	return t, nil
}

type ticker struct {
	d        *server.Deps
	source   PriceSource
	universe []marketdata.LargeCap
	alerts   alerter
	// failed counts the failures of failedSession; a restart starts over.
	failedSession string
	failed        int
}

// tick makes sure the newest finished session has a reading, then looks at
// alerts. Alerts are looked at on every tick, so a crash right after a reading
// was stored does not lose its alert.
func (t *ticker) tick(ctx context.Context, now time.Time) {
	joblock.RunAsLeaderWithSession(ctx, t.d.DB, t.d.LockSession, t.d.Logger, JobName, func(ctx context.Context) {
		session := LastSession(now)
		if session != t.failedSession {
			t.failedSession, t.failed = session, 0
		}
		if t.failed < maxAttempts {
			if err := t.compute(ctx, session, now); err != nil {
				if ctx.Err() != nil {
					return // shutting down, not a failure of the provider
				}
				t.failed++
				t.d.Logger.Warn("market_mood failed", "date", session, "attempt", t.failed, "of", maxAttempts, "error", err)
			}
		}
		if err := t.alerts.evaluate(ctx, now); err != nil && ctx.Err() == nil {
			t.d.Logger.Error("market_mood alert failed", "error", err)
		}
	})
}

// compute stores the reading of session, and of every earlier session not
// stored yet. It does nothing when session has one.
func (t *ticker) compute(ctx context.Context, session string, now time.Time) error {
	day, err := sessionDay(session)
	if err != nil {
		return err
	}
	done, err := marketmooddb.New(t.d.DB).MoodReadingExists(ctx, marketmooddb.MoodReadingExistsParams{
		Source: SourceNorviq, SessionDate: day, RuleVersion: RuleVersion,
	})
	if err != nil || done {
		return err
	}
	in, err := fetchInputs(ctx, t.source, t.universe, session, now)
	if err != nil {
		return err
	}
	rs := Compute(in, session)
	if len(rs) == 0 || rs[len(rs)-1].Date != session {
		return fmt.Errorf("inputs incomplete for %s (%d large caps, %d readings)", session, len(in.Caps), len(rs))
	}
	if err := storeReadings(ctx, t.d.DB, rs); err != nil {
		return err
	}
	newest := rs[len(rs)-1]
	t.d.Logger.Info("market_mood ok", "date", session, "score", newest.Score, "band", string(newest.Band), "large_caps", len(in.Caps))
	return nil
}
