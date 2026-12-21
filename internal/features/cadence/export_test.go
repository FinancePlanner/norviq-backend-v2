package cadence

import (
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/cadencedb"
)

// ErrTypeUnverified exposes the failed-lookup sentinel.
var ErrTypeUnverified = errTypeUnverified

// NewCachedInstruments builds the sweep's instrument cache over src.
func NewCachedInstruments(db cadencedb.DBTX, src marketdata.InstrumentSource, now time.Time) marketdata.InstrumentSource {
	return &cachedInstruments{q: cadencedb.New(db), src: src, now: now}
}

// Sweep exposes the unexported zones sweep to the external tests.
var Sweep = sweep

// SetInstrumentPause shortens the Yahoo pause for one test.
func SetInstrumentPause(t testing.TB, d time.Duration) {
	old := instrumentPause
	instrumentPause = d
	t.Cleanup(func() { instrumentPause = old })
}
