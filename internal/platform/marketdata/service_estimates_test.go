package marketdata

import (
	"context"
	"testing"
	"time"
)

func TestExpectedYears(t *testing.T) {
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
		"no estimates":                   {nil, "2026-01-25", nil},
		"no date":                        {at("2027-01-25"), "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := expectedYears(tc.rows, tc.reported)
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

// analysisFixture is a company that made 216 billion in its last year and is
// expected to make 424 in the current one and 729 in the next.
func analysisFixture(t *testing.T) *fixture {
	t.Helper()
	fx := newFixture(t, true, true)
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
		{"symbol": "AAPL", "date": "2026-01-25", "reportedCurrency": "USD", "revenue": 216e9},
	})
	fx.stub.on("/stable/analyst-estimates", 200, []map[string]any{
		{"symbol": "AAPL", "date": "2031-01-25", "revenueAvg": 978e9, "epsAvg": 20.95},
		{"symbol": "AAPL", "date": "2030-01-25", "revenueAvg": 1018e9, "epsAvg": 25.79},
		{"symbol": "AAPL", "date": "2029-01-25", "revenueAvg": 926e9, "epsAvg": 21.70},
		{"symbol": "AAPL", "date": "2028-01-25", "revenueAvg": 729e9, "epsAvg": 16.51},
		{"symbol": "AAPL", "date": "2027-01-25", "revenueAvg": 424e9, "epsAvg": 9.64},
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
		"current year's revenue growth": {got.CurrentYearExpectedRevenueGrowth, 424.0/216 - 1},
		"next year's revenue growth":    {got.NextYearRevenueGrowth, 729.0/424 - 1},
		"next year's EPS growth":        {got.NextYearEPSGrowth, 16.51/9.64 - 1},
		"two-year forward P/E":          {got.TwoYearForwardPE, 14 * 9.64 / 16.51},
		"two-year revenue stack":        {got.TwoYearStackExpectedRevenueGrowth, 729.0/216 - 1},
		"last year's revenue growth":    {got.LastYearRevenueGrowth, 1.14},
	} {
		if v.got == nil {
			t.Errorf("%s: none, want %v", name, v.want)
		} else if !near(*v.got, v.want, 1e-9) {
			t.Errorf("%s: %v, want %v", name, *v.got, v.want)
		}
	}

	if got.BaseYear == nil || *got.BaseYear != 2027 {
		t.Errorf("base year %v, want 2027", got.BaseYear)
	}
	// The fifth year has no estimate: it grows at the terminal rate at least.
	want := []float64{729e9, 926e9, 1018e9, 978e9, 978e9 * 1.025}
	if len(got.YearlyProjections) != len(want) {
		t.Fatalf("%d projections, want %d", len(got.YearlyProjections), len(want))
	}
	for i, p := range got.YearlyProjections {
		if p.Year != 2028+i || !near(p.Revenue/1e9, want[i]/1e9, 1e-6) {
			t.Errorf("projection %d: %d %v, want %d %v", i, p.Year, p.Revenue, 2028+i, want[i])
		}
	}
	// Worked out apart from this code.
	if got.DCFBasePrice == nil || !near(*got.DCFBasePrice, 152, 1) {
		t.Errorf("fair value %v, want about 152", got.DCFBasePrice)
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
		"only the far years":    []map[string]any{{"date": "2031-01-25", "revenueAvg": 978e9}, {"date": "2030-01-25", "revenueAvg": 1018e9}},
		"only the current year": []map[string]any{{"date": "2027-01-25", "revenueAvg": 424e9, "epsAvg": 9.64}},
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
		{"symbol": "AAPL", "date": "2026-01-25", "reportedCurrency": "TWD", "revenue": 216e9},
	})
	got, err := fx.svc.Analysis(context.Background(), "AAPL", AnalysisParams{})
	if err != nil {
		t.Fatal(err)
	}
	// Price times shares, over the P/E and the margin.
	base := 135.0 * 24e9 / 14.5 / 0.625
	if len(got.YearlyProjections) != 5 || !near(got.YearlyProjections[0].Revenue/1e9, base*729/424/1e9, 1e-6) {
		t.Errorf("projections %+v, want the first at %v", got.YearlyProjections, base*729/424)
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
}
