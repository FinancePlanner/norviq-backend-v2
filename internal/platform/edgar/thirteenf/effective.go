package thirteenf

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Effective picks the filings that make up each manager's holdings for one
// period, as accession to CIK. all holds the filings of every file read, as
// an amendment can arrive long after the period it amends.
//
// In order of filing, an original or a restatement replaces what the manager
// had and new holdings add to it. A notice (13F-NT) reports no holdings, so it
// neither adds nor takes away.
func Effective(all []Filing, period time.Time) map[string]string {
	var holdings []Filing
	for i := range all {
		if f := &all[i]; f.Period.Equal(period) && strings.HasPrefix(f.Type, "13F-HR") {
			holdings = append(holdings, *f)
		}
	}
	slices.SortFunc(holdings, func(a, b Filing) int {
		return cmp.Or(
			a.Filed.Compare(b.Filed),
			// "13F-HR" sorts before "13F-HR/A": on one day the original comes
			// first, whatever the accessions of the two filing agents.
			cmp.Compare(a.Type, b.Type),
			cmp.Compare(a.Accession, b.Accession),
		)
	})

	byManager := map[string][]string{}
	for i := range holdings {
		f := &holdings[i]
		// A few originals are marked NEW HOLDINGS; they are still originals.
		if f.Type == "13F-HR/A" && f.Amendment == "NEW HOLDINGS" {
			byManager[f.CIK] = append(byManager[f.CIK], f.Accession)
			continue
		}
		byManager[f.CIK] = []string{f.Accession}
	}

	effective := map[string]string{}
	for cik, accessions := range byManager {
		for _, accession := range accessions {
			effective[accession] = cik
		}
	}
	return effective
}
