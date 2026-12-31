package cadence_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/store/cadencedb"

	"github.com/google/uuid"
)

func TestCurrentZonesPrefersForming(t *testing.T) {
	app := routesApp(t, true)
	me := app.CreateUser(uuid.NewString() + "@example.com")
	seed(t, app,
		seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 200, zone: "x2", confirmed: true},
		seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.November), closeV: 190, zone: "x3", confirmed: false},
		seedRow{symbol: "MSFT", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 400, zone: "x2", confirmed: true},
		// A forming row no newer than the confirmed one is dropped.
		seedRow{symbol: "NVDA", tf: "M", periodEnd: monthEndOf(2026, time.August), closeV: 100, zone: "x4", confirmed: false},
		seedRow{symbol: "NVDA", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 110, zone: "extended", confirmed: true},
		// Only the monthly timeframe counts.
		seedRow{symbol: "TSLA", tf: "W", periodEnd: monthEndOf(2026, time.October), closeV: 300, zone: "x4", confirmed: true},
	)
	got, err := cadence.CurrentZones(context.Background(), cadencedb.New(app.Deps.DB), me,
		[]string{"AAPL", "MSFT", "NVDA", "TSLA", "ZZZZ"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"AAPL": "x3", "MSFT": "x2", "NVDA": "extended"}
	if !maps.Equal(got, want) {
		t.Fatalf("zones = %v, want %v", got, want)
	}
}

func TestCurrentZonesPerUserGuard(t *testing.T) {
	app := routesApp(t, true)
	a, b := app.CreateUser(uuid.NewString()+"@example.com"), app.CreateUser(uuid.NewString()+"@example.com")
	watch(t, app, a, "A", "AAPL")
	mustExec(t, app, `INSERT INTO stock_valuations (id, user_id, symbol, bear_low, bear_high, base_low, base_high, bull_low, bull_high, created_at)
		VALUES ($1, $2, 'aapl', 100, 110, 115, 125, 130, 150, now())`, uuid.New(), a)
	seed(t, app, seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.November), closeV: 200, zone: "x3", confirmed: false})

	r := app.Do("GET", "/v1/cadence/zones?scope=watchlist", app.Token(a), nil)
	var items []listItem
	r.JSON(t, &items)
	if r.Status != 200 || len(items) != 1 || items[0].Forming == nil {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}

	q := cadencedb.New(app.Deps.DB)
	zone := func(u uuid.UUID) string {
		got, err := cadence.CurrentZones(context.Background(), q, u, []string{"AAPL"})
		if err != nil {
			t.Fatal(err)
		}
		return got["AAPL"]
	}
	mine, other := zone(a), zone(b)
	if mine != items[0].Forming.CappedZone {
		t.Errorf("A = %q, the endpoint shows %q", mine, items[0].Forming.CappedZone)
	}
	if other != "x3" {
		t.Errorf("B = %q, want x3", other)
	}
	if mine == other {
		t.Errorf("A and B both get %q: A's bull range is not applied", mine)
	}
}

// A nil Queries panics on any database use.
func TestCurrentZonesNoSymbols(t *testing.T) {
	got, err := cadence.CurrentZones(context.Background(), nil, uuid.New(), []string{})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("zones = %v, err = %v, want an empty map", got, err)
	}
}

func TestVisibleTo(t *testing.T) {
	listed, unlisted := uuid.New(), uuid.New()
	for _, c := range []struct {
		name, enabled, list string
		listed, unlisted    bool
	}{
		{"off", "", "", false, false},
		{"off with a list", "false", listed.String(), false, false},
		{"on without a list", "true", "", true, true},
		{"on with a list", "true", "not-an-id, " + listed.String(), true, false},
		{"on with only invalid entries", "true", "not-an-id", false, false},
	} {
		t.Setenv("CADENCE_ENABLED", c.enabled)
		t.Setenv("CADENCE_USER_ALLOWLIST", c.list)
		visible, err := cadence.VisibleTo()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got, other := visible(listed), visible(unlisted); got != c.listed || other != c.unlisted {
			t.Errorf("%s: listed %v, unlisted %v, want %v and %v", c.name, got, other, c.listed, c.unlisted)
		}
	}
}

func TestCurrentZonesLeavesOutInsufficient(t *testing.T) {
	app := routesApp(t, true)
	me := app.CreateUser(uuid.NewString() + "@example.com")
	seed(t, app,
		seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 200, zone: "insufficient", confirmed: true},
		// An insufficient forming reading does not fall back to the confirmed one.
		seedRow{symbol: "MSFT", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 400, zone: "x2", confirmed: true},
		seedRow{symbol: "MSFT", tf: "M", periodEnd: monthEndOf(2026, time.November), closeV: 390, zone: "insufficient", confirmed: false},
		seedRow{symbol: "NVDA", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 110, zone: "steady", confirmed: true},
	)
	got, err := cadence.CurrentZones(context.Background(), cadencedb.New(app.Deps.DB), me, []string{"AAPL", "MSFT", "NVDA"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"NVDA": "steady"}; !maps.Equal(got, want) {
		t.Fatalf("zones = %v, want %v", got, want)
	}
}
