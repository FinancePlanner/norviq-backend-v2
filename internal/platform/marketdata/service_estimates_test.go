package marketdata

import (
	"context"
	"testing"
	"time"
)

func TestExpectedYears(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	at := func(dates ...string) []AnalystEstimatesResponse {
		rows := make([]AnalystEstimatesResponse, 0, len(dates))
		for _, d := range dates {
			rows = append(rows, AnalystEstimatesResponse{Date: d})
		}
		return rows
	}
	for name, tc := range map[string]struct {
		rows     []AnalystEstimatesResponse
		reported string
		want     []string
	}{
		"newest first":                   {at("2028-01-25", "2027-01-25"), "2026-01-25", []string{"2027-01-25", "2028-01-25"}},
		"reported years are left out":    {at("2025-12-27", "2026-12-26", "2024-12-28"), "2025-12-27", []string{"2026-12-26"}},
		"the same year a few days later": {at("2026-01-31", "2027-01-31"), "2026-01-25", []string{"2027-01-31"}},
		"the current year is missing":    {at("2028-01-25", "2029-01-25"), "2026-01-25", nil},
		"a year in between is missing":   {at("2027-01-25", "2029-01-25"), "2026-01-25", []string{"2027-01-25"}},
		"ended, not reported yet":        {at("2026-01-25", "2027-01-25"), "2025-01-26", []string{"2026-01-25", "2027-01-25"}},
		"not reported for long":          {at("2024-12-31", "2025-12-31"), "2023-12-31", nil},
		"no estimates":                   {nil, "2026-01-25", nil},
		"no date":                        {at("2027-01-25"), "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := expectedYears(tc.rows, tc.reported, now)
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i].Date != tc.want[i] {
					t.Errorf("year %d: %s, want %s", i, got[i].Date, tc.want[i])
				}
			}
		})
	}
}

func TestGrowthFromALossIsNone(t *testing.T) {
	if got := growthFrom(f(-1), f(2)); got != nil {
		t.Errorf("growth from a loss: %v", *got)
	}
	if got := growthFrom(f(2), f(-1)); got == nil || !near(*got, -1.5, 1e-9) {
		t.Errorf("growth into a loss: %v", got)
	}
}

// analysisFixture is a made-up company in early January 2027: its year ends
// in that month, with 200 billion in the last reported year, 400 expected of
// the current one and 700 of the next.
func analysisFixture(t *testing.T) *fixture {
	t.Helper()
	fx := newFixture(t, true, true)
	fx.svc.Now = func() time.Time { return time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC) }
	fx.stub.on("/quote", 200, map[string]any{"c": 135.0, "d": 1.5, "dp": 1.1, "h": 136, "l": 133, "o": 134, "pc": 133.5, "t": float64(time.Now().Unix())})
	fx.stub.on("/stock/profile2", 200, map[string]any{"currency": "USD", "shareOutstanding": 24000.0})
	fx.stub.on("/stock/metric", 200, map[string]any{"symbol": "AAPL", "metric": map[string]any{"peTTM": 14.5, "forwardPE": 14.0}})
	fx.stub.on("/stable/ratios-ttm", 200, []map[string]any{{"symbol": "AAPL", "netProfitMarginTTM": 0.625}})
	fx.stub.on("/stable/financial-growth", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2026-01-25", "revenueGrowth": 0.65, "epsgrowth": 0.66},
		{"symbol": "AAPL", "date": "2025-01-26", "revenueGrowth": 1.14, "epsgrowth": 1.45},
	})
	fx.stub.on("/stable/balance-sheet-statement", 200, []map[string]any{{"symbol": "AAPL", "date": "2026-01-25"}})
	fx.stub.on("/stable/income-statement", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2026-01-25", "reportedCurrency": "USD", "revenue": 200e9},
	})
	fx.stub.on("/stable/analyst-estimates", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2031-01-25", "revenueAvg": 950e9, "epsAvg": 21.0},
		{"symbol": "AAPL", "date": "2030-01-25", "revenueAvg": 1000e9, "epsAvg": 26.0},
		{"symbol": "AAPL", "date": "2029-01-25", "revenueAvg": 900e9, "epsAvg": 22.0},
		{"symbol": "AAPL", "date": "2028-01-25", "revenueAvg": 700e9, "epsAvg": 17.0},
		{"symbol": "AAPL", "date": "2027-01-25", "revenueAvg": 400e9, "epsAvg": 10.0},
	})
	return fx
}

func TestAnalysisTakesWhatIsExpectedFromEstimates(t *testing.T) {
	fx := analysisFixture(t)
	got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]struct {
		got  *float64
		want float64
	}{
		"current year's revenue growth": {got.CurrentYearExpectedRevenueGrowth, 1},
		"next year's revenue growth":    {got.NextYearRevenueGrowth, 0.75},
		"next year's EPS growth":        {got.NextYearEPSGrowth, 0.7},
		"two-year forward P/E":          {got.TwoYearForwardPE, 14 / 1.7},
		"two-year revenue stack":        {got.TwoYearStackExpectedRevenueGrowth, 2.5},
		"last year's revenue growth":    {got.LastYearRevenueGrowth, 1.14},
	} {
		if v.got == nil {
			t.Errorf("%s: none, want %v", name, v.want)
		} else if !near(*v.got, v.want, 1e-9) {
			t.Errorf("%s: %v, want %v", name, *v.got, v.want)
		}
	}

	if got.TwoYearStackExpectedEPSGrowth != nil {
		t.Errorf("a stack of reported and estimated EPS: %v", *got.TwoYearStackExpectedEPSGrowth)
	}

	if got.BaseYear == nil || *got.BaseYear != 2027 {
		t.Errorf("base year %v, want 2027", got.BaseYear)
	}
	// The fifth year has no estimate: it grows at the terminal rate at least.
	want := []float64{700e9, 900e9, 1000e9, 950e9, 950e9 * 1.025}
	if len(got.YearlyProjections) != len(want) {
		t.Fatalf("%d projections, want %d", len(got.YearlyProjections), len(want))
	}
	for i, p := range got.YearlyProjections {
		if p.Year != 2028+i || !near(p.Revenue/1e9, want[i]/1e9, 1e-6) {
			t.Errorf("projection %d: %d %v, want %d %v", i, p.Year, p.Revenue, 2028+i, want[i])
		}
	}
	// Worked out apart from this code.
	if got.DCFBasePrice == nil || !near(*got.DCFBasePrice, 147.185, 0.01) {
		t.Errorf("fair value %v, want about 147.19", got.DCFBasePrice)
	}
	if got.DCFBearPrice == nil || got.DCFBullPrice == nil || *got.DCFBearPrice >= *got.DCFBasePrice || *got.DCFBullPrice <= *got.DCFBasePrice {
		t.Errorf("range %v to %v around %v", got.DCFBearPrice, got.DCFBullPrice, got.DCFBasePrice)
	}

	if _, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/stable/income-statement", "/stable/balance-sheet-statement", "/stable/analyst-estimates"} {
		if n := fx.stub.count(path); n != 1 {
			t.Errorf("%s asked %d times for two analyses, want 1", path, n)
		}
	}
}

// The growth of a year already reported is never given for an expected one.
func TestAnalysisWithoutEstimatesExpectsNothing(t *testing.T) {
	for name, body := range map[string]any{
		"none":                  []map[string]any{},
		"only the far years":    []map[string]any{{"symbol": "AAPL", "date": "2031-01-25", "revenueAvg": 950e9}, {"symbol": "AAPL", "date": "2030-01-25", "revenueAvg": 1000e9}},
		"only the current year": []map[string]any{{"symbol": "AAPL", "date": "2027-01-25", "revenueAvg": 400e9, "epsAvg": 10.0}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := analysisFixture(t)
			fx.stub.on("/stable/analyst-estimates", 200, body)
			got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
			if err != nil {
				t.Fatal(err)
			}
			for field, v := range map[string]*float64{
				"next year's EPS growth": got.NextYearEPSGrowth, "next year's revenue growth": got.NextYearRevenueGrowth,
				"two-year forward P/E": got.TwoYearForwardPE, "two-year EPS stack": got.TwoYearStackExpectedEPSGrowth,
				"two-year revenue stack": got.TwoYearStackExpectedRevenueGrowth,
				"fair value":             got.DCFBasePrice, "low fair value": got.DCFBearPrice, "high fair value": got.DCFBullPrice,
			} {
				if v != nil {
					t.Errorf("%s: %v", field, *v)
				}
			}
			// The row was read: the current year is known, the next is not.
			if known := got.CurrentYearExpectedRevenueGrowth != nil; known != (name == "only the current year") {
				t.Errorf("current year's growth %v", got.CurrentYearExpectedRevenueGrowth)
			}
			if len(got.YearlyProjections) != 0 {
				t.Errorf("projections %+v", got.YearlyProjections)
			}
			if got.LastYearRevenueGrowth == nil || got.ForwardPE == nil {
				t.Errorf("the reported figures are gone: %+v", got)
			}
		})
	}
}

// Estimates in another currency than the price give growth, not amounts.
func TestAnalysisDoesNotMixCurrencies(t *testing.T) {
	fx := analysisFixture(t)
	fx.stub.on("/stable/income-statement", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2026-01-25", "reportedCurrency": "TWD", "revenue": 200e9},
	})
	got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
	if err != nil {
		t.Fatal(err)
	}
	// Price times shares, over the P/E and the margin.
	base := 135.0 * 24e9 / 14.5 / 0.625
	if got.DCFBasePrice != nil {
		t.Errorf("fair value %v from two currencies", *got.DCFBasePrice)
	}
	if len(got.YearlyProjections) != 5 || !near(got.YearlyProjections[0].Revenue/1e9, base*1.75/1e9, 1e-6) {
		t.Errorf("projections %+v, want the first at %v", got.YearlyProjections, base*1.75)
	}
}

// In June the current year ends within eight months: it is the first year
// ahead, and the projections start from the reported one.
func TestProjectionsStartFromTheYearEndNearestToNow(t *testing.T) {
	fx := analysisFixture(t)
	fx.svc.Now = func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }
	got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseYear == nil || *got.BaseYear != 2026 || len(got.YearlyProjections) != 5 ||
		got.YearlyProjections[0].Year != 2027 || !near(got.YearlyProjections[0].Revenue/1e9, 400, 1e-6) ||
		!near(got.YearlyProjections[4].Revenue/1e9, 950, 1e-6) {
		t.Errorf("base %v, projections %+v", got.BaseYear, got.YearlyProjections)
	}
	if got.DCFBasePrice == nil || !near(*got.DCFBasePrice, 134.541, 0.01) {
		t.Errorf("fair value %v, want about 134.54", got.DCFBasePrice)
	}
	if got.NextYearRevenueGrowth == nil || !near(*got.NextYearRevenueGrowth, 0.75, 1e-9) {
		t.Errorf("next year's growth %v", got.NextYearRevenueGrowth)
	}
}

func TestGrowthAheadStaysFinite(t *testing.T) {
	year := func(revenue, eps float64) AnalystEstimatesResponse {
		return AnalystEstimatesResponse{RevenueAvg: &revenue, EpsAvg: &eps}
	}
	got := growthAhead([]AnalystEstimatesResponse{year(100, 10), year(105, -4), year(110, 2), year(1, 2)})
	want := []expectedGrowth{{0.05, -0.9}, {110.0/105 - 1, 110.0/105 - 1}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range got {
		if !near(got[i].revenue, want[i].revenue, 1e-9) || !near(got[i].netIncome, want[i].netIncome, 1e-9) {
			t.Errorf("year %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A fund has no statements: the answer "none" is kept like any other.
func TestAnalysisAsksOnceForStatementsThatDoNotExist(t *testing.T) {
	fx := analysisFixture(t)
	fx.stub.on("/stable/balance-sheet-statement", 200, []map[string]any{})
	fx.stub.on("/stable/income-statement", 200, []map[string]any{})
	for range 2 {
		got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.YearlyProjections) != 0 || got.DCFBasePrice != nil {
			t.Errorf("projections without a reported year: %+v", got.YearlyProjections)
		}
	}
	for _, path := range []string{"/stable/income-statement", "/stable/balance-sheet-statement"} {
		if n := fx.stub.count(path); n != 1 {
			t.Errorf("%s asked %d times, want 1", path, n)
		}
	}
}

// Who asks for few years must not leave few years for who asks next.
func TestAnalystEstimatesKeepAllYearsForTheNextCaller(t *testing.T) {
	fx := analysisFixture(t)
	few, err := fx.svc.AnalystEstimates(context.Background(), "AAPL", "annual", nil, ptr(2))
	if err != nil || len(few) != 2 {
		t.Fatalf("%d rows, %v", len(few), err)
	}
	all, err := fx.svc.AnalystEstimates(context.Background(), "AAPL", "annual", nil, nil)
	if err != nil || len(all) != 5 {
		t.Fatalf("%d rows, want 5, %v", len(all), err)
	}
	if n := fx.stub.count("/stable/analyst-estimates"); n != 1 {
		t.Errorf("asked %d times, want 1", n)
	}
	// Another page is another answer, and does not replace the first.
	fx.stub.on("/stable/analyst-estimates", 200, []map[string]any{{"symbol": "AAPL", "date": "2020-01-25"}})
	if second, err := fx.svc.AnalystEstimates(context.Background(), "AAPL", "annual", ptr(1), nil); err != nil || len(second) != 1 {
		t.Fatalf("second page: %d rows, %v", len(second), err)
	}
	fx.cache.RemoveAll()
	if again, err := fx.svc.AnalystEstimates(context.Background(), "AAPL", "annual", nil, nil); err != nil || len(again) != 5 {
		t.Fatalf("first page after the second: %d rows, %v", len(again), err)
	}
}
