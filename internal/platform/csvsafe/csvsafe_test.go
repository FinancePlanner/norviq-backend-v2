package csvsafe

import "testing"

func TestExportEscapesFormulaCell(t *testing.T) {
	cases := map[string]string{
		`=HYPERLINK("x")`: `'=HYPERLINK("x")`,
		"+1":              "'+1",
		"-1":              "'-1",
		"@SUM(A1)":        "'@SUM(A1)",
		"\tx":             "'\tx",
		"\rx":             "'\rx",
		"AAPL":            "AAPL",
		"":                "",
		"a=b":             "a=b",
		"'-5 test":        "''-5 test",
		"''=1":            "'''=1",
		"'n Sync":         "'n Sync",
	}
	for in, want := range cases {
		if got := EscapeFormulaCell(in); got != want {
			t.Errorf("EscapeFormulaCell(%q) = %q, want %q", in, got, want)
		}
		if got := UnescapeFormulaCell(want); got != in {
			t.Errorf("UnescapeFormulaCell(%q) = %q, want %q", want, got, in)
		}
	}
	for _, s := range []string{"'", "'n Sync", "'quoted'"} {
		if got := UnescapeFormulaCell(s); got != s {
			t.Errorf("UnescapeFormulaCell(%q) = %q, want it unchanged", s, got)
		}
	}
}
