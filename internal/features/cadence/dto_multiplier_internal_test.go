package cadence

import (
	"testing"
	"time"

	"norviq-api/internal/store/cadencedb"
)

// TestZoneDTOExtendedMultiplierIsOne: the multiplier the API and the plan
// read for an Extended row is 1 (Gate G1, 2026-12-23).
func TestZoneDTOExtendedMultiplierIsOne(t *testing.T) {
	for _, z := range []Zone{ZoneExtended, ZoneVeryExtended} {
		row := cadencedb.CadenceZone{
			Symbol: "AAPL", Timeframe: string(TimeframeMonth), Zone: string(z), CappedZone: string(z),
			PeriodEnd: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), AsOf: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC),
			Close: 100, Basis: string(LensValuation), RuleVersion: RuleVersion,
		}
		if got := zoneDTO(row, nil); got.Multiplier != 1 {
			t.Errorf("%s: multiplier %v, want 1", z, got.Multiplier)
		}
	}
}
