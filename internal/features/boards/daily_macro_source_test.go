package boards_test

import (
	"context"
	"testing"
	"time"

	"norviq-api/internal/features/boards"
	"norviq-api/internal/features/macro"
	"norviq-api/internal/store/macrodb"
	"norviq-api/internal/testutil"
)

// The ECB series has a point only when the rate changes, and holds have lasted
// longer than the half year the other readings are limited to.
func TestDailyMacroKeepsECBRateThroughLongHold(t *testing.T) {
	app := testutil.NewApp(t, nil)
	repo := macro.Repo{Q: macrodb.New(app.Deps.DB)}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	point := func(country, key, period string, value float64) macro.Point {
		return macro.Point{Country: country, SeriesKey: key, PeriodDate: period, Value: value, Unit: "percent", Source: "test", VintageDate: now}
	}
	ctx := context.Background()
	if _, err := repo.InsertPointsIfChanged(ctx, []macro.Point{
		point("EA", macro.KeyPolicyRate, "2025-06-11", 2),
		point("EA", macro.KeyHeadlineCPI, "2025-06-01", 2.1),
		point("US", macro.KeyPolicyRate, "2025-06-11", 4.5), // a daily series: this one is stale
	}); err != nil {
		t.Fatal(err)
	}
	src := &boards.LiveDailySources{MacroRepo: repo, Now: func() time.Time { return now }}
	if r := src.Macro(ctx, "EA", macro.KeyPolicyRate); r == nil || r.Value != 2 || r.Period != "2025-06-11" {
		t.Errorf("ECB rate: %+v, want 2 from 2025-06-11", r)
	}
	if r := src.Macro(ctx, "EA", macro.KeyHeadlineCPI); r != nil {
		t.Errorf("year-old inflation must not be used: %+v", r)
	}
	if r := src.Macro(ctx, "US", macro.KeyPolicyRate); r != nil {
		t.Errorf("stale Fed rate must not be used: %+v", r)
	}
}
