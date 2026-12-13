package cadence_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

const storedValuation = `{"asOf":"2026-11-16","disagree":true,
 "multiples":[{"metric":"pe","status":"valid","value":22.9,"median":33.7,"percentile":0.12,"quarterEnd":"2026-06-30"},
              {"metric":"pfcf","status":"undefined","value":null,"median":25,"percentile":1,"quarterEnd":"2026-06-30"}],
 "priceLevels":{"x4":null,"x3":310.5,"x2":355.2,"extended":612,"veryExtended":640.75}}`

// seedValuation stores October (confirmed) and November (forming) led by
// valuation; detail goes on the rows named.
func seedValuation(t *testing.T, app *testutil.App, confirmedDetail, formingDetail string) {
	t.Helper()
	q := cadencedb.New(app.Deps.DB)
	for _, r := range []struct {
		m         time.Month
		confirmed bool
		detail    string
	}{{time.October, true, confirmedDetail}, {time.November, false, formingDetail}} {
		p := cadencedb.UpsertZoneParams{
			Symbol: "AAPL", Timeframe: "M", PeriodEnd: monthEndOf(2026, r.m), AsOf: monthEndOf(2026, r.m).AddDate(0, 0, -1),
			Close: 300, Trend: ptr(280.0), Distance: ptr(0.07), Percentile: ptr(0.08), SampleCount: 110,
			Zone: "x3", CappedZone: "x3", Confirmed: r.confirmed, RuleVersion: 2, Basis: "valuation",
			TrendZone: ptr("steady"), TrendPercentile: ptr(0.6), ValuationZone: ptr("x3"), ValuationPercentile: ptr(0.08),
		}
		if r.detail != "" {
			p.ValuationDetail = json.RawMessage(r.detail)
		}
		if err := q.UpsertZone(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
}

type lensItem struct {
	Zone                string   `json:"zone"`
	Basis               string   `json:"basis"`
	TrendZone           *string  `json:"trendZone"`
	TrendPercentile     *float64 `json:"trendPercentile"`
	ValuationZone       *string  `json:"valuationZone"`
	ValuationPercentile *float64 `json:"valuationPercentile"`
}

type lensDetail struct {
	Timeframes struct {
		M struct {
			Confirmed *lensItem `json:"confirmed"`
			Forming   *lensItem `json:"forming"`
			History   []struct {
				Basis string `json:"basis"`
			} `json:"history"`
			Valuation any `json:"valuation"`
		} `json:"M"`
		W map[string]any `json:"W"`
	} `json:"timeframes"`
	Rules map[string]any `json:"rules"`
}

func getDetail(t *testing.T, app *testutil.App) lensDetail {
	t.Helper()
	r := app.Do("GET", "/v1/cadence/zones/AAPL", app.Token(app.CreateUser(uuid.NewString()+"@example.com")), nil)
	if r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	var d lensDetail
	r.JSON(t, &d)
	return d
}

// A free user gets the whole monthly explanation.
func TestZoneDetailReturnsValuation(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app := routesApp(t, true)
	seedValuation(t, app, `{"asOf":"2026-10-30"}`, storedValuation)
	d := getDetail(t, app)

	f := d.Timeframes.M.Forming
	if f == nil || f.Basis != "valuation" || str(f.TrendZone) != "steady" || f.TrendPercentile == nil || *f.TrendPercentile != 0.6 ||
		str(f.ValuationZone) != "x3" || f.ValuationPercentile == nil || *f.ValuationPercentile != 0.08 {
		t.Errorf("forming = %+v", f)
	}
	var want any
	if err := json.Unmarshal([]byte(storedValuation), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Timeframes.M.Valuation, want) {
		t.Errorf("valuation = %v\nwant %v", d.Timeframes.M.Valuation, want)
	}
	if d.Timeframes.W["locked"] != true {
		t.Errorf("W = %v, want locked", d.Timeframes.W)
	}
	for _, h := range d.Timeframes.M.History {
		if h.Basis != "valuation" {
			t.Errorf("history basis = %q", h.Basis)
		}
	}
	if d.Rules["lens"] != "valuation" || d.Rules["version"] != float64(2) || d.Rules["x4"] != 0.03 {
		t.Errorf("rules = %v", d.Rules)
	}
}

func TestZoneDetailValuationFallsBackToConfirmed(t *testing.T) {
	app := routesApp(t, true)
	seedValuation(t, app, storedValuation, "")
	if v, ok := getDetail(t, app).Timeframes.M.Valuation.(map[string]any); !ok || v["asOf"] != "2026-11-16" {
		t.Errorf("valuation = %v, want the confirmed month's", v)
	}
}

// Rows written before the migration have no trend_zone; they are trend rows.
func TestZoneDetailTrendBasis(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "")
	app := routesApp(t, true)
	seedMonthly(t, app, "M")
	d := getDetail(t, app)
	c := d.Timeframes.M.Confirmed
	if c == nil || c.Basis != "trend" || str(c.TrendZone) != "steady" || c.TrendPercentile == nil || c.ValuationZone != nil || c.ValuationPercentile != nil {
		t.Errorf("confirmed = %+v", c)
	}
	if d.Timeframes.M.Valuation != nil {
		t.Errorf("valuation = %v, want null", d.Timeframes.M.Valuation)
	}
	if d.Rules["lens"] != "trend" || d.Rules["version"] != float64(1) {
		t.Errorf("rules = %v", d.Rules)
	}
}

func TestZonesListReturnsBasis(t *testing.T) {
	app := routesApp(t, true)
	user := app.CreateUser(uuid.NewString() + "@example.com")
	hold(t, app, user, "AAPL")
	seedValuation(t, app, "", storedValuation)
	r := app.Do("GET", "/v1/cadence/zones", app.Token(user), nil)
	var items []struct {
		Confirmed *lensItem `json:"confirmed"`
	}
	r.JSON(t, &items)
	if len(items) != 1 || items[0].Confirmed == nil || items[0].Confirmed.Basis != "valuation" || str(items[0].Confirmed.TrendZone) != "steady" {
		t.Errorf("list = %s", r.Body)
	}
}

// What the job stores is what the route reads.
func TestValuationDetailRoundTrips(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app := routesApp(t, true)
	seedHistory(t, app, barsStart, false)
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: &fundamentalsStub{factor: 2}, Rules: cadence.RulesFor(cadence.LensValuation)})
	v, ok := getDetail(t, app).Timeframes.M.Valuation.(map[string]any)
	if !ok {
		t.Fatal("no valuation")
	}
	if ms, _ := v["multiples"].([]any); len(ms) != 4 {
		t.Errorf("multiples = %v", v["multiples"])
	}
	levels, _ := v["priceLevels"].(map[string]any)
	if levels["x2"] == nil || levels["extended"] == nil {
		t.Errorf("priceLevels = %v", levels)
	}
}
