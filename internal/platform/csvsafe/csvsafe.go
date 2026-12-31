// Package csvsafe keeps spreadsheet apps from running a cell as a formula.
package csvsafe

import "strings"

// EscapeFormulaCell prefixes a single quote to a cell that starts with =, +,
// -, @, a tab or a carriage return, so Excel and Sheets read it as text. The
// stored value is untouched; call this only when writing an export.
func EscapeFormulaCell(s string) string {
	if startsFormula(s) {
		return "'" + s
	}
	return s
}

// UnescapeFormulaCell takes back what EscapeFormulaCell did, for a file that
// is imported again.
func UnescapeFormulaCell(s string) string {
	if strings.HasPrefix(s, "'") && startsFormula(s) {
		return s[1:]
	}
	return s
}

// startsFormula also looks behind single quotes: text that looks escaped gets
// one more, so that unescaping gives it back as it was.
func startsFormula(s string) bool {
	s = strings.TrimLeft(s, "'")
	if s == "" {
		return false
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return true
	}
	return false
}
