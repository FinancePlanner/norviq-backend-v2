package filings

// formProspectus marks the facts below. The SEC's files never use it.
const formProspectus = "prospectus"

// prospectuses are the figures of companies too new to have filed a quarterly
// or annual report. The SEC's files have none for them, so they are copied by
// hand from the final prospectus, in US dollars: the last full year, this year
// so far, and the same part of last year.
//
// They are read together with the SEC's file and need no clean-up: the first
// report in that file ends later and so replaces them, and without one they
// expire like any other old report (maxAge).
var prospectuses = map[int]map[string][]fact{
	// Anthropic, PBC (ANT): 424B4 of 19 November 2026, accession number
	// 0001628280-26-074944, consolidated statements of operations.
	2130357: {
		TagRevenues:           prospectusFacts("2026-11-19", 4_585e6, 2_545e6, 33_242e6),
		"NetIncomeLoss":       prospectusFacts("2026-11-19", -41_965e6, -25_107e6, -104_039e6),
		"OperatingIncomeLoss": prospectusFacts("2026-11-19", -8_060e6, -5_224e6, -1_260e6),
	},
}

// prospectusFacts are the amounts of 2025, and of the first nine months of
// 2025 and of 2026.
func prospectusFacts(filed string, year, before, soFar float64) []fact {
	return []fact{
		{Start: "2025-01-01", End: "2025-12-31", Value: year, Form: formProspectus, Filed: filed},
		{Start: "2025-01-01", End: "2025-09-30", Value: before, Form: formProspectus, Filed: filed},
		{Start: "2026-01-01", End: "2026-09-30", Value: soFar, Form: formProspectus, Filed: filed},
	}
}
