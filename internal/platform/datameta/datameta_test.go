package datameta

import (
	"encoding/json"
	"testing"
	"time"

	"norviq-api/internal/apijson"
)

func TestMetaJSON(t *testing.T) {
	updated := apijson.NewTime(time.Date(2026, 11, 16, 8, 30, 0, 0, time.UTC))
	// Same second, in another zone and with a fraction: the wire value is the same.
	zoned := apijson.NewTime(time.Date(2026, 11, 16, 10, 30, 0, 123456789, time.FixedZone("UTC+2", 2*60*60)))
	for name, tc := range map[string]struct {
		meta Meta
		want string
	}{
		"quarterly": {
			meta: Meta{
				Source:    "SEC Form 13F",
				SourceURL: "https://www.sec.gov/data-research/sec-markets-data/form-13f-data-sets",
				AsOf:      "2026-09-30",
				UpdatedAt: zoned,
				Cadence:   Quarterly,
				Stale:     true,
				Notice:    "Filed up to 45 days after the quarter ends.",
			},
			want: `{"source":"SEC Form 13F","sourceUrl":"https://www.sec.gov/data-research/sec-markets-data/form-13f-data-sets","asOf":"2026-09-30","updatedAt":"2026-11-16T08:30:00Z","cadence":"quarterly","stale":true,"notice":"Filed up to 45 days after the quarter ends."}`,
		},
		"optional fields empty": {
			meta: Meta{Source: "ECB", AsOf: "2026-11-16", UpdatedAt: updated, Cadence: Daily},
			want: `{"source":"ECB","asOf":"2026-11-16","updatedAt":"2026-11-16T08:30:00Z","cadence":"daily","stale":false}`,
		},
	} {
		got, err := json.Marshal(tc.meta)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
}

func TestCadenceValues(t *testing.T) {
	for got, want := range map[Cadence]string{
		Intraday: "intraday", Daily: "daily", TwiceMonthly: "twice-monthly",
		Monthly: "monthly", Quarterly: "quarterly", Static: "static",
	} {
		if string(got) != want {
			t.Errorf("cadence %q, want %q", got, want)
		}
	}
}
