package filings

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"
)

const anthropic = 2130357

// The quarters are from another table of the prospectus.
func TestProspectusAgreesWithItsQuarters(t *testing.T) {
	c, ok := annualize(prospectuses[anthropic], at("2026-12-30"))
	if !ok || c.End != "2026-09-30" || c.Filed != "2026-11-19" {
		t.Fatalf("%+v %v", c, ok)
	}
	for name, got := range map[string][2]float64{
		"revenue":    {c.Revenue[0].Value, 2_040e6 + 4_731e6 + 11_555e6 + 16_956e6},
		"net income": {c.NetIncome[0].Value, -16_858e6 - 14_439e6 - 66_309e6 - 23_291e6},
		"operating":  {*c.OperatingIncome, -4_096e6},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %.0f, want %.0f", name, got[0], got[1])
		}
	}
}

// A new company's file has no tag we use, or there is no file at all.
func TestAnnualizedFromProspectus(t *testing.T) {
	for name, body := range map[string]string{
		"no file":       "",
		"only the fees": `{"cik":2130357,"facts":{"ffd":{"TtlFeeAmt":{"units":{"USD":[{"end":"2026-11-19","val":1,"form":"424B4","filed":"2026-11-19"}]}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newClient(t, &sec{fail: func(w http.ResponseWriter, _ int32) bool {
				if body == "" {
					return false
				}
				_, _ = fmt.Fprint(w, body)
				return true
			}})
			c.s.Now = func() time.Time { return at("2026-12-30") }
			got, err := c.Annualized(t.Context(), "ANT")
			if err != nil || got.End != "2026-09-30" || got.Revenue[0].Value != 35_282e6 {
				t.Fatalf("%+v %v", got, err)
			}
			c.s.Cache = &memCache{m: map[string][]byte{}}
			c.s.Now = func() time.Time { return at("2027-04-09") }
			if got, err := c.Annualized(t.Context(), "ANT"); !errors.Is(err, ErrNotCovered) {
				t.Fatalf("old prospectus: %+v %v", got, err)
			}
		})
	}
}

// The first annual report replaces the prospectus. The twelve months of a
// quarter earlier still come from it. A company that grows this fast stays
// refused all the same until the market data provider has the new figures too.
func TestAnnualReportReplacesProspectus(t *testing.T) {
	const filed = "2027-02-26"
	facts := maps.Clone(prospectuses[anthropic])
	add := func(tag string, before, year float64) {
		facts[tag] = append(append([]fact{}, facts[tag]...),
			fact{Start: "2025-01-01", End: "2025-12-31", Value: before, Form: "10-K", Filed: filed},
			fact{Start: "2026-01-01", End: "2026-12-31", Value: year, Form: "10-K", Filed: filed})
	}
	add(TagRevenues, 4_585e6, 55_000e6)
	add("NetIncomeLoss", -41_965e6, -110_000e6)
	add("OperatingIncomeLoss", -8_060e6, 900e6)
	c, ok := annualize(facts, at("2027-03-01"))
	if !ok || c.End != "2026-12-31" || c.Filed != filed || c.Revenue[0].Value != 55_000e6 ||
		c.NetIncome[0].Value != -110_000e6 || *c.OperatingIncome != 900e6 {
		t.Fatalf("%+v %v", c, ok)
	}
	if b := c.Revenue[0].Before; b == nil || *b != 35_282e6 {
		t.Errorf("a quarter earlier = %v", b)
	}
}
