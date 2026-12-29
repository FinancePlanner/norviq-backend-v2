package thirteenf

import (
	"maps"
	"testing"
)

func TestEffective(t *testing.T) {
	q2, q3 := date(2026, 6, 30), date(2026, 9, 30)
	filing := func(acc, typ, amendment string, day int) Filing {
		return Filing{Accession: acc, CIK: "7", Type: typ, Amendment: amendment, Period: q3, Filed: date(2026, 10, day)}
	}
	original := filing("o", "13F-HR", "", 1)
	restated := filing("r", "13F-HR/A", "RESTATEMENT", 2)
	added := filing("n", "13F-HR/A", "NEW HOLDINGS", 3)
	older := filing("old", "13F-HR", "", 1)
	older.Period = q2
	// From a later file, for the older period.
	late := filing("late", "13F-HR/A", "RESTATEMENT", 1)
	late.Period, late.Filed = q2, date(2027, 1, 5)
	other := filing("x", "13F-HR", "", 1)
	other.CIK = "8"

	for _, tc := range []struct {
		name    string
		filings []Filing
		want    map[string]string
	}{
		{"original only", []Filing{original}, map[string]string{"o": "7"}},
		{"restatement replaces", []Filing{restated, original}, map[string]string{"r": "7"}},
		{"new holdings add", []Filing{added, original}, map[string]string{"o": "7", "n": "7"}},
		{"restatement then new holdings", []Filing{added, restated, original}, map[string]string{"r": "7", "n": "7"}},
		{"second original replaces", []Filing{original, filing("o2", "13F-HR", "", 4)}, map[string]string{"o2": "7"}},
		{"same day goes by accession", []Filing{filing("b", "13F-HR", "", 1), filing("a", "13F-HR", "", 1)}, map[string]string{"b": "7"}},
		{"same day restatement with the lower accession", []Filing{filing("a", "13F-HR/A", "RESTATEMENT", 1), original}, map[string]string{"a": "7"}},
		{"same day new holdings with the lower accession", []Filing{filing("a", "13F-HR/A", "NEW HOLDINGS", 1), original}, map[string]string{"a": "7", "o": "7"}},
		{"original marked new holdings", []Filing{original, filing("o2", "13F-HR", "NEW HOLDINGS", 4)}, map[string]string{"o2": "7"}},
		{"notice keeps nothing", []Filing{filing("nt", "13F-NT", "", 1), filing("nta", "13F-NT/A", "NEW HOLDINGS", 2)}, map[string]string{}},
		{"notice cancels nothing", []Filing{original, filing("nt", "13F-NT", "", 2)}, map[string]string{"o": "7"}},
		{"other managers apart", []Filing{original, other}, map[string]string{"o": "7", "x": "8"}},
		{"other periods left out", []Filing{older}, map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Effective(tc.filings, q3); !maps.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("later file amends the older period", func(t *testing.T) {
		files := []Filing{older, original, late}
		if got := Effective(files, q2); !maps.Equal(got, map[string]string{"late": "7"}) {
			t.Fatalf("q2 = %v", got)
		}
		if got := Effective(files, q3); !maps.Equal(got, map[string]string{"o": "7"}) {
			t.Fatalf("q3 = %v", got)
		}
	})
}
