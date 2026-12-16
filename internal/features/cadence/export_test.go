package cadence

import (
	"testing"
	"time"
)

// Sweep exposes the unexported zones sweep to the external tests.
var Sweep = sweep

// SetInstrumentPause shortens the Yahoo pause for one test.
func SetInstrumentPause(t testing.TB, d time.Duration) {
	old := instrumentPause
	instrumentPause = d
	t.Cleanup(func() { instrumentPause = old })
}
