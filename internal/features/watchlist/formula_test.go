package watchlist

import "testing"

// An exported note is guarded against running as a formula; importing the file
// again gives the note as it was.
func TestCSVImportTakesTheFormulaGuardOff(t *testing.T) {
	rows, errs, err := parseCSV("symbol,note\nAAPL,\"'- wait for earnings\"\nMSFT,'quoted'")
	if err != nil || len(errs) != 0 || len(rows) != 2 {
		t.Fatalf("rows %+v, errors %+v, %v", rows, errs, err)
	}
	if rows[0].notes == nil || *rows[0].notes != "- wait for earnings" || rows[1].notes == nil || *rows[1].notes != "'quoted'" {
		t.Errorf("notes %v and %v", rows[0].notes, rows[1].notes)
	}
}
