package cadence_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"norviq-api/internal/store/cadencedb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

const trendLevels = `{"x4":null,"x3":8.12,"x2":9.4,"extended":14.05,"veryExtended":null}`

type shortRow struct {
	m         time.Month
	confirmed bool
	zone      string
	basis     string
	short     bool
	months    int32
	levels    string
	detail    string
}

func seedShort(t *testing.T, app *testutil.App, rows ...shortRow) {
	t.Helper()
	q := cadencedb.New(app.Deps.DB)
	for _, r := range rows {
		p := cadencedb.UpsertZoneParams{
			Symbol: "AAPL", Timeframe: "M", PeriodEnd: monthEndOf(2026, r.m), AsOf: monthEndOf(2026, r.m).AddDate(0, 0, -1),
			Close: 10, SampleCount: 20, Zone: r.zone, CappedZone: r.zone, Confirmed: r.confirmed, RuleVersion: 3,
			Basis: r.basis, TrendZone: ptr(r.zone), ShortHistory: r.short, HistoryMonths: r.months,
		}
		if r.zone != "insufficient" {
			p.Trend, p.Distance, p.Percentile, p.TrendPercentile = ptr(11.0), ptr(-0.09), ptr(0.2), ptr(0.2)
		}
		if r.levels != "" {
			p.PriceLevels = json.RawMessage(r.levels)
		}
		if r.detail != "" {
			p.ValuationDetail = json.RawMessage(r.detail)
		}
		if err := q.UpsertZone(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
}

type shortItem struct {
	Zone          string `json:"zone"`
	ShortHistory  *bool  `json:"shortHistory"`
	HistoryMonths *int   `json:"historyMonths"`
}

type shortDetail struct {
	Timeframes struct {
		M struct {
			Confirmed   *shortItem      `json:"confirmed"`
			Forming     *shortItem      `json:"forming"`
			PriceLevels json.RawMessage `json:"priceLevels"`
			Valuation   map[string]any  `json:"valuation"`
		} `json:"M"`
	} `json:"timeframes"`
}

func getShortDetail(t *testing.T, app *testutil.App) shortDetail {
	t.Helper()
	r := app.Do("GET", "/v1/cadence/zones/AAPL", app.Token(app.CreateUser(uuid.NewString()+"@example.com")), nil)
	if r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	var d shortDetail
	if err := json.Unmarshal(r.Body, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func sameJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("got %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(a, b)
}

func TestZoneDetailShortHistoryReading(t *testing.T) {
	app := routesApp(t, true)
	seedShort(t, app,
		shortRow{m: time.October, confirmed: true, zone: "steady", basis: "trend", short: true, months: 29, levels: `{"x4":null,"x3":1,"x2":2,"extended":3,"veryExtended":null}`},
		shortRow{m: time.November, zone: "x3", basis: "trend", short: true, months: 30, levels: trendLevels},
	)
	d := getShortDetail(t, app)
	f, c := d.Timeframes.M.Forming, d.Timeframes.M.Confirmed
	if f == nil || f.ShortHistory == nil || !*f.ShortHistory || f.HistoryMonths == nil || *f.HistoryMonths != 30 || f.Zone != "x3" {
		t.Errorf("forming = %+v", f)
	}
	if c == nil || c.ShortHistory == nil || !*c.ShortHistory || *c.HistoryMonths != 29 {
		t.Errorf("confirmed = %+v", c)
	}
	if !sameJSON(t, d.Timeframes.M.PriceLevels, trendLevels) {
		t.Errorf("priceLevels = %s, want the forming reading's %s", d.Timeframes.M.PriceLevels, trendLevels)
	}
}

func TestZoneDetailPriceLevelsFollowTheCurrentReading(t *testing.T) {
	// No forming row: the confirmed reading's levels.
	app := routesApp(t, true)
	seedShort(t, app, shortRow{m: time.October, confirmed: true, zone: "steady", basis: "trend", months: 90, levels: trendLevels})
	if d := getShortDetail(t, app); !sameJSON(t, d.Timeframes.M.PriceLevels, trendLevels) {
		t.Errorf("confirmed only: priceLevels = %s", d.Timeframes.M.PriceLevels)
	}

	// An insufficient forming reading has none, whatever the confirmed one has,
	// and still says how many months it has.
	app = routesApp(t, true)
	seedShort(t, app,
		shortRow{m: time.October, confirmed: true, zone: "steady", basis: "trend", months: 90, levels: trendLevels},
		shortRow{m: time.November, zone: "insufficient", basis: "trend", months: 20},
	)
	d := getShortDetail(t, app)
	if string(d.Timeframes.M.PriceLevels) != "null" {
		t.Errorf("insufficient forming: priceLevels = %s, want null", d.Timeframes.M.PriceLevels)
	}
	if f := d.Timeframes.M.Forming; f == nil || *f.ShortHistory || *f.HistoryMonths != 20 {
		t.Errorf("insufficient forming = %+v", f)
	}

	// A valuation-led reading: the valuation's levels, not a stale trend set.
	app = routesApp(t, true)
	seedShort(t, app, shortRow{m: time.November, zone: "x3", basis: "valuation", months: 140, levels: trendLevels, detail: storedValuation})
	d = getShortDetail(t, app)
	want, err := json.Marshal(d.Timeframes.M.Valuation["priceLevels"])
	if err != nil {
		t.Fatal(err)
	}
	if d.Timeframes.M.Valuation == nil || !sameJSON(t, d.Timeframes.M.PriceLevels, string(want)) || sameJSON(t, d.Timeframes.M.PriceLevels, trendLevels) {
		t.Errorf("valuation basis: priceLevels = %s, valuation.priceLevels = %s", d.Timeframes.M.PriceLevels, want)
	}

	// A row written before the levels existed.
	app = routesApp(t, true)
	seedMonthly(t, app, "M")
	d = getShortDetail(t, app)
	if string(d.Timeframes.M.PriceLevels) != "null" {
		t.Errorf("old row: priceLevels = %s, want null", d.Timeframes.M.PriceLevels)
	}
	if c := d.Timeframes.M.Confirmed; c == nil || c.ShortHistory == nil || *c.ShortHistory || c.HistoryMonths == nil || *c.HistoryMonths != 0 {
		t.Errorf("old row confirmed = %+v, want shortHistory false and historyMonths 0", c)
	}
}

func TestZonesListReturnsShortHistory(t *testing.T) {
	app := routesApp(t, true)
	user := app.CreateUser(uuid.NewString() + "@example.com")
	hold(t, app, user, "AAPL")
	seedShort(t, app, shortRow{m: time.November, zone: "x3", basis: "trend", short: true, months: 30, levels: trendLevels})
	r := app.Do("GET", "/v1/cadence/zones", app.Token(user), nil)
	if r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	var items []struct {
		Forming *shortItem `json:"forming"`
	}
	if err := json.Unmarshal(r.Body, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Forming == nil || !*items[0].Forming.ShortHistory || *items[0].Forming.HistoryMonths != 30 {
		t.Errorf("items = %s", r.Body)
	}
}
