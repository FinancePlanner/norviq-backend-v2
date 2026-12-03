package portfolio_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"

	"github.com/google/uuid"
)

// snapRow stores one portfolio_value_snapshots row for list on day (YYYY-MM-DD).
func (h *harness) snapRow(user, list uuid.UUID, day, currency string, market, cash, cost float64, converted bool) {
	h.T.Helper()
	h.snapRowWith(user, list, day, currency, market, cash, cost, converted, "live", nil)
}

// snapRowWith is snapRow with a source and the capture's own fx_missing.
func (h *harness) snapRowWith(user, list uuid.UUID, day, currency string, market, cash, cost float64, converted bool, source string, fxMissing []string) {
	h.T.Helper()
	h.exec(`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis,
		cash_balance, position_count, source, priced_symbols, missing_symbols, created_at, fx_converted, fx_missing)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $10, 1, 0, now(), $9, $11)`,
		uuid.New(), user, list, day, currency, market, cost, cash, converted, source, fxMissing)
}

// Characterisation: the all-portfolios performance series with the flag off,
// as the code before display currency returns it: rows in different
// currencies summed as they are, labeled USD.
func TestPerformanceAllPortfoliosFlagOffLiteral(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "false")
	h := newHarness(t)
	user := h.CreateUser("perf-off-literal@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, false)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, false)
	r := h.Do(http.MethodGet, "/v1/portfolio/performance?range=ALL", h.Token(user), nil)
	ok(t, r, 200)
	const want = `{"baseCurrency":"USD","points":[{"date":"2026-07-01","value":2400,"costBasis":2200,"source":"live"}],"range":"ALL","asOf":"2026-07-01"}`
	if string(r.Body) != want {
		t.Fatalf("body %s", r.Body)
	}
}

// fxOn stores an ECB fixing (1 EUR = rate quote) dated day (YYYY-MM-DD).
func (h *harness) fxOn(day, quote, rate string) {
	h.T.Helper()
	h.exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', $2, $3::numeric)`, day, quote, rate)
}

var (
	seriesFrom = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seriesTo   = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
)

func (h *harness) crossSeries(t *testing.T, user uuid.UUID, display string, from, to time.Time) portfolio.Series {
	t.Helper()
	s, err := portfolio.CrossSeries(context.Background(), h.Deps.DB, user, display, h.ecb(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func seriesDay(p portfolio.SeriesPoint) string { return p.Day.Format("2006-01-02") }

// twoBaseSeries is a user with a USD-base and a DKK-base list, each with a
// row on 2026-07-01 and 2026-07-02, and ECB fixings of their own on both days
// (EUR→USD 1.25 then 1.10, EUR→DKK 7.0 then 7.5). The USD row of 07-01 is
// converted only when firstConverted.
func (h *harness) twoBaseSeries(email string, firstConverted bool) (user, usd uuid.UUID) {
	h.T.Helper()
	user = h.CreateUser(email)
	usd = h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, firstConverted)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, true)
	h.snapRow(user, usd, "2026-07-02", "USD", 1000, 100, 900, true)
	h.snapRow(user, dkk, "2026-07-02", "DKK", 1500, 0, 1300, true)
	h.fxOn("2026-07-01", "USD", "1.25")
	h.fxOn("2026-07-01", "DKK", "7.0")
	h.fxOn("2026-07-02", "USD", "1.10")
	h.fxOn("2026-07-02", "DKK", "7.5")
	return user, usd
}

// Each day converts at that day's own rate: (market + cash) and cost, from
// the row's currency into the display currency.
func TestCrossSeriesConvertsPerDay(t *testing.T) {
	h := newHarness(t)
	user, _ := h.twoBaseSeries("series-per-day@example.com", true)
	pts := h.crossSeries(t, user, "EUR", seriesFrom, seriesTo).Points
	if len(pts) != 2 || seriesDay(pts[0]) != "2026-07-01" || seriesDay(pts[1]) != "2026-07-02" {
		t.Fatalf("%+v", pts)
	}
	if pts[0].Value != 1000 || pts[0].CostBasis != cents(900*(1/1.25)+1300*(1/7.0)) {
		t.Fatalf("07-01 %+v", pts[0])
	}
	if pts[1].Value != 1200 || pts[1].CostBasis != cents(900*(1/1.10)+1300*(1/7.5)) {
		t.Fatalf("07-02 %+v", pts[1])
	}
	for _, p := range pts {
		if !p.Converted || len(p.FxMissing) != 0 {
			t.Fatalf("%+v", p)
		}
	}
}

// A day with an unconverted row is not a converted point, even when the
// other rows of that day are.
func TestCrossSeriesMarksUnconvertedDays(t *testing.T) {
	h := newHarness(t)
	user, _ := h.twoBaseSeries("series-unconverted@example.com", false)
	pts := h.crossSeries(t, user, "EUR", seriesFrom, seriesTo).Points
	if len(pts) != 2 || pts[0].Converted || !pts[1].Converted {
		t.Fatalf("%+v", pts)
	}
}

// A row with no rate is left out of that day's value and cost, never 1:1, and
// its currency is listed; it does not count towards Converted. A day whose
// every row is left out is dropped.
func TestCrossSeriesMissingRateLeavesRowOut(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("series-missing@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, true)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, false)
	h.fxOn("2026-07-01", "USD", "1.25")
	pts := h.crossSeries(t, user, "EUR", seriesFrom, seriesTo).Points
	if len(pts) != 1 || pts[0].Value != 800 || pts[0].CostBasis != 720 || !pts[0].Converted ||
		!slices.Equal(pts[0].FxMissing, []string{"DKK"}) {
		t.Fatalf("%+v", pts)
	}

	only := h.CreateUser("series-missing-only@example.com")
	l := h.listIn(only, "DKK", "DKK", true)
	h.snapRow(only, l, "2026-07-01", "DKK", 1400, 0, 1300, true)
	// The dropped day still reports its missing currency.
	if s := h.crossSeries(t, only, "EUR", seriesFrom, seriesTo); len(s.Points) != 0 || !slices.Equal(s.FxMissing, []string{"DKK"}) {
		t.Fatalf("all rows left out: %+v", s)
	}
}

// The window [from, to] applies after the day rule, which looks at the whole
// history: a list that started before from and has no row on a day still
// makes that day incomplete.
func TestCrossSeriesWindowKeepsDayRule(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("series-window@example.com")
	a := h.listIn(user, "A", "USD", true)
	b := h.listIn(user, "B", "USD", false)
	h.snapRow(user, a, "2026-07-01", "USD", 100, 0, 100, true)
	h.snapRow(user, b, "2026-07-01", "USD", 200, 0, 200, true)
	h.snapRow(user, a, "2026-07-02", "USD", 110, 0, 100, true)
	h.snapRow(user, a, "2026-07-03", "USD", 120, 0, 100, true)
	h.snapRow(user, b, "2026-07-03", "USD", 210, 0, 200, true)
	pts := h.crossSeries(t, user, "USD", time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)).Points
	if len(pts) != 1 || seriesDay(pts[0]) != "2026-07-03" || pts[0].Value != 330 {
		t.Fatalf("%+v", pts)
	}
}

type perfBody struct {
	BaseCurrency string `json:"baseCurrency"`
	Points       []struct {
		Date      string   `json:"date"`
		Value     float64  `json:"value"`
		CostBasis *float64 `json:"costBasis"`
		Source    *string  `json:"source"`
		Converted *bool    `json:"converted"`
		FxMissing []string `json:"fxMissing"`
	} `json:"points"`
	FxMissing []string                    `json:"fxMissing"`
	Changes   *portfolio.PortfolioChanges `json:"changes"`
}

func (h *harness) perf(t *testing.T, user uuid.UUID, query string) (perfBody, string) {
	t.Helper()
	r := h.Do(http.MethodGet, "/v1/portfolio/performance?"+query, h.Token(user), nil)
	ok(t, r, 200)
	var p perfBody
	r.JSON(t, &p)
	return p, string(r.Body)
}

// With the flag on, the all-portfolios series is in the display currency,
// each day at its own rate; one portfolio stays in its own base.
func TestPerformanceAllPortfoliosFlagOnConverts(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, usd := h.twoBaseSeries("perf-on@example.com", true)
	h.displayCurrency(user, "EUR")
	p, raw := h.perf(t, user, "range=ALL")
	if p.BaseCurrency != "EUR" || len(p.Points) != 2 || p.Points[0].Value != 1000 || p.Points[1].Value != 1200 ||
		*p.Points[1].CostBasis != cents(900*(1/1.10)+1300*(1/7.5)) || strings.Contains(raw, "fxMissing") {
		t.Fatalf("%s", raw)
	}
	for _, pt := range p.Points {
		if pt.Converted == nil || !*pt.Converted {
			t.Fatalf("%s", raw)
		}
	}
	one, raw := h.perf(t, user, "range=ALL&portfolioId="+usd.String())
	if one.BaseCurrency != "USD" || len(one.Points) != 2 || one.Points[0].Value != 1000 || one.Points[1].Value != 1100 ||
		strings.Contains(raw, "converted") || strings.Contains(raw, "fxMissing") {
		t.Fatalf("one portfolio %s", raw)
	}
}

// A currency with no rate is left out of the points and listed in fxMissing.
func TestPerformanceAllPortfoliosFlagOnMissingRate(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-missing@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.displayCurrency(user, "EUR")
	h.snapRow(user, usd, "2026-07-01", "USD", 1000, 0, 900, true)
	h.snapRow(user, dkk, "2026-07-01", "DKK", 1400, 0, 1300, true)
	h.fxOn("2026-07-01", "USD", "1.25")
	p, raw := h.perf(t, user, "range=ALL")
	if p.BaseCurrency != "EUR" || len(p.Points) != 1 || p.Points[0].Value != 800 || !slices.Equal(p.FxMissing, []string{"DKK"}) {
		t.Fatalf("%s", raw)
	}
}

// A change whose baseline is an unconverted day is left out; a change between
// two converted days stays.
func TestPerformanceAllPortfoliosFlagOnSkipsUnconvertedBaseline(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-baseline@example.com")
	l := h.listIn(user, "USD", "USD", true)
	h.displayCurrency(user, "EUR")
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	h.fxOn(day(5), "USD", "1.25")
	h.snapRow(user, l, day(2), "USD", 1000, 0, 900, false)
	h.snapRow(user, l, day(1), "USD", 1100, 0, 900, true)
	h.snapRow(user, l, day(0), "USD", 1210, 0, 900, true)
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 3 || p.Points[0].Value != 800 || *p.Points[0].Converted || !*p.Points[1].Converted || !*p.Points[2].Converted {
		t.Fatalf("%s", raw)
	}
	if p.Changes == nil || p.Changes.Day == nil || p.Changes.Day.Absolute != 88 || p.Changes.SinceInception != nil {
		t.Fatalf("changes %s", raw)
	}
}

type countingRates struct {
	fx.Rates
	calls int
}

func (c *countingRates) Rate(ctx context.Context, from, to string, day time.Time) (fx.Rate, error) {
	c.calls++
	return c.Rates.Rate(ctx, from, to, day)
}

// Rates are looked up once per currency and day, not once per row.
func TestCrossSeriesLooksUpOncePerCurrencyAndDay(t *testing.T) {
	h := newHarness(t)
	user := h.CreateUser("series-cache@example.com")
	a := h.listIn(user, "A", "USD", true)
	b := h.listIn(user, "B", "USD", false)
	for _, day := range []string{"2026-07-01", "2026-07-02"} {
		h.snapRow(user, a, day, "USD", 100, 0, 100, true)
		h.snapRow(user, b, day, "USD", 200, 0, 200, true)
	}
	rates := &countingRates{Rates: fx.Static([]fx.DailyRate{{Date: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), Quote: "USD", Rate: "1.25"}})}
	s, err := portfolio.CrossSeries(context.Background(), h.Deps.DB, user, "EUR", rates, seriesFrom, seriesTo)
	if err != nil {
		t.Fatal(err)
	}
	if pts := s.Points; len(pts) != 2 || pts[0].Value != 240 || pts[1].Value != 240 || rates.calls != 2 {
		t.Fatalf("calls %d, %+v", rates.calls, s)
	}
}

// A change with an end point that left a currency out is omitted, even when
// both ends are converted.
func TestPerformanceAllPortfoliosFlagOnKeepsChangesWithEqualFxMissing(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-fxmissing-equal@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.displayCurrency(user, "EUR")
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	h.fxOn(day(5), "USD", "1.25")
	for back, v := range []float64{1210, 1100} {
		h.snapRow(user, usd, day(back), "USD", v, 0, 900, true)
		h.snapRow(user, dkk, day(back), "DKK", 1400, 0, 1300, true)
	}
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 2 || p.Points[0].Value != 880 || p.Points[1].Value != 968 || !slices.Equal(p.FxMissing, []string{"DKK"}) ||
		!slices.Equal(p.Points[0].FxMissing, []string{"DKK"}) || !slices.Equal(p.Points[1].FxMissing, []string{"DKK"}) {
		t.Fatalf("%s", raw)
	}
	// Both totals leave the same currency out, so they compare.
	if p.Changes == nil || p.Changes.Day == nil || p.Changes.Day.Absolute != 88 || p.Changes.SinceInception == nil {
		t.Fatalf("changes dropped: %s", raw)
	}
}

// A change whose ends leave different currencies out compares a partial
// total with a full one: it is omitted.
func TestPerformanceAllPortfoliosFlagOnSkipsChangesWhenFxMissingDiffers(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-fxmissing-differs@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.displayCurrency(user, "EUR")
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	h.fxOn(day(5), "USD", "1.25")
	h.fxOn(day(0), "DKK", "7.0") // none on or before day(1)
	for back, v := range []float64{1210, 1100} {
		h.snapRow(user, usd, day(back), "USD", v, 0, 900, true)
		h.snapRow(user, dkk, day(back), "DKK", 1400, 0, 1300, true)
	}
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 2 || p.Points[0].Value != 880 || p.Points[1].Value != 1168 || !slices.Equal(p.FxMissing, []string{"DKK"}) ||
		!slices.Equal(p.Points[0].FxMissing, []string{"DKK"}) || p.Points[1].FxMissing != nil {
		t.Fatalf("%s", raw)
	}
	if p.Changes != nil {
		t.Fatalf("changes kept: %s", raw)
	}
}

// Two unconverted ends compare with each other: the change is kept.
func TestPerformanceAllPortfoliosFlagOnKeepsChangesBetweenUnconvertedEnds(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-unconverted-ends@example.com")
	l := h.listIn(user, "USD", "USD", true)
	h.displayCurrency(user, "EUR")
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	h.fxOn(day(5), "USD", "1.25")
	h.snapRow(user, l, day(1), "USD", 1100, 0, 900, false)
	h.snapRow(user, l, day(0), "USD", 1210, 0, 900, false)
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 2 || *p.Points[0].Converted || *p.Points[1].Converted {
		t.Fatalf("%s", raw)
	}
	if p.Changes == nil || p.Changes.Day == nil || p.Changes.Day.Absolute != 88 || p.Changes.SinceInception == nil {
		t.Fatalf("changes %s", raw)
	}
}

// A holding the capture itself left out for want of a rate (the row's own
// fx_missing) is listed on that point and in the series, and on the wire.
func TestCrossSeriesCarriesCaptureFxMissing(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("series-capture-missing@example.com")
	l := h.listIn(user, "USD", "USD", true)
	h.displayCurrency(user, "EUR")
	h.fxOn("2026-07-01", "USD", "1.25")
	h.snapRowWith(user, l, "2026-07-01", "USD", 1000, 0, 900, true, "live", []string{"GBP"})
	h.snapRow(user, l, "2026-07-02", "USD", 1000, 0, 900, true)
	s := h.crossSeries(t, user, "EUR", seriesFrom, seriesTo)
	if len(s.Points) != 2 || s.Points[0].Value != 800 || !slices.Equal(s.Points[0].FxMissing, []string{"GBP"}) ||
		s.Points[1].FxMissing != nil || !slices.Equal(s.FxMissing, []string{"GBP"}) {
		t.Fatalf("%+v", s)
	}
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 2 || !slices.Equal(p.Points[0].FxMissing, []string{"GBP"}) || p.Points[1].FxMissing != nil ||
		!slices.Equal(p.FxMissing, []string{"GBP"}) || strings.Count(raw, "fxMissing") != 2 {
		t.Fatalf("%s", raw)
	}
}

// A backfilled row keeps its point's source on the converted series.
func TestPerformanceAllPortfoliosFlagOnKeepsBackfillSource(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-backfill@example.com")
	l := h.listIn(user, "USD", "USD", true)
	h.displayCurrency(user, "EUR")
	h.fxOn("2026-07-01", "USD", "1.25")
	h.snapRowWith(user, l, "2026-07-01", "USD", 1000, 0, 900, true, "backfill", nil)
	h.snapRow(user, l, "2026-07-02", "USD", 1000, 0, 900, true)
	p, raw := h.perf(t, user, "range=ALL")
	if len(p.Points) != 2 || *p.Points[0].Source != "backfill" || *p.Points[1].Source != "live" {
		t.Fatalf("%s", raw)
	}
}

// A display currency the ECB job has not fetched yet: every row is left out,
// but the response still says which currency is missing, never an empty
// series with no reason.
func TestPerformanceAllPortfoliosFlagOnMissingDisplayRate(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user, _ := h.twoBaseSeries("perf-on-missing-display@example.com", true)
	h.displayCurrency(user, "CHF")
	p, raw := h.perf(t, user, "range=ALL")
	if p.BaseCurrency != "CHF" || len(p.Points) != 0 || !slices.Equal(p.FxMissing, []string{"CHF"}) {
		t.Fatalf("%s", raw)
	}
}

// fxMissing covers the whole history used, not only the windowed points: a
// change dropped for a missing rate on a baseline day outside the window
// still has its currency listed.
func TestPerformanceAllPortfoliosFlagOnFxMissingOutsideWindow(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	h := newHarness(t)
	user := h.CreateUser("perf-on-missing-outside@example.com")
	usd := h.listIn(user, "USD", "USD", true)
	dkk := h.listIn(user, "DKK", "DKK", false)
	h.displayCurrency(user, "EUR")
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format("2006-01-02") }
	h.fxOn(day(42), "USD", "1.25")
	h.fxOn(day(5), "USD", "1.25")
	h.fxOn(day(5), "DKK", "7.0")
	for _, back := range []int{40, 1, 0} {
		h.snapRow(user, usd, day(back), "USD", 1000, 0, 900, true)
		h.snapRow(user, dkk, day(back), "DKK", 1400, 0, 1300, true)
	}
	p, raw := h.perf(t, user, "range=1W")
	if len(p.Points) != 2 || p.Points[0].Value != 1000 || !slices.Equal(p.FxMissing, []string{"DKK"}) {
		t.Fatalf("%s", raw)
	}
	if p.Changes == nil || p.Changes.Day == nil || p.Changes.SinceInception != nil {
		t.Fatalf("changes %s", raw)
	}
}

// With no EUR→display rate the display currency is what is missing (as
// ValueAcross names it), not each row's currency; the series lists it even
// though every day is dropped.
func TestCrossSeriesMissingDisplayRate(t *testing.T) {
	h := newHarness(t)
	user, _ := h.twoBaseSeries("series-missing-display@example.com", true)
	s := h.crossSeries(t, user, "CHF", seriesFrom, seriesTo)
	if len(s.Points) != 0 || !slices.Equal(s.FxMissing, []string{"CHF"}) {
		t.Fatalf("%+v", s)
	}

	// A CHF row converts 1:1 into CHF, so its day stays, and names CHF for
	// the rows left out.
	chf := h.listIn(user, "CHF", "CHF", false)
	h.snapRow(user, chf, "2026-07-01", "CHF", 500, 0, 400, true)
	h.snapRow(user, chf, "2026-07-02", "CHF", 500, 0, 400, true)
	s = h.crossSeries(t, user, "CHF", seriesFrom, seriesTo)
	if len(s.Points) != 2 || s.Points[0].Value != 500 || !slices.Equal(s.Points[0].FxMissing, []string{"CHF"}) ||
		!slices.Equal(s.FxMissing, []string{"CHF"}) {
		t.Fatalf("%+v", s)
	}
}
