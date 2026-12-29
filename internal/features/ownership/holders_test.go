package ownership

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func (h holderDTO) String() string {
	state := h.State
	if state == "" {
		state = "-"
	}
	return fmt.Sprintf("%s %s %s %s", h.Name, show(h.Shares), state, show(h.ChangeShares))
}

func linesOfHolders(holders []holderDTO) []string {
	out := make([]string, len(holders))
	for i, h := range holders {
		out[i] = h.String()
	}
	return out
}

func TestHolders(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q1, q2, q3}, beta())
	seedHolders(
		t, a.Deps.DB,
		seededHolder{"BETA", "SAME", []any{0, 500, 500}, 0.126},
		seededHolder{"BETA", "MORE", []any{nil, 500, 501}, nil},
		seededHolder{"BETA", "LESS", []any{900, 700, 400}, nil},
		seededHolder{"BETA", "OPENED", []any{0, 0, 400}, nil},
		seededHolder{"BETA", "NEWCOMER", []any{900, nil, 300}, nil}, // did not report the quarter before
		seededHolder{"BETA", "EXITED", []any{0, 250, 0}, 0.0},
		seededHolder{"BETA", "SILENT", []any{0, 260, nil}, nil},
		seededHolder{"BETA", "LONG GONE", []any{900, 0, 0}, nil},
		seededHolder{"BETA", "LONG SILENT", []any{900, nil, nil}, nil},
		seededHolder{"BETA", "BACK EMPTY", []any{900, nil, 0}, nil},
		seededHolder{"OTHER", "ELSEWHERE", []any{1, 1, 1}, nil},
	)
	var got holdersDTO
	body := a.get(stockPath+"beta/holders", &got)
	want := []string{
		"MORE 501 added 1",
		"SAME 500 unchanged 0",
		"LESS 400 reduced -300",
		"OPENED 400 opened 400",
		"NEWCOMER 300 - none",
		"SILENT none did_not_report none",
		"EXITED 0 exited -250",
	}
	if lines := linesOfHolders(got.Holders); !slices.Equal(lines, want) {
		t.Fatalf("holders:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if got.Symbol != "BETA" || got.Coverage != "covered" || got.Period != q3 || show(got.TotalFilers) != "231" ||
		got.Meta == nil || got.Meta.Source != "SEC filings" {
		t.Errorf("%s", body)
	}
	if h := `"history":[{"period":"2026-03-31","shares":null},{"period":"2026-06-30","shares":500},{"period":"2026-09-30","shares":501}]`; !strings.Contains(body, h) {
		t.Errorf("no %s in %s", h, body)
	}
	if h := got.Holders[1]; show(h.BookPercent) != "0.13" {
		t.Errorf("book = %s", show(h.BookPercent))
	}
	if h := got.Holders[5]; h.PercentOfCompany != nil {
		t.Errorf("percent of one that did not report: %v", *h.PercentOfCompany)
	}
	if n := a.yahoo.count(); n != 0 {
		t.Errorf("asked Yahoo %d times", n)
	}
}

// Equal positions are in order of the shares before, then of the name.
func TestHoldersOrder(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	seedHolders(
		t, a.Deps.DB,
		seededHolder{"BETA", "D", []any{10, 100}, nil}, seededHolder{"BETA", "C", []any{20, 100}, nil},
		seededHolder{"BETA", "B", []any{10, 100}, nil}, seededHolder{"BETA", "A", []any{5, 200}, nil},
	)
	var got holdersDTO
	a.get(stockPath+"BETA/holders", &got)
	want := []string{"A 200 added 195", "C 100 added 80", "B 100 added 90", "D 100 added 90"}
	if lines := linesOfHolders(got.Holders); !slices.Equal(lines, want) {
		t.Errorf("%v", lines)
	}
}

// After a split, fractions paid in cash are not sales. Without one, a single
// share is a trade.
func TestHoldersAfterSplit(t *testing.T) {
	a := newAPI(t)
	split, plain := two("SPLIT", 1, 1000, 100, 200), two("PLAIN", 2, 1000, 100, 200)
	split.quarters[1].split = 1.5
	seedImport(t, a.Deps.DB, []string{q2, q3}, split, plain)
	for _, s := range []string{"SPLIT", "PLAIN"} {
		seedHolders(
			t, a.Deps.DB,
			seededHolder{s, "A", []any{1_000_000, 1_001_000}, nil}, seededHolder{s, "B", []any{900_000, 900_901}, nil},
			seededHolder{s, "C", []any{800_000, 799_200}, nil}, seededHolder{s, "D", []any{10, 9}, nil}, seededHolder{s, "E", []any{10, 8}, nil},
		)
	}
	for symbol, want := range map[string][]string{
		"SPLIT": {"A 1001000 unchanged 0", "B 900901 added 901", "C 799200 unchanged 0", "D 9 unchanged 0", "E 8 reduced -2"},
		"PLAIN": {"A 1001000 added 1000", "B 900901 added 901", "C 799200 reduced -800", "D 9 reduced -1", "E 8 reduced -2"},
	} {
		var got holdersDTO
		a.get(stockPath+symbol+"/holders", &got)
		if lines := linesOfHolders(got.Holders); !slices.Equal(lines, want) {
			t.Errorf("%s: %v", symbol, lines)
		}
	}
}

// Without a real quarter before there is nothing to compare a holder with.
func TestHoldersWithoutChange(t *testing.T) {
	a := newAPI(t)
	spun := beta()
	spun.quarters[1].change = nil
	seedImport(t, a.Deps.DB, []string{q2, q3}, spun)
	seedHolders(
		t, a.Deps.DB,
		seededHolder{"BETA", "MORE", []any{1, 500}, nil}, seededHolder{"BETA", "NEW", []any{0, 400}, nil},
		seededHolder{"BETA", "SAME", []any{300, 300}, nil}, seededHolder{"BETA", "GONE", []any{9, 0}, nil},
		seededHolder{"BETA", "SILENT", []any{8, nil}, nil},
	)
	var got holdersDTO
	body := a.get(stockPath+"BETA/holders", &got)
	want := []string{"MORE 500 - none", "NEW 400 - none", "SAME 300 - none", "GONE 0 - none", "SILENT none - none"}
	if lines := linesOfHolders(got.Holders); !slices.Equal(lines, want) {
		t.Errorf("%v", lines)
	}
	if strings.Contains(body, "state") || strings.Contains(body, "changeShares") || !strings.Contains(body, `"shares":1}`) {
		t.Errorf("%s", body)
	}
}

// Shares that do not line up with the periods are never shown under a wrong one.
func TestHoldersDamaged(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	seedHolders(t, a.Deps.DB, seededHolder{"BETA", "GOOD", []any{1, 2}, nil}, seededHolder{"BETA", "BAD", []any{1, 2, 3}, nil})
	r := a.Do(http.MethodGet, stockPath+"BETA/holders", a.token, nil)
	if r.Status != http.StatusInternalServerError || !strings.Contains(string(r.Body), `"code":"internal_server_error"`) {
		t.Errorf("%d %s", r.Status, r.Body)
	}
}
