package brokers

import "testing"

// An exported note is guarded against running as a formula; importing the file
// again gives the note as it was.
func TestCSVImportTakesTheFormulaGuardOff(t *testing.T) {
	items, errs, err := parseCSVPreview("symbol,shares,notes\nAAPL,1,\"'=core, long term\"\nMSFT,1,'quoted'")
	if err != nil || len(errs) != 0 || len(items) != 2 {
		t.Fatalf("items %+v, errors %+v, %v", items, errs, err)
	}
	if items[0].Notes == nil || *items[0].Notes != "=core, long term" || items[1].Notes == nil || *items[1].Notes != "'quoted'" {
		t.Errorf("notes %v and %v", items[0].Notes, items[1].Notes)
	}
}
