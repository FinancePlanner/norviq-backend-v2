package portfolio_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// One number across the dashboard, net worth, the all-portfolios summary and
// statistics, through the production wiring: the features as features.All
// builds them, with only the quote provider stubbed (a Finnhub stub server the
// shared market data service is pointed at by its environment settings).
//
// Flag off, every body equals the one the branch base (1fdcc7a) returns for
// the same fixture, key by key; the only keys this branch may add are listed
// in parityAddedKeys and are null. Flag on, for a user whose display currency
// is EUR holding USD and DKK stocks across two USD-base portfolios plus cash:
// net worth latest = summary total = 1160 EUR, and dashboard total = the
// statistics overview's market value = the net-worth investments component =
// 1000 EUR; net-worth history points equal the all-portfolios performance
// points day by day.
//
// The fixture is seeded relative to today (UTC) and the production clocks are
// not pinned, so date-valued keys (parityDateKeys) are compared by shape
// only; every amount, percent and count is compared exactly, with one
// exception. The performance changes.ytd is measured from 1 January, or from
// the oldest snapshot when that is later. In the first days of a year
// 1 January is after the oldest seeded day, so ytd is measured from another
// day than in the golden, or is absent: on those days changes.ytd alone is
// removed from both bodies (parityYTDInSeededDays). A run that straddles
// midnight UTC can still differ.
func TestOneNumberAcrossEndpoints(t *testing.T) {
	t.Run("flag off: bodies equal the branch base", func(t *testing.T) {
		dropsYTD := parityYTDInSeededDays(time.Now())
		parityEnv(t, "false")
		a := parityApp(t)
		paritySeed(t, a)
		tok := a.Token(parityUser)
		for _, p := range parityPaths {
			r := a.Do(http.MethodGet, p, tok, nil)
			if r.Status != http.StatusOK {
				t.Fatalf("%s: status %d: %s", p, r.Status, r.Body)
			}
			golden, body := parityGoldens[p], r.Body
			if p == parityPerformance && dropsYTD {
				t.Logf("%s: changes.ytd not compared: 1 January is after the oldest seeded day", p)
				golden, body = string(dropYTD(t, []byte(golden))), dropYTD(t, body)
			}
			for _, d := range compareGolden(p, golden, body) {
				t.Errorf("%s: %s", p, d)
			}
		}
	})

	t.Run("flag on: one number in EUR", func(t *testing.T) {
		parityEnv(t, "true")
		a := parityApp(t)
		paritySeed(t, a)
		// Columns this branch adds: the user's display currency, and the
		// latest snapshot day captured converted (so history mixes both).
		parityExec(t, a, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, parityUser)
		parityExec(t, a, `UPDATE portfolio_value_snapshots SET fx_converted = true WHERE user_id = $1 AND captured_on = $2`,
			parityUser, time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02"))
		tok := a.Token(parityUser)
		get := func(path string, v any) {
			t.Helper()
			r := a.Do(http.MethodGet, path, tok, nil)
			if r.Status != http.StatusOK {
				t.Fatalf("%s: status %d: %s", path, r.Status, r.Body)
			}
			r.JSON(t, v)
		}

		var nw struct {
			Currency              string   `json:"currency"`
			FxMissing             []string `json:"fxMissing"`
			DisplayCurrencySource string   `json:"displayCurrencySource"`
			Latest                struct {
				Value float64 `json:"value"`
			} `json:"latest"`
			History []struct {
				Date      string  `json:"date"`
				Value     float64 `json:"value"`
				Converted bool    `json:"converted"`
			} `json:"history"`
			Components []struct {
				Kind     string  `json:"kind"`
				Value    float64 `json:"value"`
				Currency string  `json:"currency"`
			} `json:"components"`
		}
		var summary struct {
			BaseCurrency string   `json:"baseCurrency"`
			TotalValue   float64  `json:"totalValue"`
			FxMissing    []string `json:"fxMissing"`
		}
		var dash struct {
			TotalValue            float64  `json:"totalValue"`
			Currency              *string  `json:"currency"`
			FxMissing             []string `json:"fxMissing"`
			DisplayCurrencySource *string  `json:"displayCurrencySource"`
		}
		var why struct {
			Currency *string `json:"currency"`
		}
		var stats struct {
			Currency       *string  `json:"currency"`
			FxMissing      []string `json:"fxMissing"`
			ImportedStocks struct {
				TotalMarketValue float64 `json:"totalMarketValue"`
			} `json:"importedStocks"`
		}
		var perf struct {
			BaseCurrency string `json:"baseCurrency"`
			Points       []struct {
				Date  string  `json:"date"`
				Value float64 `json:"value"`
			} `json:"points"`
		}
		get("/v1/net-worth", &nw)
		get("/v1/portfolio/summary", &summary)
		get("/v1/dashboard", &dash)
		get("/v1/dashboard/why-moved", &why)
		get("/v1/statistics/overview", &stats)
		get("/v1/portfolio/performance", &perf)

		// One currency, from the user's choice, with every rate present.
		for name, got := range map[string]*string{
			"net worth": &nw.Currency, "summary": &summary.BaseCurrency, "dashboard": dash.Currency,
			"why-moved": why.Currency, "statistics": stats.Currency, "performance": &perf.BaseCurrency,
		} {
			if got == nil || *got != "EUR" {
				t.Errorf("%s currency = %v, want EUR", name, got)
			}
		}
		if nw.DisplayCurrencySource != "user" || dash.DisplayCurrencySource == nil || *dash.DisplayCurrencySource != "user" {
			t.Errorf("displayCurrencySource: net worth %q, dashboard %v; want user", nw.DisplayCurrencySource, dash.DisplayCurrencySource)
		}
		for name, missing := range map[string][]string{"net worth": nw.FxMissing, "summary": summary.FxMissing, "dashboard": dash.FxMissing, "statistics": stats.FxMissing} {
			if len(missing) != 0 {
				t.Errorf("%s fxMissing = %v, want none", name, missing)
			}
		}

		// Net worth latest = summary total (holdings + cash): 800 + 200 + 160.
		if nw.Latest.Value != 1160 || summary.TotalValue != 1160 {
			t.Errorf("net worth latest %v, summary totalValue %v; want 1160 both", nw.Latest.Value, summary.TotalValue)
		}
		components := map[string]float64{}
		sum := 0.0
		for _, c := range nw.Components {
			components[c.Kind] = c.Value
			sum += c.Value
			if c.Currency != "EUR" {
				t.Errorf("component %s currency %q, want EUR", c.Kind, c.Currency)
			}
		}
		if len(nw.Components) != 2 || components["cash"] != 160 || fmt.Sprintf("%.2f", sum) != fmt.Sprintf("%.2f", nw.Latest.Value) {
			t.Errorf("components %+v (sum %v), want investments 1000 + cash 160 = latest", nw.Components, sum)
		}
		// Dashboard total (holdings only) = statistics market value = the
		// net-worth investments component.
		if dash.TotalValue != 1000 || stats.ImportedStocks.TotalMarketValue != 1000 || components["investments"] != 1000 {
			t.Errorf("dashboard totalValue %v, statistics totalMarketValue %v, net-worth investments %v; want 1000 each",
				dash.TotalValue, stats.ImportedStocks.TotalMarketValue, components["investments"])
		}

		// History = the all-portfolios performance points, day by day.
		history := map[string]float64{}
		converted := 0
		for _, p := range nw.History {
			history[p.Date] = p.Value
			if p.Converted {
				converted++
			}
		}
		points := map[string]float64{}
		for _, p := range perf.Points {
			points[p.Date] = p.Value
		}
		if len(history) != 3 || converted != 1 || !maps.Equal(history, points) {
			t.Errorf("net-worth history %+v (%d converted), performance points %+v; want the same 3 days, 1 converted", nw.History, converted, perf.Points)
		}
	})

	// A second user, so the first user's bodies stay as they are: a EUR-base
	// portfolio (the default, so EUR is the display currency) with 250 USD and
	// 1000 JPY of cash and a holding nothing prices (seedForeignCash). USD
	// converts at 1.25 to 200; JPY has no rate and is left out and listed.
	t.Run("flag on: foreign cash and an unpriced holding", func(t *testing.T) {
		parityEnv(t, "true")
		a := parityApp(t)
		paritySeed(t, a)
		user := uuid.MustParse("00000000-0000-4000-8000-0000000000a2")
		list := uuid.MustParse("00000000-0000-4000-8000-0000000000b3")
		parityExec(t, a, `INSERT INTO users (id, email, password_hash, created_at, is_verified) VALUES ($1, 'parity-foreign-cash@example.com', 'x', now(), true)`, user)
		parityExec(t, a, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at, updated_at, mode, base_currency)
			VALUES ($1, $2, 'Euro', true, now(), now(), 'actual', 'EUR')`, list, user)
		seedForeignCash(func(sql string, args ...any) { t.Helper(); parityExec(t, a, sql, args...) }, user, list)
		tok := a.Token(user)
		get := func(path string, v any) {
			t.Helper()
			r := a.Do(http.MethodGet, path, tok, nil)
			if r.Status != http.StatusOK {
				t.Fatalf("%s: status %d: %s", path, r.Status, r.Body)
			}
			r.JSON(t, v)
		}

		var nw struct {
			Currency  string   `json:"currency"`
			FxMissing []string `json:"fxMissing"`
			Unpriced  []string `json:"unpriced"`
			Latest    struct {
				Value float64 `json:"value"`
			} `json:"latest"`
			Components []struct {
				Kind  string  `json:"kind"`
				Value float64 `json:"value"`
			} `json:"components"`
		}
		type summaryBody struct {
			BaseCurrency string   `json:"baseCurrency"`
			TotalValue   float64  `json:"totalValue"`
			CashBalance  float64  `json:"cashBalance"`
			FxMissing    []string `json:"fxMissing"`
		}
		var all, single summaryBody
		var dash struct {
			Unpriced []string `json:"unpriced"`
		}
		get("/v1/net-worth", &nw)
		get("/v1/portfolio/summary", &all)
		get("/v1/portfolio/summary?portfolioId="+list.String(), &single)
		get("/v1/dashboard", &dash)

		cash := -1.0
		for _, c := range nw.Components {
			if c.Kind == "cash" {
				cash = c.Value
			}
		}
		if nw.Currency != "EUR" || cash != 200 {
			t.Errorf("net worth %s cash %v, want EUR 200", nw.Currency, cash)
		}
		for name, missing := range map[string][]string{"net worth": nw.FxMissing, "summary": all.FxMissing, "single-portfolio summary": single.FxMissing} {
			if !slices.Contains(missing, "JPY") {
				t.Errorf("%s fxMissing = %v, want JPY in it", name, missing)
			}
		}
		for name, unpriced := range map[string][]string{"net worth": nw.Unpriced, "dashboard": dash.Unpriced} {
			if !slices.Contains(unpriced, foreignCashSymbol) {
				t.Errorf("%s unpriced = %v, want %s in it", name, unpriced, foreignCashSymbol)
			}
		}
		if nw.Latest.Value != all.TotalValue || all.TotalValue != 200 {
			t.Errorf("net worth latest %v, summary totalValue %v; want 200 both", nw.Latest.Value, all.TotalValue)
		}
		if single.BaseCurrency != "EUR" || single.CashBalance != 200 || single.TotalValue != 200 {
			t.Errorf("single-portfolio summary %+v, want EUR cash 200 total 200", single)
		}
	})
}

// The decision to drop changes.ytd agrees with the production builder: run on
// the seeded days at each date, its ytd equals the golden's exactly when the
// decision is to keep comparing it.
func TestParityYTDBaselineInSeededDays(t *testing.T) {
	var golden struct {
		Changes struct {
			YTD struct {
				Absolute float64 `json:"absolute"`
			} `json:"ytd"`
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(parityGoldens[parityPerformance]), &golden); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		day  string
		want bool
	}{
		{"2026-12-31", false},
		{"2027-01-01", true},
		{"2027-01-02", true},
		{"2027-01-03", true},
		{"2027-01-04", false},
	} {
		t.Run(tc.day, func(t *testing.T) {
			now, err := time.Parse("2006-01-02", tc.day)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(15 * time.Hour)
			if got := parityYTDInSeededDays(now); got != tc.want {
				t.Errorf("parityYTDInSeededDays = %v, want %v", got, tc.want)
			}
			var days []portfolio.PerformanceDay
			for back := paritySnapshotDays; back >= 1; back-- {
				a, b := paritySnapshotValues(back)
				days = append(days, portfolio.PerformanceDay{Date: portfolio.AddDays(portfolio.StartOfDay(now), -back), TotalValue: a + b + 200})
			}
			c := portfolio.PerformanceChanges(days, now)
			if c == nil {
				t.Fatal("no changes")
			}
			asGolden := c.YTD != nil && c.YTD.Absolute == golden.Changes.YTD.Absolute
			if asGolden == tc.want {
				t.Errorf("production ytd %+v (golden absolute %v), but the decision to drop it is %v", c.YTD, golden.Changes.YTD.Absolute, tc.want)
			}
		})
	}
}

// Dropping changes.ytd hides that key only: a body without it, or with
// another value in it, then equals the golden, and any other change still
// shows.
func TestParityDropYTD(t *testing.T) {
	golden := parityGoldens[parityPerformance]
	const ytd = `"ytd":{"percent":0.013338564142801098,"absolute":34,"fromDate":"2026-11-30","toDate":"2026-12-02","basis":"ytd"},`
	if strings.Count(golden, ytd) != 1 {
		t.Fatal("the golden no longer holds the ytd literal")
	}
	for name, tc := range map[string]struct {
		body  string
		diffs int
	}{
		"absent":         {strings.Replace(golden, ytd, "", 1), 0},
		"another value":  {strings.Replace(golden, `"absolute":34,"fromDate":"2026-11-30","toDate":"2026-12-02","basis":"ytd"`, `"absolute":17,"fromDate":"2026-12-01","toDate":"2026-12-02","basis":"ytd"`, 1), 0},
		"day changed":    {strings.Replace(golden, `"absolute":17`, `"absolute":18`, 1), 1},
		"inception gone": {strings.Replace(golden, `"sinceInception"`, `"renamed"`, 1), 2},
	} {
		t.Run(name, func(t *testing.T) {
			got := compareGolden(parityPerformance, string(dropYTD(t, []byte(golden))), dropYTD(t, []byte(tc.body)))
			if len(got) != tc.diffs {
				t.Errorf("diffs %v, want %d", got, tc.diffs)
			}
		})
	}
}

// MARK: - golden compare

const parityPerformance = "/v1/portfolio/performance"

// parityYTDInSeededDays reports whether 1 January of now's year (UTC) is
// after the oldest seeded snapshot day.
func parityYTDInSeededDays(now time.Time) bool {
	oldest := portfolio.AddDays(portfolio.StartOfDay(now), -paritySnapshotDays)
	newYear := time.Date(now.UTC().Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	return newYear.After(oldest)
}

// dropYTD is a performance body without changes.ytd.
func dropYTD(t *testing.T, raw []byte) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var body map[string]any
	if err := d.Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if changes, ok := body["changes"].(map[string]any); ok {
		delete(changes, "ytd")
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// parityDateKeys hold a date or a timestamp, from the wall clock or the
// fixture's days relative to today: where the golden holds one, compared by
// shape (both a date, or both an RFC 3339 timestamp), never by value; any
// other golden value (null) is compared exactly. why-moved's asOf is one.
var parityDateKeys = map[string]bool{"asOf": true, "generatedAt": true, "date": true, "fromDate": true, "toDate": true}

// parityAddedKeys are the only top-level keys this branch adds to a flag-off
// body, each null while FX valuation is disabled.
var parityAddedKeys = map[string][]string{
	"/v1/dashboard":           {"currency", "displayCurrencySource"},
	"/v1/dashboard/why-moved": {"currency"},
}

var parityDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func dateShape(v any) string {
	s, ok := v.(string)
	switch {
	case !ok:
		return ""
	case parityDate.MatchString(s):
		return "date"
	}
	if _, err := time.Parse(time.RFC3339, s); err == nil {
		return "timestamp"
	}
	return ""
}

// compareGolden lists every difference between the golden body and got: a
// key of the golden missing or changed (scalars marshaled again and compared
// as bytes, numbers as their literals), an array of another length, or a
// key the golden lacks that is not an allowed, null, added key.
func compareGolden(path, golden string, got []byte) []string {
	decode := func(raw []byte) (any, error) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		err := d.Decode(&v)
		return v, err
	}
	g, err := decode([]byte(golden))
	if err != nil {
		return []string{"golden: " + err.Error()}
	}
	h, err := decode(got)
	if err != nil {
		return []string{"body: " + err.Error()}
	}
	var diffs []string
	var walk func(at string, g, h any)
	walk = func(at string, g, h any) {
		switch gv := g.(type) {
		case map[string]any:
			hv, ok := h.(map[string]any)
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s: object became %T", at, h))
				return
			}
			for _, k := range slices.Sorted(maps.Keys(gv)) {
				hk, ok := hv[k]
				switch {
				case !ok:
					diffs = append(diffs, fmt.Sprintf("%s.%s: missing", at, k))
				case parityDateKeys[k] && dateShape(gv[k]) != "":
					if gs, hs := dateShape(gv[k]), dateShape(hk); gs != hs {
						diffs = append(diffs, fmt.Sprintf("%s.%s: shape %q (%v), golden %q (%v)", at, k, hs, hk, gs, gv[k]))
					}
				default:
					walk(at+"."+k, gv[k], hk)
				}
			}
			for _, k := range slices.Sorted(maps.Keys(hv)) {
				if _, ok := gv[k]; ok {
					continue
				}
				if at == "$" && slices.Contains(parityAddedKeys[path], k) && hv[k] == nil {
					continue
				}
				diffs = append(diffs, fmt.Sprintf("%s.%s: added (%v)", at, k, hv[k]))
			}
		case []any:
			hv, ok := h.([]any)
			if !ok || len(hv) != len(gv) {
				diffs = append(diffs, fmt.Sprintf("%s: array %v, golden %v", at, h, g))
				return
			}
			for i := range gv {
				walk(fmt.Sprintf("%s[%d]", at, i), gv[i], hv[i])
			}
		default:
			gb, _ := json.Marshal(g)
			hb, _ := json.Marshal(h)
			if !bytes.Equal(gb, hb) {
				diffs = append(diffs, fmt.Sprintf("%s: %s, golden %s", at, hb, gb))
			}
		}
	}
	walk("$", g, h)
	// Every added key must be present (and null): its absence is a change too.
	if hv, ok := h.(map[string]any); ok {
		for _, k := range parityAddedKeys[path] {
			if v, ok := hv[k]; !ok || v != nil {
				diffs = append(diffs, fmt.Sprintf("$.%s: %v (present %v), want null", k, v, ok))
			}
		}
	}
	return diffs
}

// parityGoldens are the flag-off bodies GET returns for paritySeed. They were
// first captured at the branch base (1fdcc7a) with the same seeded rows and
// have since been edited by hand.
var parityGoldens = map[string]string{
	"/v1/portfolio/summary":     `{"baseCurrency":"USD","totalValue":2600,"totalCost":2200,"unrealizedPnl":200,"realizedPnl":0,"cashBalance":200,"allocation":[{"symbol":"NOVO-B.CO","value":1400,"currency":"DKK","valueInBase":1400,"baseCurrency":"USD"},{"symbol":"AAPL","value":1000,"currency":"USD","valueInBase":1000,"baseCurrency":"USD"},{"symbol":"CASH","value":200,"currency":"USD","valueInBase":200,"baseCurrency":"USD"}],"dayChange":6,"dayChangePercent":0.23,"unrealizedPnlPercent":9.09,"asOf":"2026-12-03","fx":{"source":null,"asOf":null,"converted":false}}`,
	"/v1/portfolio/performance": `{"baseCurrency":"USD","points":[{"date":"2026-11-30","value":2549,"costBasis":2200,"source":"live"},{"date":"2026-12-01","value":2566,"costBasis":2200,"source":"live"},{"date":"2026-12-02","value":2583,"costBasis":2200,"source":"live"}],"range":"1M","asOf":"2026-12-02","changes":{"day":{"percent":0.006625097427903352,"absolute":17,"fromDate":"2026-12-01","toDate":"2026-12-02","basis":"previousTradingDay"},"ytd":{"percent":0.013338564142801098,"absolute":34,"fromDate":"2026-11-30","toDate":"2026-12-02","basis":"ytd"},"sinceInception":{"percent":0.013338564142801098,"absolute":34,"fromDate":"2026-11-30","toDate":"2026-12-02","basis":"inception"}}}`,
	"/v1/statistics/overview":   `{"generatedAt":"2026-12-03T01:10:33Z","importedStocks":{"totalPositions":2,"totalMarketValue":2400,"totalCostBasis":2200,"totalUnrealizedPnl":200,"totalRealizedPnl":0,"stockSummaries":[{"symbol":"NOVO-B.CO","marketValue":1400,"weightPercent":58.33,"dailyChangePercent":-0.99,"weeklyChangePercent":1.45,"monthlyChangePercent":7.69,"unrealizedPnl":100},{"symbol":"AAPL","marketValue":1000,"weightPercent":41.67,"dailyChangePercent":2.04,"weeklyChangePercent":5.26,"monthlyChangePercent":17.65,"unrealizedPnl":100}],"stockAllocations":[{"symbol":"NOVO-B.CO","value":1400,"weightPercent":58.33},{"symbol":"AAPL","value":1000,"weightPercent":41.67}],"sectorAllocations":[{"sector":"Unknown","value":2400,"weightPercent":100}],"calendarPerformance":[{"date":"2026-10-29","pnl":0,"pnlPercent":0,"isUpDay":true},{"date":"2026-11-03","pnl":70,"pnlPercent":3.37,"isUpDay":true},{"date":"2026-11-26","pnl":180,"pnlPercent":8.37,"isUpDay":true},{"date":"2026-12-02","pnl":64,"pnlPercent":2.75,"isUpDay":true}]},"watchlist":{"totalSymbols":0,"symbolsWithNotes":0,"sectorAllocations":[],"topWatched":[]},"looklist":{"totalIdeas":0,"activeIdeas":0,"ideasWithTarget":0,"ideasByConviction":[]},"market":{"benchmarkSymbol":"SPY","heatmap":[{"symbol":"AAPL","changePercent":2.04},{"symbol":"NOVO-B.CO","changePercent":-0.99}]}}`,
	"/v1/dashboard":             `{"totalValue":2400,"dailyChange":5.99,"dailyChangePercent":0.25,"topPerformers":[{"symbol":"AAPL","change":19.99,"changePercent":2.04},{"symbol":"NOVO-B.CO","change":-14,"changePercent":-0.99}],"bottomPerformers":[{"symbol":"NOVO-B.CO","change":-14,"changePercent":-0.99},{"symbol":"AAPL","change":19.99,"changePercent":2.04}],"sectorAllocation":[{"sector":"Unknown","value":2400,"percent":100}]}`,
	"/v1/dashboard/why-moved":   `{"asOf":"2026-12-03T01:10:33Z","portfolioChangePercent":0.25,"portfolioChangeValue":5.99,"movers":[{"symbol":"AAPL","changePercent":2.04,"contribution":19.99,"weightPercent":41.67},{"symbol":"NOVO-B.CO","changePercent":-0.99,"contribution":-14,"weightPercent":58.33}],"context":{"indices":[],"topics":[]}}`,
	"/v1/reports/overview":      `{"generatedAt":"2026-12-03T01:10:33Z","portfolioStatistics":{"totalPositions":2,"totalMarketValue":2400,"totalCostBasis":2200,"totalUnrealizedPnl":200,"totalRealizedPnl":0,"stockSummaries":[{"symbol":"NOVO-B.CO","marketValue":1400,"weightPercent":58.33,"dailyChangePercent":-0.99,"weeklyChangePercent":1.45,"monthlyChangePercent":7.69,"unrealizedPnl":100},{"symbol":"AAPL","marketValue":1000,"weightPercent":41.67,"dailyChangePercent":2.04,"weeklyChangePercent":5.26,"monthlyChangePercent":17.65,"unrealizedPnl":100}],"stockAllocations":[{"symbol":"NOVO-B.CO","value":1400,"weightPercent":58.33},{"symbol":"AAPL","value":1000,"weightPercent":41.67}],"sectorAllocations":[{"sector":"Unknown","value":2400,"weightPercent":100}],"calendarPerformance":[{"date":"2026-10-29","pnl":0,"pnlPercent":0,"isUpDay":true},{"date":"2026-11-03","pnl":70,"pnlPercent":3.37,"isUpDay":true},{"date":"2026-11-26","pnl":180,"pnlPercent":8.37,"isUpDay":true},{"date":"2026-12-02","pnl":64,"pnlPercent":2.75,"isUpDay":true}]},"monthlySummaries":[],"yearlySummaries":[],"latestPillarSummaries":[],"cashFlow":[]}`,
}

// MARK: - fixture (portable: valid SQL at the branch base 1fdcc7a)

// Fixed identifiers, so the flag-off bodies are comparable across commits.
var (
	parityUser  = uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	parityListA = uuid.MustParse("00000000-0000-4000-8000-0000000000b1")
	parityListB = uuid.MustParse("00000000-0000-4000-8000-0000000000b2")
)

// parityQuote is one stub quote: the provider's answer and the cached row.
type parityQuote struct {
	currency                    string
	price, change, pct, prevClo float64
}

var parityQuotes = map[string]parityQuote{
	"AAPL":      {currency: "USD", price: 100, change: 2, pct: 2.0408163265306123, prevClo: 98},
	"NOVO-B.CO": {currency: "DKK", price: 700, change: -7, pct: -0.9900990099009901, prevClo: 707},
}

// parityEnv points the shared market data service at a stub Finnhub (the
// only stubbed dependency), turns AI off and billing gates open, the same on
// both commits.
func parityEnv(t *testing.T, flag string) {
	t.Helper()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := parityQuotes[strings.ToUpper(r.URL.Query().Get("symbol"))]
		w.Header().Set("Content-Type", "application/json")
		switch {
		case ok && r.URL.Path == "/quote":
			_, _ = fmt.Fprintf(w, `{"c":%v,"d":%v,"dp":%v,"pc":%v}`, q.price, q.change, q.pct, q.prevClo)
		case ok && r.URL.Path == "/stock/profile2":
			_, _ = fmt.Fprintf(w, `{"currency":%q}`, q.currency)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(stub.Close)
	for k, v := range map[string]string{
		"FX_VALUATION_ENABLED": flag,
		"MARKET_PROVIDER":      "finnhub", "FINNHUB_API_KEY": "stub-key", "FINNHUB_BASE_URL": stub.URL,
		"FMP_API_KEY": "", "IBKR_API_BASE_URL": "",
		"BYPASS_BILLING": "true", "BILLING_PREMIUM_EMAILS": "",
		"AI_ENABLED": "false", "AI_API_KEY": "", "ANTHROPIC_API_KEY": "", "OPENAI_API_KEY": "", "OPENROUTER_API_KEY": "",
		"AI_FALLBACK_OPENAI_API_KEY": "", "AI_FALLBACK_OPENROUTER_API_KEY": "",
	} {
		t.Setenv(k, v)
	}
}

// parityApp mounts the production features as features.All builds them
// (portfolio, statistics, dashboard, the reports overview, and net worth
// where it exists), with no override.
func parityApp(t *testing.T) *testutil.App {
	t.Helper()
	keep := map[string]bool{"portfolio": true, "statistics": true, "dashboard": true, "expenses": true, "networth": true}
	var mounted []server.Feature
	for _, f := range features.All(context.Background()) {
		if keep[f.Name()] {
			mounted = append(mounted, f)
		}
	}
	return testutil.NewApp(t, mounted)
}

// paritySnapshotDays is how many days back, from yesterday, have snapshots.
const paritySnapshotDays = 3

// paritySnapshotValues are lists A and B's snapshot market values back days
// ago.
func paritySnapshotValues(back int) (a, b float64) {
	return 1000 - 10*float64(back), 1400 - 7*float64(back)
}

func parityExec(t *testing.T, a *testutil.App, sql string, args ...any) {
	t.Helper()
	if _, err := a.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// paritySeed is Task 3's two-list user, relative to today (UTC) at seed
// time: list A (base USD, default) holds AAPL 10 x 100 USD with 200 USD cash
// and an overdrawn second account the per-account floor ignores; list B
// (base USD) holds NOVO-B.CO 2 x 700 DKK. ECB rates EUR->USD 1.25 and EUR->DKK 7.0
// for the last eight days. Price history for the calendar and the weekly and
// monthly percents, and three days of (unconverted) snapshots per list.
func paritySeed(t *testing.T, a *testutil.App) {
	t.Helper()
	day := func(back int) string { return time.Now().UTC().AddDate(0, 0, -back).Format("2006-01-02") }
	parityExec(t, a, `INSERT INTO users (id, email, password_hash, created_at, is_verified) VALUES ($1, 'parity-one-number@example.com', 'x', now(), true)`, parityUser)
	for _, l := range []struct {
		id        uuid.UUID
		name      string
		isDefault bool
	}{{parityListA, "A", true}, {parityListB, "B", false}} {
		parityExec(t, a, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at, updated_at, mode, base_currency)
			VALUES ($1, $2, $3, $4, now(), now(), 'actual', 'USD')`, l.id, parityUser, l.name, l.isDefault)
	}
	for _, s := range []struct {
		id            string
		list          uuid.UUID
		symbol        string
		shares, price float64
	}{
		{"00000000-0000-4000-8000-0000000000c1", parityListA, "AAPL", 10, 90},
		{"00000000-0000-4000-8000-0000000000c2", parityListB, "NOVO-B.CO", 2, 650},
	} {
		parityExec(t, a, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
			VALUES ($1, $2, $3, $4, $5, '2023-11-14', now(), $6)`, s.id, parityUser, s.symbol, s.shares, s.price, s.list)
	}
	for _, c := range []struct {
		acct, row string
		amount    float64
	}{
		{"00000000-0000-4000-8000-0000000000d1", "00000000-0000-4000-8000-0000000000e1", 200},
		{"00000000-0000-4000-8000-0000000000d2", "00000000-0000-4000-8000-0000000000e2", -50},
	} {
		parityExec(t, a, `INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at, portfolio_id)
			VALUES ($1, $2, $3, 'manual', 'USD', now(), $4)`, c.acct, parityUser, "ext-"+c.acct, parityListA)
		parityExec(t, a, `INSERT INTO cash_balances (id, account_id, currency, balance, as_of, created_at) VALUES ($1, $2, 'USD', $3, $4, now())`,
			c.row, c.acct, c.amount, day(0))
	}
	for _, sym := range []string{"AAPL", "NOVO-B.CO"} {
		q := parityQuotes[sym]
		parityExec(t, a, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at, change, percent_change, previous_close)
			VALUES (gen_random_uuid(), 'finnhub', $1, $2, $3, now(), now(), $4, $5, $6)`, sym, q.currency, q.price, q.change, q.pct, q.prevClo)
	}
	for _, h := range []struct {
		back       int
		aapl, novo float64
	}{{35, 80, 640}, {30, 85, 650}, {7, 95, 690}, {1, 98, 707}} {
		for _, c := range [2]struct {
			symbol string
			close  float64
		}{{"AAPL", h.aapl}, {"NOVO-B.CO", h.novo}} {
			parityExec(t, a, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at)
				VALUES (gen_random_uuid(), $1, $2, $3, $3, $3, $3, now())`, c.symbol, day(h.back), c.close)
		}
	}
	for back := range 8 {
		for _, r := range [2][2]string{{"USD", "1.25"}, {"DKK", "7.0"}} {
			parityExec(t, a, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), $1, 'EUR', $2, $3::numeric)`, day(back), r[0], r[1])
		}
	}
	for back := 1; back <= paritySnapshotDays; back++ {
		marketA, marketB := paritySnapshotValues(back)
		for _, s := range []struct {
			list               uuid.UUID
			market, cost, cash float64
		}{
			{parityListA, marketA, 900, 200},
			{parityListB, marketB, 1300, 0},
		} {
			parityExec(t, a, `INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis,
				cash_balance, position_count, source, priced_symbols, missing_symbols, created_at)
				VALUES (gen_random_uuid(), $1, $2, $3, 'USD', $4, $5, $6, 1, 'live', 1, 0, now())`,
				parityUser, s.list, day(back), s.market, s.cost, s.cash)
		}
	}
}

// parityPaths are the flag-off bodies captured at the branch base, in
// request order.
var parityPaths = []string{
	"/v1/portfolio/summary",
	"/v1/portfolio/performance",
	"/v1/statistics/overview",
	"/v1/dashboard",
	"/v1/dashboard/why-moved",
	"/v1/reports/overview",
}
