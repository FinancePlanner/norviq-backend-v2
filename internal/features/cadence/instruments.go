package cadence

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/cadencedb"
)

const (
	// instrumentTypeTTL is how long a provider's answer stands: a symbol
	// rarely stops being a fund.
	instrumentTypeTTL = 30 * 24 * time.Hour
	// unknownTypeTTL is how long "Yahoo has no type for it" stands, so a
	// symbol Yahoo does not know costs one call a week, not one a sweep.
	unknownTypeTTL = 7 * 24 * time.Hour
)

// errTypeUnverified is a lookup that failed with no type on file: Yahoo
// refused, or had refused earlier in the sweep, and nothing was ever stored
// for the symbol. It is not an answer. The symbol may be a fund, so the
// caller must not spend a company lookup on it.
var errTypeUnverified = errors.New("cadence: instrument type not verified")

// instrumentPause spaces the Yahoo calls of a sweep, as the history job does:
// production shares the address with the market brief. A var for tests.
var instrumentPause = 2 * time.Second

// IsFundType reports whether the provider's type is a basket: ETFs, mutual
// funds and indexes have no company figures to value, so they stay on trend
// and skip the fundamentals guard.
func IsFundType(t string) bool {
	switch strings.ToUpper(strings.TrimSpace(t)) {
	case "ETF", "MUTUALFUND", "INDEX":
		return true
	}
	return false
}

// cachedInstruments serves a sweep. A type stored within its TTL costs
// nothing; otherwise Yahoo is asked, paced, and a non-empty answer is
// stored. After Yahoo refuses once, the rest of the sweep uses only what is
// stored, however old; a symbol with nothing stored is then
// errTypeUnverified. An empty answer keeps what was stored (or stores ""
// for a week), so a known type never turns unknown.
type cachedInstruments struct {
	q    *cadencedb.Queries
	src  marketdata.InstrumentSource
	now  time.Time
	last time.Time
	// refused is Yahoo's first refusal this sweep; stop says to ask no more.
	refused error
	stop    bool
}

func (c *cachedInstruments) InstrumentType(ctx context.Context, symbol string) (string, error) {
	stored, found, fresh, err := c.stored(ctx, symbol)
	if err != nil || fresh {
		return stored, err
	}
	if c.src == nil {
		return stored, nil
	}
	if c.stop {
		return stored, unverified(found)
	}
	if waitErr := c.wait(ctx); waitErr != nil {
		return stored, waitErr
	}
	typ, fetchErr := c.src.InstrumentType(ctx, symbol)
	if fetchErr != nil {
		if ctx.Err() != nil {
			return stored, ctx.Err()
		}
		c.refused, c.stop = fetchErr, true
		return stored, unverified(found)
	}
	if typ == "" {
		typ = stored
	}
	if err := c.q.UpsertInstrumentType(ctx, cadencedb.UpsertInstrumentTypeParams{
		Symbol: symbol, InstrumentType: typ, CheckedAt: c.now,
	}); err != nil {
		return typ, err
	}
	return typ, nil
}

// unverified is errTypeUnverified unless a row is on file: a stored type,
// even a stale or empty one, is something Yahoo once answered.
func unverified(found bool) error {
	if found {
		return nil
	}
	return errTypeUnverified
}

// stored is the type on file, whether a row exists and whether it is still
// within its TTL. No row is ("", false, false, nil).
func (c *cachedInstruments) stored(ctx context.Context, symbol string) (typ string, found, fresh bool, err error) {
	row, err := c.q.GetInstrumentType(ctx, symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, err
	}
	ttl := instrumentTypeTTL
	if row.InstrumentType == "" {
		ttl = unknownTypeTTL
	}
	return row.InstrumentType, true, c.now.Sub(row.CheckedAt) < ttl, nil
}

// wait keeps Yahoo calls instrumentPause apart, and gives up when ctx ends.
func (c *cachedInstruments) wait(ctx context.Context) error {
	if pause := instrumentPause - time.Since(c.last); !c.last.IsZero() && pause > 0 {
		timer := time.NewTimer(pause)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	c.last = time.Now()
	return nil
}
