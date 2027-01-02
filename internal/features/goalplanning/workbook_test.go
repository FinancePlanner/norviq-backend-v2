package goalplanning

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// openedWorkbook is a workbook as another program reads it.
type openedWorkbook struct {
	t     *testing.T
	file  *excelize.File
	sheet string
}

func openWorkbook(t *testing.T, content []byte, err error) *openedWorkbook {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &openedWorkbook{t: t, file: f, sheet: f.GetSheetName(0)}
}

// stored is the value in the file, and calculated what its formula gives now.
func (w *openedWorkbook) stored(cell string) string {
	w.t.Helper()
	v, err := w.file.GetCellValue(w.sheet, cell, excelize.Options{RawCellValue: true})
	if err != nil {
		w.t.Fatal(err)
	}
	return v
}

func (w *openedWorkbook) calculated(cell string) string {
	w.t.Helper()
	v, err := w.file.CalcCellValue(w.sheet, cell, excelize.Options{RawCellValue: true})
	if err != nil {
		w.t.Fatalf("%s: %v", cell, err)
	}
	return v
}

func (w *openedWorkbook) formula(cell string) string {
	w.t.Helper()
	v, err := w.file.GetCellFormula(w.sheet, cell)
	if err != nil {
		w.t.Fatal(err)
	}
	return v
}

func (w *openedWorkbook) wantStored(want map[string]string) {
	w.t.Helper()
	for cell, text := range want {
		got := w.stored(cell)
		if n, err := strconv.ParseFloat(got, 64); err == nil {
			got = strconv.FormatFloat(math.Round(n*100)/100, 'f', -1, 64)
		}
		if got != text {
			w.t.Errorf("%s is %q, want %q", cell, got, text)
		}
	}
}

// wantRecalculated compares every stored result with what its formula gives,
// and returns the number of formulas.
func (w *openedWorkbook) wantRecalculated() int {
	w.t.Helper()
	rows, err := w.file.GetRows(w.sheet)
	if err != nil {
		w.t.Fatal(err)
	}
	formulas := 0
	for row := 1; row <= len(rows); row++ {
		for column := 'A'; column <= 'T'; column++ {
			cell := fmt.Sprintf("%c%d", column, row)
			formula := w.formula(cell)
			if formula == "" {
				continue
			}
			formulas++
			stored, calculated := w.stored(cell), w.calculated(cell)
			a, errA := strconv.ParseFloat(stored, 64)
			b, errB := strconv.ParseFloat(calculated, 64)
			if errA == nil && errB == nil {
				if math.Abs(a-b) > 1e-6*math.Max(1, math.Abs(a)) {
					w.t.Errorf("%s stores %v, but %s gives %v", cell, a, formula, b)
				}
			} else if stored != calculated {
				w.t.Errorf("%s stores %q, but %s gives %q", cell, stored, formula, calculated)
			}
		}
	}
	return formulas
}

func number(v float64) *float64 { return &v }

func monthNamed(text string) calendarMonth {
	m, ok := parseMonth(text)
	if !ok {
		panic(text)
	}
	return m
}

// examplePlan is 39,120 in and 32,952 out over 12 months, and two goals.
func examplePlan() *Plan {
	recorded := sourceRecorded
	months := make([]string, 12)
	for i := range months {
		months[i] = (monthNamed("2026-01") + calendarMonth(i)).String()
	}
	return &Plan{
		Currency: "EUR", OpenMonth: "2027-01", FundingOrder: string(nearestFirst),
		RealNumber: RealNumber{
			Amount: number(514), MonthlyIncome: number(3260), MonthlySpending: number(2746),
			SpendingSource: &recorded, Guess: number(700), MonthsUsed: months,
		},
		TypicalMonth: &TypicalMonth{TakeHome: 3260, Fundamentals: 1746, Fun: 750},
		Goals: []PlanGoal{
			{Name: "Holiday", TargetAmountInPlanCurrency: 5000, TargetMonth: "2027-12", MonthlyNeed: 5000.0 / 12},
			{Name: "Renovation", TargetAmountInPlanCurrency: 20000, TargetMonth: "2029-12", MonthlyNeed: 20000.0 / 36},
		},
	}
}

func exampleCosts() []yearlyCost {
	return []yearlyCost{{"Car insurance", 620, 3}, {"Home insurance", 380, 6}, {"Birthdays", 900, 12}}
}

func openPlan(t *testing.T, p *Plan, costs []yearlyCost, language workbookLanguage) *openedWorkbook {
	t.Helper()
	content, err := planWorkbook(p, costs, 0, language)
	return openWorkbook(t, content, err)
}

func TestWorkbookExample(t *testing.T) {
	w := openPlan(t, examplePlan(), exampleCosts(), workbookEnglish)
	w.wantStored(map[string]string{
		"D8": "39120", "D9": "32952", "D10": "12", "D11": "6168", "D13": "514", "D14": "-186",
		"I11": "764", "I12": "250", "I13": "158.33", "I14": "91.67",
		"D18": "1", "D19": "2027",
		"B5": "694.44", "D5": "514", "F5": "-180.44", "H5": "0.74",
		"B28": "Holiday", "H28": "416.67", "I28": "On time",
		"B29": "Renovation", "H29": "555.56", "I29": "Late",
	})
	// What changes when the user types.
	change := func(cell string, v any) {
		t.Helper()
		if err := w.file.SetCellValue(w.sheet, cell, v); err != nil {
			t.Fatal(err)
		}
	}
	change("D15", 201) // extra money
	if got := w.calculated("I29"); got != "On time" {
		t.Errorf("with 201 more, the renovation is %q", got)
	}
	change("D15", nil)
	change("C29", 10000) // a cheaper renovation
	if got := w.calculated("B5"); !strings.HasPrefix(got, "416.66") {
		t.Errorf("with a renovation of 10,000, the need is %s", got)
	}
	// A year without a month is its December.
	change("E29", nil)
	if got := w.calculated("K29"); got != "36" {
		t.Errorf("without a month, %s months are left", got)
	}
}

func TestWorkbookLargeEarlyGoal(t *testing.T) {
	p := examplePlan()
	p.Goals[0].TargetAmountInPlanCurrency, p.Goals[1].TargetAmountInPlanCurrency = 20000, 5000
	openPlan(t, p, nil, workbookEnglish).wantStored(map[string]string{"B5": "1666.67"})
}

// Each column of the yearly costs says what goes in it, also in the empty file.
func TestWorkbookYearlyCostHeadings(t *testing.T) {
	content, err := blankWorkbook(2027, workbookPortuguese)
	openWorkbook(t, content, err).wantStored(map[string]string{"F18": "Custo", "H18": "Mês", "I18": "Por ano", "F19": ""})
	w := openPlan(t, examplePlan(), exampleCosts(), workbookEnglish)
	w.wantStored(map[string]string{"F18": "Cost", "H18": "Month", "I18": "A year", "F19": "Car insurance", "H19": "3", "I19": "620"})
	w.wantRecalculated()
}

// A note about the spending needs a spending to be about.
func TestWorkbookSpendingNotes(t *testing.T) {
	notes := []string{"Your spending comes from 4 of the last 12 months", "What you spent includes yearly costs"}
	p := examplePlan()
	p.RealNumber.MonthsUsed, p.RealNumber.YearlyCostsNotInSpending = p.RealNumber.MonthsUsed[8:], number(51.67)
	for _, note := range notes {
		if got := openPlan(t, p, exampleCosts(), workbookEnglish).notes(); !strings.Contains(got, note) {
			t.Errorf("no note %q in %q", note, got)
		}
	}
	p.RealNumber.MonthlyIncome, p.RealNumber.Amount = nil, nil
	w := openPlan(t, p, exampleCosts(), workbookEnglish)
	w.wantStored(map[string]string{"D9": ""})
	for _, note := range notes {
		if got := w.notes(); strings.Contains(got, note) {
			t.Errorf("note %q without a spending", note)
		}
	}
}

// The first month itself has not passed.
func TestWorkbookDueInTheFirstMonth(t *testing.T) {
	p := examplePlan()
	p.Goals = p.Goals[:1]
	p.Goals[0].TargetAmountInPlanCurrency, p.Goals[0].TargetMonth = 300, "2027-01"
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"H28": "300", "I28": "On time"})
	w.wantRecalculated()
}

// A goal from before the plan is late, however much money there is.
func TestWorkbookPassedDateWithEnoughMoney(t *testing.T) {
	p := examplePlan()
	p.Goals[0].TargetAmountInPlanCurrency, p.Goals[0].TargetMonth = 300, "2026-12"
	p.Goals[1].TargetMonth, p.Goals[1].Complete = "2026-11", true
	p.Goals = append(p.Goals, PlanGoal{Name: "On its way", TargetAmountInPlanCurrency: 900, TargetMonth: "2026-12", fixed: true})
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"B5": "300", "I28": "Late", "I29": "Done", "I30": "Late"})
	w.wantRecalculated()
}

func TestWorkbookPassedDate(t *testing.T) {
	p := examplePlan()
	p.Goals = p.Goals[:1]
	p.Goals[0].TargetMonth = "2026-05"
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"B5": "5000", "H28": "5000", "K28": "1", "I28": "Late"})
	w.wantRecalculated()
}

// workbookCases are plans in which something is missing or unusual.
func workbookCases() map[string]*Plan {
	cases := map[string]func(p *Plan){
		"example":      func(*Plan) {},
		"no income":    func(p *Plan) { p.RealNumber.MonthlyIncome, p.RealNumber.Amount = nil, nil },
		"no spending":  func(p *Plan) { p.RealNumber.Amount = nil },
		"below zero":   func(p *Plan) { p.RealNumber.Amount = number(-120.55) },
		"no budget":    func(p *Plan) { p.TypicalMonth = nil },
		"no goals":     func(p *Plan) { p.Goals = nil },
		"extra":        func(p *Plan) { p.ExtraPerMonth = 200.25 },
		"side by side": func(p *Plan) { p.FundingOrder = string(sideBySide) },
		"complete": func(p *Plan) {
			p.Goals[0].Complete, p.Goals[0].SavedAtMonthStart = true, 4999.999
		},
		"fixed amounts": func(p *Plan) {
			p.Goals[0].fixed, p.Goals[0].MonthlyNeed = true, 160.07
			p.Goals = append(p.Goals, PlanGoal{Name: "On its way", TargetAmountInPlanCurrency: 900, TargetMonth: "2030-06", fixed: true})
		},
		"thirty goals": func(p *Plan) {
			p.Goals = nil
			for i := range 30 {
				p.Goals = append(p.Goals, PlanGoal{
					Name: fmt.Sprintf("Goal %d", i+1), TargetAmountInPlanCurrency: float64(1000 + 37*i),
					TargetMonth: (monthNamed("2027-02") + calendarMonth(2*i)).String(),
				})
			}
		},
	}
	out := map[string]*Plan{}
	for name, change := range cases {
		out[name] = examplePlan()
		change(out[name])
	}
	return out
}

func TestWorkbookStoredResultsAreRecalculatedResults(t *testing.T) {
	for name, p := range workbookCases() {
		for _, language := range []workbookLanguage{workbookEnglish, workbookPortuguese} {
			t.Run(name+" "+string(language), func(t *testing.T) {
				if n := openPlan(t, p, exampleCosts(), language).wantRecalculated(); n < 60 {
					t.Errorf("only %d formulas", n)
				}
			})
		}
	}
}

// A number that is stored as text loses its format in a mail preview.
func TestWorkbookStoresResultsAsNumbers(t *testing.T) {
	content, err := planWorkbook(examplePlan(), nil, 0, workbookEnglish)
	if err != nil {
		t.Fatal(err)
	}
	sheet := partOf(t, content, "xl/worksheets/sheet1.xml")
	for _, cell := range []string{"B5", "D5", "F5", "H5", "D13", "H28"} {
		_, after, ok := strings.Cut(sheet, `<c r="`+cell+`"`)
		tag, _, _ := strings.Cut(after, ">")
		if !ok || strings.Contains(tag, "t=") {
			t.Errorf("%s is not stored as a number: %s", cell, tag)
		}
	}
}

func partOf(t *testing.T, content []byte, name string) string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := z.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	part, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(part)
}

func TestWorkbookUnknownFigures(t *testing.T) {
	cases := workbookCases()
	openPlan(t, cases["no income"], nil, workbookEnglish).wantStored(map[string]string{
		"D8": "", "D9": "", "D11": "", "D13": "", "D14": "", "D5": "", "F5": "", "H5": "", "B5": "694.44", "I12": "", "I14": "", "I28": "",
	})
	// Income alone is not money left.
	openPlan(t, cases["no spending"], nil, workbookEnglish).wantStored(map[string]string{"D8": "39120", "D9": "", "D13": "", "D5": ""})
	openPlan(t, cases["below zero"], nil, workbookEnglish).wantStored(map[string]string{
		"D13": "-120.55", "D5": "-120.55", "H5": "0", "I28": "Late", "I29": "Late",
	})
	openPlan(t, cases["no budget"], nil, workbookEnglish).wantStored(map[string]string{"I8": "", "I9": "", "I10": "", "I11": "", "I12": ""})
	openPlan(t, cases["no goals"], nil, workbookEnglish).wantStored(map[string]string{"B5": "", "D5": "514", "F5": "", "H5": ""})
	openPlan(t, cases["complete"], nil, workbookEnglish).wantStored(map[string]string{"D28": "5000", "H28": "0", "I28": "Done"})
	openPlan(t, cases["fixed amounts"], nil, workbookEnglish).wantStored(map[string]string{
		"G28": "160.07", "H28": "160.07", "I28": "On time", "G29": "", "G30": "0", "H30": "0", "I30": "On time",
	})
}

func TestWorkbookFewerMonths(t *testing.T) {
	p := examplePlan()
	p.RealNumber.Amount, p.RealNumber.MonthsUsed = number(480), p.RealNumber.MonthsUsed[8:]
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"D8": "13040", "D9": "11120", "D10": "4", "D13": "480"})
	if !strings.Contains(w.notes(), "4 of the last 12 months") {
		t.Errorf("notes %q", w.notes())
	}
	// The user's own spending covers a year, whatever is recorded.
	entered := sourceEntered
	p.RealNumber.SpendingSource = &entered
	openPlan(t, p, nil, workbookEnglish).wantStored(map[string]string{"D10": "12", "D13": "480"})
}

// notes is all text in the sheet.
func (w *openedWorkbook) notes() string {
	w.t.Helper()
	rows, err := w.file.GetRows(w.sheet)
	if err != nil {
		w.t.Fatal(err)
	}
	var out strings.Builder
	for _, row := range rows {
		out.WriteString(strings.Join(row, " ") + "\n")
	}
	return out.String()
}

func TestWorkbookSaysWhatIsDifferent(t *testing.T) {
	plain := openPlan(t, examplePlan(), nil, workbookEnglish).notes()
	p := examplePlan()
	p.Approximate, p.FundingOrder = true, string(sideBySide)
	p.TypicalMonth.Other = 54
	p.LeftOut = []LeftOutGoal{{Name: "Boston", Reason: reasonNoRate}, {Name: "Boat", Reason: reasonTooLarge}}
	p.Parked = []ParkedGoal{{Name: "Piano"}}
	content, err := planWorkbook(p, nil, 2, workbookEnglish)
	w := openWorkbook(t, content, err)
	for _, want := range []string{
		"converted at the latest exchange rate", "side by side", "budget groups you added", "Boston, Boat.", "missing: 2.", "Parked goals",
	} {
		if !strings.Contains(w.notes(), want) {
			t.Errorf("nothing says %q", want)
		}
		if strings.Contains(plain, want) {
			t.Errorf("a plan without it says %q", want)
		}
	}
	w.wantStored(map[string]string{"I9": "1800"}) // fundamentals and other
}

func TestWorkbookCurrency(t *testing.T) {
	for _, tc := range []struct {
		currency   string
		language   workbookLanguage
		want, have string
	}{
		{"EUR", workbookEnglish, `"€"#,##0`, "€694"},
		{"EUR", workbookPortuguese, `#,##0\ "€"`, "694 €"},
		{"USD", workbookEnglish, `"$"#,##0`, "$694"},
		{"CHF", workbookEnglish, `"CHF "#,##0`, "CHF 694"},
		{"CHF", workbookPortuguese, `#,##0\ "CHF"`, "694 CHF"},
	} {
		t.Run(tc.currency+" "+string(tc.language), func(t *testing.T) {
			p := examplePlan()
			p.Currency = tc.currency
			content, err := planWorkbook(p, exampleCosts(), 0, tc.language)
			w := openWorkbook(t, content, err)
			if got := moneyFormat(tc.currency, tc.language == workbookPortuguese); got != tc.want {
				t.Errorf("format %s, want %s", got, tc.want)
			}
			if got, _ := w.file.GetCellValue(w.sheet, "B5"); got != tc.have {
				t.Errorf("the need reads %q, want %q", got, tc.have)
			}
			if tc.currency != "EUR" && strings.Contains(partOf(t, content, "xl/styles.xml"), "€") {
				t.Error("a euro sign")
			}
		})
	}
}

func TestWorkbookTextIsNeverAFormula(t *testing.T) {
	names := []string{`=HYPERLINK("http://x","y")`, "+1", "-1", "@SUM(A1)", "<b>&amp; \"x\"</b>", "🎸 Guitarra", " spaces ", "two\nlines", "_x0041_"}
	p := examplePlan()
	p.Goals = nil
	var costs []yearlyCost
	for _, name := range names {
		p.Goals = append(p.Goals, PlanGoal{Name: name, TargetAmountInPlanCurrency: 100, TargetMonth: "2028-01"})
		p.LeftOut = append(p.LeftOut, LeftOutGoal{Name: name})
		costs = append(costs, yearlyCost{name, 10, 1})
	}
	// A character that a file cannot hold does not break it.
	p.Goals = append(p.Goals, PlanGoal{Name: "bell\a", TargetAmountInPlanCurrency: 100, TargetMonth: "2028-01"})
	w := openPlan(t, p, costs, workbookEnglish)
	first := 28 + len(costs) + 1 - fewestCosts
	for i, name := range names {
		for _, cell := range []string{fmt.Sprintf("B%d", first+i), fmt.Sprintf("F%d", firstCost+i)} {
			if got := w.stored(cell); got != name || w.formula(cell) != "" {
				t.Errorf("%s is %q with the formula %q, want the text %q", cell, got, w.formula(cell), name)
			}
		}
	}
	if got := w.stored(fmt.Sprintf("B%d", first+len(names))); got != "bell\uFFFD" {
		t.Errorf("the control character is %q", got)
	}
	w.wantRecalculated()
}

func TestWorkbookThirtyGoals(t *testing.T) {
	p := workbookCases()["thirty goals"]
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"B28": "Goal 1", "B57": "Goal 30", "B58": "", "B59": ""})
	layout, err := w.file.GetPageLayout(w.sheet)
	if err != nil {
		t.Fatal(err)
	}
	if *layout.FitToWidth != 1 || *layout.FitToHeight != 0 {
		t.Errorf("fits on %d by %d pages", *layout.FitToWidth, *layout.FitToHeight)
	}
	layout, err = openPlan(t, examplePlan(), nil, workbookEnglish).file.GetPageLayout("Goals")
	if err != nil || *layout.FitToHeight != 1 || *layout.Size != 9 {
		t.Errorf("the example does not fit on one A4 page: %+v, %v", layout, err)
	}
}

// What reads the file as a stream needs the size of a part before its content.
func TestWorkbookPartsHaveTheirSizeUpFront(t *testing.T) {
	content, err := blankWorkbook(2027, workbookEnglish)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range z.File {
		if part.Flags&0x8 != 0 || part.Method != zip.Store {
			t.Errorf("%s has the flags %x and the method %d", part.Name, part.Flags, part.Method)
		}
	}
}

func TestWorkbookLongNames(t *testing.T) {
	long := strings.Repeat("é", 40_000)
	p := examplePlan()
	p.Goals[0].Name = long
	for range 30 {
		p.LeftOut = append(p.LeftOut, LeftOutGoal{Name: long})
	}
	w := openPlan(t, p, []yearlyCost{{long, 10, 1}}, workbookEnglish)
	for _, cell := range []string{"B28", "F19"} {
		if got := []rune(w.stored(cell)); len(got) != mostCharacters || got[len(got)-1] != '…' {
			t.Errorf("%s has %d characters", cell, len(got))
		}
	}
	if !strings.Contains(w.notes(), "and 25 more.") {
		t.Error("nothing says how many goals are left out")
	}
	for row := 1; row < 60; row++ {
		if height, err := w.file.GetRowHeight(w.sheet, row); err != nil || height > 409 {
			t.Errorf("row %d is %v high, %v", row, height, err)
		}
	}
}

// Without a start or a number of months, nothing is known.
func TestWorkbookEmptiedCells(t *testing.T) {
	for cell, empty := range map[string][]string{"D10": {"D13", "D5", "H5", "I29"}, "D18": {"B5", "H5", "H29", "I29"}, "D19": {"B5", "H5", "H29", "I29"}} {
		w := openPlan(t, examplePlan(), nil, workbookEnglish)
		if err := w.file.SetCellValue(w.sheet, cell, nil); err != nil {
			t.Fatal(err)
		}
		for _, result := range empty {
			if got := w.calculated(result); got != "" {
				t.Errorf("without %s, %s is %q", cell, result, got)
			}
		}
	}
}

// Numbers shows a warning, and no color, for a rule that is a formula.
func TestWorkbookColorsCompareTheCellItself(t *testing.T) {
	w := openPlan(t, examplePlan(), nil, workbookPortuguese)
	formats, err := w.file.GetConditionalFormats(w.sheet)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for area, rules := range formats {
		for _, r := range rules {
			got[area] = append(got[area], strings.Join([]string{r.Type, r.Criteria, r.Value}, " "))
		}
		slices.Sort(got[area])
	}
	want := map[string][]string{
		"F5":      {"cell less than -0.005", "cell greater than or equal to -0.005"},
		"I28:I35": {`cell equal to "Atrasado"`, `cell equal to "A tempo"`, `cell equal to "Concluído"`},
	}
	for area := range want {
		slices.Sort(want[area])
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rules are %v, want %v", got, want)
	}
}

func TestWorkbookFixedAmountIsNeverZero(t *testing.T) {
	w := openPlan(t, examplePlan(), nil, workbookEnglish)
	rules, err := w.file.GetDataValidations(w.sheet)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.Sqref == "G28:G35" {
			if r.Operator != "greaterThan" || r.Formula1 != "0" {
				t.Errorf("the rule is %s %s", r.Operator, r.Formula1)
			}
			return
		}
	}
	t.Error("no rule for the fixed amounts")
}

// The sum and the input rules cover every yearly cost, and not the row of headings.
func TestWorkbookYearlyCostRanges(t *testing.T) {
	var costs []yearlyCost
	for i := range 9 {
		costs = append(costs, yearlyCost{fmt.Sprintf("Cost %d", i+1), 120, 1})
	}
	w := openPlan(t, examplePlan(), costs, workbookEnglish)
	if w.stored("H18") != "Month" || w.stored("F19") != "Cost 1" || w.stored("F27") != "Cost 9" {
		t.Fatalf("the costs are not in rows 19 to 27: %q, %q, %q", w.stored("H18"), w.stored("F19"), w.stored("F27"))
	}
	if got := w.formula("I13"); !strings.Contains(got, "SUM(I19:I28)") {
		t.Errorf("the sum is %s", got)
	}
	rules, err := w.file.GetDataValidations(w.sheet)
	if err != nil {
		t.Fatal(err)
	}
	var areas []string
	for _, r := range rules {
		areas = append(areas, strings.Fields(r.Sqref)...)
	}
	for _, area := range []string{"H19:H28", "I19:I28"} {
		if !slices.Contains(areas, area) {
			t.Errorf("no rule for %s in %v", area, areas)
		}
	}
}

func TestWorkbookSaysWhenThePlanHasAnotherAnswer(t *testing.T) {
	yes, no := true, false
	p := examplePlan()
	p.Goals[0].Late, p.Goals[1].Late = &no, &yes
	if text := openPlan(t, p, nil, workbookEnglish).notes(); strings.Contains(text, "another answer") {
		t.Error("the sheet has the same answers")
	}
	p.Goals[1].Late = &no
	if text := openPlan(t, p, nil, workbookEnglish).notes(); !strings.Contains(text, `another answer to "On time?" for: Renovation.`) {
		t.Errorf("nothing says it in\n%s", text)
	}
}

func TestWorkbookIsDeterministic(t *testing.T) {
	a, errA := planWorkbook(examplePlan(), exampleCosts(), 0, workbookPortuguese)
	for range 20 {
		b, errB := planWorkbook(examplePlan(), exampleCosts(), 0, workbookPortuguese)
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			t.Fatalf("the same plan gives another file: %v, %v", errA, errB)
		}
	}
}

func TestBlankWorkbook(t *testing.T) {
	for _, language := range []workbookLanguage{workbookEnglish, workbookPortuguese} {
		content, err := blankWorkbook(2027, language)
		w := openWorkbook(t, content, err)
		w.wantRecalculated()
		w.wantStored(map[string]string{"B5": "", "D5": "", "F5": "", "H5": "", "D8": "", "D10": "12", "D13": "", "I11": "", "D18": "1", "D19": "2027", "B28": "", "I28": ""})
		if strings.ContainsAny(partOf(t, content, "xl/styles.xml"), "€$") {
			t.Error("the empty file has a currency")
		}
		// Filled in by hand, it gives the example.
		for cell, v := range map[string]any{"D8": 39120, "D9": 32952, "C28": 5000, "F28": 2027, "C29": 20000, "F29": 2029} {
			if err := w.file.SetCellValue(w.sheet, cell, v); err != nil {
				t.Fatal(err)
			}
		}
		if got := w.calculated("H5"); got != "0.74" {
			t.Errorf("covered %s", got)
		}
	}
}

func TestWorkbookTextsAreComplete(t *testing.T) {
	for language, text := range workbookTexts {
		v := reflect.ValueOf(*text)
		for i := range v.NumField() {
			if v.Field(i).Kind() == reflect.String && v.Field(i).String() == "" {
				t.Errorf("%s has no %s", language, v.Type().Field(i).Name)
			}
		}
	}
}

// inputOf is goals as the sheet gets them.
func inputOf(goals []planGoal, first calendarMonth, available float64) workbookInput {
	in := workbookInput{months: 1, first: first, income: &available, spending: new(float64)}
	for _, g := range goals {
		row := workbookGoal{price: g.target, saved: g.value, month: first + calendarMonth(g.months-1)}
		if d := g.demand(); d.fixed {
			row.fixed = &d.monthly
		}
		in.goals = append(in.goals, row)
	}
	return in
}

// The sheet needs what the plan needs, and calls the same goals late. The
// exception is a plan without enough money for its fixed amounts. In the plan
// those goals then get too little, or cost more interest, and the sheet knows
// neither: what is left for a plain goal is another amount.
func TestWorkbookMatchesThePlan(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	late, other := 0, 0
	for n := range 5_000 {
		goals := randomPlan(r)
		if n%4 == 0 {
			goals[0].months = 1
		}
		need := planNeed(goals, nearestFirst)
		// Near the need, and well away from the cent the sheet rounds to.
		available := math.Round(need * (0.3 + r.Float64()))
		if math.Abs(available-need) < 1 {
			available += 2
		}
		in := inputOf(goals, monthNamed("2027-01"), available)
		// A date that has passed is due in the first month.
		for i := range goals {
			if goals[i].months == 1 && r.IntN(2) == 0 {
				in.goals[i].month -= calendarMonth(1 + r.IntN(30))
			}
		}
		rows := in.goalFigures()
		f := in.figures(rows)
		if math.Abs(*f.need-need) > 0.05 {
			t.Fatalf("plan %d: the sheet needs %v, the plan %v: %+v", n, *f.need, need, goals)
		}
		outcomes := runPlan(goals, available, nearestFirst)
		isLate := func(i int) bool { return outcomes[i].finish == nil || *outcomes[i].finish > goals[i].months }
		shortOfFixed := false
		for i, g := range in.goals {
			shortOfFixed = shortOfFixed || g.fixed != nil && isLate(i)
		}
		for i := range goals {
			want := "On time"
			if isLate(i) || in.goals[i].month < in.first {
				want = "Late"
				late++
			}
			got := workbookTexts[workbookEnglish].status(&in.goals[i], rows[i], f.have)
			if got == want {
				continue
			}
			if shortOfFixed && in.goals[i].fixed == nil {
				other++
				continue
			}
			t.Errorf("plan %d with %v: goal %d is %q in the sheet and %q in the plan: need %v, %+v, %+v", n, available, i, got, want, need, goals, rows)
		}
	}
	if late < 1_000 || other > 100 {
		t.Errorf("%d goals are late, and the sheet has another answer for %d", late, other)
	}
	t.Logf("%d goals are late, and the sheet has another answer for %d", late, other)
}

// Of goals with the same date, the first gets the money first, as in the plan.
func TestWorkbookSameDate(t *testing.T) {
	p := examplePlan()
	p.Goals = []PlanGoal{
		{Name: "First", TargetAmountInPlanCurrency: 5000, TargetMonth: "2027-12"},
		{Name: "Second", TargetAmountInPlanCurrency: 5000, TargetMonth: "2027-12"},
	}
	w := openPlan(t, p, nil, workbookEnglish)
	w.wantStored(map[string]string{"B5": "833.33", "I28": "On time", "I29": "Late"})
	w.wantRecalculated()
}

// The files people download are what the code writes now.
func TestTemplateFilesAreCurrent(t *testing.T) {
	files, err := BlankWorkbooks(TemplateYear)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Errorf("%d files", len(files))
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Error(err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s is not what the code writes: run go run ./cmd/goals-template internal/features/goalplanning/testdata, and copy the files to the website", name)
		}
	}
}
