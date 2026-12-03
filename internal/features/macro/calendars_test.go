package macro

import (
	"reflect"
	"regexp"
	"sort"
	"testing"
	"time"
)

func TestReleasesCarryTimes(t *testing.T) {
	got := Releases("2026-12-17", "2026-12-17")
	found := false
	for _, r := range got {
		if r.Key == "ecb" && r.Time == "14:15" && r.Timezone == "Europe/Berlin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ecb 14:15 Europe/Berlin missing: %+v", got)
	}
	hhmm := regexp.MustCompile(`^\d{2}:\d{2}$`)
	all := Releases("2026-01-01", "2027-12-31")
	if len(all) == 0 {
		t.Fatal("no releases")
	}
	for _, r := range all {
		if _, err := time.LoadLocation(r.Timezone); err != nil {
			t.Errorf("%s: bad zone %q", r.Key, r.Timezone)
		}
		if r.Time != "" && !hhmm.MatchString(r.Time) {
			t.Errorf("%s: bad time %q", r.Key, r.Time)
		}
	}
}

// TestWorldEventsUnchanged pins WorldEvents to the table walk it replaced.
func TestWorldEventsUnchanged(t *testing.T) {
	fomcEnds := make([]string, len(FOMCMeetings))
	for i, m := range FOMCMeetings {
		fomcEnds[i] = m.EndDate
	}
	tables := []struct {
		name  string
		dates []string
	}{
		{"US CPI release", BLSReleaseDates},
		{"Fed rate decision (FOMC)", fomcEnds},
		{"ECB rate decision", ecbDecisions},
		{"Euro-area inflation flash (HICP)", hicpFlash},
		{"Bank of Japan rate decision", bojDecisions},
		{"Japan CPI release", japanCPI},
		{"China CPI release", chinaCPI},
	}
	want := []WorldEvent{}
	for _, tb := range tables {
		for _, d := range tb.dates {
			if d >= "2026-01-01" && d <= "2026-12-31" {
				want = append(want, WorldEvent{Date: d, Name: tb.name})
			}
		}
	}
	sort.SliceStable(want, func(i, j int) bool {
		if want[i].Date != want[j].Date {
			return want[i].Date < want[j].Date
		}
		return want[i].Name < want[j].Name
	})
	if got := WorldEvents("2026-01-01", "2026-12-31"); !reflect.DeepEqual(got, want) {
		t.Fatalf("WorldEvents changed:\n got %v\nwant %v", got, want)
	}
}
