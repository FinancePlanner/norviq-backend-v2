package dataexport

import (
	"strings"
	"testing"

	"norviq-api/internal/store/dataexportdb"
)

// Text a user typed, or a broker sent, can't run as a formula in the CSV. The
// JSON keeps it as stored, and a number keeps its sign.
func TestExportsGuardText(t *testing.T) {
	text := `=HYPERLINK("x")`
	guarded := `"'=HYPERLINK(""x"")"`
	minus := -12.5
	for name, c := range map[string]struct {
		row   row
		cells int
	}{
		"portfolio":    {portfolioRow(&dataexportdb.StocksForExportRow{Symbol: text, Notes: &text, Category: text}), 3},
		"transactions": {transactionRow(&dataexportdb.TransactionsForExportRow{ExternalID: &text, Type: text, Currency: text, Quantity: &minus, Price: &minus, Fees: &minus}), 3},
		"watchlist":    {watchlistRow(dataexportdb.WatchlistItemsForExportRow{Symbol: text, Note: &text, Status: text}), 3},
		"insights": {insightRow(dataexportdb.ResearchNotesForExportRow{
			Symbol: text, Title: &text, Thesis: text, Risks: &text, Catalysts: &text, ReferenceLinks: &text,
		}), 6},
		"onboardingAnswers": {onboardingAnswersRow(&dataexportdb.OnboardingAnswersForExportRow{
			Goal: &text, PainPoints: []string{text}, HoldingsPreference: []string{text}, SpendingPreference: []string{text},
		}), 4},
	} {
		if got, all := strings.Count(c.row.csv, guarded), strings.Count(c.row.csv, "HYPERLINK"); got != c.cells || all != c.cells {
			t.Errorf("%s: %d of %d cells are guarded, want %d: %s", name, got, all, c.cells, c.row.csv)
		}
		for _, f := range c.row.fields {
			if strings.Contains(f.raw, `'=`) {
				t.Errorf("%s: the JSON of %s is changed: %s", name, f.key, f.raw)
			}
		}
		if name == "transactions" && strings.Count(c.row.csv, `"-12.5"`) != 3 {
			t.Errorf("a negative number is guarded: %s", c.row.csv)
		}
	}
}
