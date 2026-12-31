package tax

import "testing"

// A symbol can't run as a formula in a tax file, and a loss stays a number.
func TestTaxFilesGuardText(t *testing.T) {
	if got, want := csvJoin(`=A1`, "-12.50", "AAPL"), `"'=A1","-12.50","AAPL"`; got != want {
		t.Errorf("report row %s, want %s", got, want)
	}
	if got, want := filingCSVRow(`=HYPERLINK("x")`, "-12.50", "AAPL"), `"'=HYPERLINK(""x"")",-12.50,AAPL`; got != want {
		t.Errorf("filing row %s, want %s", got, want)
	}
}
