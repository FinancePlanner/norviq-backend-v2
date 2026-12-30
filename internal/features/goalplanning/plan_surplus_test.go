package goalplanning

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/platform/fx"
)

func amount(v float64) *float64 { return &v }

func closeTo(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }

// sameAmount compares two amounts of which either may be unknown.
func sameAmount(got, want *float64) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return closeTo(*got, *want)
}

func show(v *float64) any {
	if v == nil {
		return "nil"
	}
	return *v
}

func monthTexts(months []calendarMonth) []string {
	out := []string{}
	for _, m := range months {
		out = append(out, m.String())
	}
	return out
}

func expectMonths(t *testing.T, what string, got []calendarMonth, want ...string) {
	t.Helper()
	if texts := monthTexts(got); !slices.Equal(texts, want) {
		t.Errorf("%s = %v, want %v", what, texts, want)
	}
}

func expectAmount(t *testing.T, what string, got, want *float64) {
	t.Helper()
	if !sameAmount(got, want) {
		t.Errorf("%s = %v, want %v", what, show(got), show(want))
	}
}

// yearOf2026 is the window in January 2027.
func yearOf2026(t *testing.T) []calendarMonth {
	t.Helper()
	window := make([]calendarMonth, 12)
	for i := range window {
		window[i] = month(t, "2026-01") + calendarMonth(i)
	}
	return window
}

func record(t *testing.T, m string, salary *float64, fundamentals, fun, futureYou float64) monthRecord {
	t.Helper()
	return monthRecord{
		month:    month(t, m),
		spending: map[string]float64{"fundamentals": fundamentals, "fun": fun, "futureYou": futureYou},
		salary:   salary,
	}
}

func TestFinishedMonths(t *testing.T) {
	year := []string{
		"2026-01", "2026-02", "2026-03", "2026-04", "2026-05", "2026-06",
		"2026-07", "2026-08", "2026-09", "2026-10", "2026-11", "2026-12",
	}
	expectMonths(t, "first instant of January", finishedMonths(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)), year...)
	expectMonths(t, "last instant of January", finishedMonths(time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC)), year...)
	east := time.FixedZone("east", 2*60*60)
	expectMonths(t, "still January in UTC", finishedMonths(time.Date(2027, 2, 1, 1, 0, 0, 0, east)), year...)
}

func TestSurplusSarah(t *testing.T) {
	in := surplusInput{
		window:       yearOf2026(t),
		latestSalary: amount(9999),
		yearly:       []yearlyCost{{name: "Car insurance", amount: 600, month: 3}},
	}
	// 2746 a month on average, in a different mix every month.
	for i, m := range in.window {
		in.records = append(in.records, monthRecord{
			month: m,
			spending: map[string]float64{
				"fundamentals": 1746 + float64(i), "fun": 750 - float64(i), "pets": 250, "futureYou": 300,
			},
			salary: amount(3260),
		})
	}
	got := surplus(in)
	expectAmount(t, "amount", got.amount, amount(514))
	expectAmount(t, "income", got.income, amount(3260))
	expectAmount(t, "spending", got.spending, amount(2746))
	if got.incomeEntered || got.spendingEntered {
		t.Errorf("entered = %v, %v, want false", got.incomeEntered, got.spendingEntered)
	}
	if !closeTo(got.futureYou, 300) {
		t.Errorf("futureYou = %v, want 300", got.futureYou)
	}
	if got.yearlyNotInSpending != 0 {
		t.Errorf("yearlyNotInSpending = %v, want 0: every month has data", got.yearlyNotInSpending)
	}
	if len(got.monthsUsed) != 12 || len(got.monthsWithoutSpending) != 0 || len(got.monthsWithGuessedCurrency) != 0 {
		t.Errorf("months = %v, %v, %v", got.monthsUsed, got.monthsWithoutSpending, got.monthsWithGuessedCurrency)
	}
}

func fourMonths(t *testing.T) surplusInput {
	t.Helper()
	guessed := record(t, "2026-11", nil, 1000, 200, 0)
	guessed.currencyGuessed = true
	return surplusInput{
		window: yearOf2026(t),
		records: []monthRecord{
			record(t, "2026-03", amount(2000), 1000, 0, 100),
			record(t, "2026-06", amount(2600), 1100, 100, 0),
			guessed,
			record(t, "2026-12", amount(2000), 1300, 100, 100),
		},
		latestSalary: amount(5000),
		yearly: []yearlyCost{
			{name: "Car insurance", amount: 1200, month: 3}, // March has data
			{name: "Holiday", amount: 600, month: 8},        // August has none
			{name: "School", amount: 240, month: 9},         // September has none
		},
	}
}

func TestSurplusFourMonths(t *testing.T) {
	got := surplus(fourMonths(t))
	expectAmount(t, "spending", got.spending, amount(1200)) // 4800 / 4
	expectAmount(t, "income", got.income, amount(2200))     // three months have a budget
	if !closeTo(got.futureYou, 50) {
		t.Errorf("futureYou = %v, want 50", got.futureYou)
	}
	if !closeTo(got.yearlyNotInSpending, 70) {
		t.Errorf("yearlyNotInSpending = %v, want 70", got.yearlyNotInSpending)
	}
	expectAmount(t, "amount", got.amount, amount(930))
	expectMonths(t, "monthsUsed", got.monthsUsed, "2026-03", "2026-06", "2026-11", "2026-12")
	expectMonths(t, "monthsWithoutSpending", got.monthsWithoutSpending,
		"2026-01", "2026-02", "2026-04", "2026-05", "2026-07", "2026-08", "2026-09", "2026-10")
	expectMonths(t, "monthsWithGuessedCurrency", got.monthsWithGuessedCurrency, "2026-11")
}

func TestSurplusEnteredFiguresWin(t *testing.T) {
	in := fourMonths(t)
	in.income = amount(3000)
	got := surplus(in)
	if !got.incomeEntered || got.spendingEntered {
		t.Errorf("entered = %v, %v, want true, false", got.incomeEntered, got.spendingEntered)
	}
	expectAmount(t, "income", got.income, amount(3000))
	expectAmount(t, "amount with entered income", got.amount, amount(3000-1200-70))

	in = fourMonths(t)
	in.spending = amount(1500)
	got = surplus(in)
	if got.incomeEntered || !got.spendingEntered {
		t.Errorf("entered = %v, %v, want false, true", got.incomeEntered, got.spendingEntered)
	}
	expectAmount(t, "spending", got.spending, amount(1500))
	if got.yearlyNotInSpending != 0 {
		t.Errorf("yearlyNotInSpending = %v, want 0 with entered spending", got.yearlyNotInSpending)
	}
	expectAmount(t, "amount with entered spending", got.amount, amount(700))

	// No records at all: both figures are the user's own.
	got = surplus(surplusInput{window: yearOf2026(t), income: amount(2000), spending: amount(0)})
	expectAmount(t, "amount without records", got.amount, amount(2000))
}

func TestSurplusUnknown(t *testing.T) {
	got := surplus(surplusInput{
		window: yearOf2026(t), latestSalary: amount(3260),
		yearly: []yearlyCost{{name: "Holiday", amount: 600, month: 8}},
	})
	expectAmount(t, "amount without spending", got.amount, nil)
	expectAmount(t, "spending", got.spending, nil)
	expectAmount(t, "income from the latest salary", got.income, amount(3260))
	if got.yearlyNotInSpending != 0 {
		t.Errorf("yearlyNotInSpending = %v, want 0 without spending", got.yearlyNotInSpending)
	}
	if len(got.monthsUsed) != 0 || len(got.monthsWithoutSpending) != 12 {
		t.Errorf("months = %v, %v", got.monthsUsed, got.monthsWithoutSpending)
	}

	for name, in := range map[string]surplusInput{
		"salary 0 everywhere": {records: []monthRecord{record(t, "2026-12", amount(0), 900, 0, 0)}, latestSalary: amount(0)},
		"latest salary 0":     {records: []monthRecord{record(t, "2026-12", nil, 900, 0, 0)}, latestSalary: amount(0)},
		"no salary":           {records: []monthRecord{record(t, "2026-12", nil, 900, 0, 0)}},
	} {
		in.window = yearOf2026(t)
		got := surplus(in)
		expectAmount(t, name+": income", got.income, nil)
		expectAmount(t, name+": amount", got.amount, nil)
		expectAmount(t, name+": spending", got.spending, amount(900))
	}
}

// A salary of 0 was never entered.
func TestSurplusSalaryOfZeroIsUnknown(t *testing.T) {
	in := surplusInput{
		window: yearOf2026(t),
		records: []monthRecord{
			record(t, "2026-10", amount(2000), 900, 0, 0),
			record(t, "2026-11", amount(0), 900, 0, 0),
			record(t, "2026-12", amount(2400), 900, 0, 0),
		},
		latestSalary: amount(5000),
	}
	got := surplus(in)
	expectAmount(t, "income", got.income, amount(2200))
	expectAmount(t, "amount", got.amount, amount(1300))
	expectMonths(t, "monthsUsed", got.monthsUsed, "2026-10", "2026-11", "2026-12") // its spending counts

	in.records = in.records[1:2]
	got = surplus(in)
	expectAmount(t, "income from the latest salary", got.income, amount(5000))
	expectAmount(t, "amount from the latest salary", got.amount, amount(4100))
}

func TestSurplusMonthsWithoutRate(t *testing.T) {
	in := fourMonths(t)
	in.withoutRate = []monthRecord{{month: month(t, "2026-08")}, {month: month(t, "2026-10"), currencyGuessed: true}}
	got := surplus(in)
	expectMonths(t, "monthsWithoutRate", got.monthsWithoutRate, "2026-08", "2026-10")
	expectMonths(t, "monthsWithGuessedCurrency", got.monthsWithGuessedCurrency, "2026-10", "2026-11")
	expectMonths(t, "monthsUsed", got.monthsUsed, "2026-03", "2026-06", "2026-11", "2026-12")
	expectMonths(t, "monthsWithoutSpending", got.monthsWithoutSpending,
		"2026-01", "2026-02", "2026-04", "2026-05", "2026-07", "2026-09")
	// August's holiday is not in the spending, as its expenses are not counted.
	if !closeTo(got.yearlyNotInSpending, 70) {
		t.Errorf("yearlyNotInSpending = %v, want 70", got.yearlyNotInSpending)
	}
	expectAmount(t, "spending", got.spending, amount(1200))
}

func TestSurplusSpendingAboveIncome(t *testing.T) {
	got := surplus(surplusInput{
		window:  yearOf2026(t),
		records: []monthRecord{record(t, "2026-12", amount(1000), 1100, 150, 0)},
	})
	expectAmount(t, "amount", got.amount, amount(-250))
}

func TestTypicalAgainst(t *testing.T) {
	budget := typicalMonth{takeHome: 3000, fundamentals: 1500, fun: 300, other: 200} // leaves 1000
	yearly := []yearlyCost{{name: "Car insurance", amount: 840, month: 3}, {name: "Holiday", amount: 360, month: 8}}
	for _, tc := range []struct {
		name          string
		real          float64
		gap, notFound float64
		matches       bool
	}{
		{"more than the yearly costs", 700, 300, 200, false},
		{"exactly the yearly costs", 900, 100, 0, false},
		{"less than the yearly costs", 950, 50, 0, false},
		{"none", 1000, 0, 0, true},
		{"none but for float noise", 1000 - 1e-10, 0, 0, true},
		{"the year is better", 1200, -200, 0, true},
	} {
		got := budget.against(tc.real, yearly)
		if got.left != 1000 || got.yearlyCosts != 100 {
			t.Errorf("%s: left %v, yearlyCosts %v, want 1000, 100", tc.name, got.left, got.yearlyCosts)
		}
		if got.gap != tc.gap || got.notFound != tc.notFound || got.matchesYear != tc.matches {
			t.Errorf("%s: gap %v, notFound %v, matchesYear %v, want %v, %v, %v",
				tc.name, got.gap, got.notFound, got.matchesYear, tc.gap, tc.notFound, tc.matches)
		}
	}
}

// countedRates counts the lookups of the rates it wraps.
type countedRates struct {
	fx.Rates
	calls int
	err   error
}

func (r *countedRates) Rate(ctx context.Context, from, to string, day time.Time) (fx.Rate, error) {
	r.calls++
	if r.err != nil {
		return fx.Rate{}, r.err
	}
	return r.Rates.Rate(ctx, from, to, day)
}

func TestConverter(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	static := func() *countedRates {
		return &countedRates{Rates: fx.Static([]fx.DailyRate{
			{Date: day, Quote: "USD", Rate: "1.25"}, {Date: day, Quote: "GBP", Rate: "0.8"},
		})}
	}
	convert := func(c *converter, value float64, currency string) *float64 {
		t.Helper()
		got, ok, err := c.into(ctx, value, currency)
		if err != nil {
			t.Fatalf("into(%v, %q): %v", value, currency, err)
		}
		if !ok {
			return nil
		}
		return &got
	}

	rates := static()
	c := newConverter(rates, "EUR", day)
	expectAmount(t, "same currency", convert(c, 10, "EUR"), amount(10))
	expectAmount(t, "same currency in lowercase", convert(c, 10, "eur"), amount(10))
	if c.approximate() || rates.calls != 0 {
		t.Errorf("same currency: approximate %v after %d lookups, want neither", c.approximate(), rates.calls)
	}
	expectAmount(t, "dollars", convert(c, 10, "USD"), amount(8))
	expectAmount(t, "dollars again", convert(c, 20, "USD"), amount(16))
	if !c.approximate() || rates.calls != 1 {
		t.Errorf("dollars: approximate %v after %d lookups, want true after 1", c.approximate(), rates.calls)
	}
	expectAmount(t, "pounds", convert(c, 8, "GBP"), amount(10))
	expectAmount(t, "pence", convert(c, 800, "GBp"), amount(10))
	if got := c.missing(); len(got) != 0 {
		t.Errorf("missing = %v, want none", got)
	}
	for _, currency := range []string{"SEK", "SEK", "XXX", "CHF", "euro"} {
		expectAmount(t, currency, convert(c, 10, currency), nil)
	}
	if got, want := c.missing(), []string{"CHF", "SEK", "XXX", "euro"}; !slices.Equal(got, want) {
		t.Errorf("missing = %v, want %v", got, want)
	}

	c = newConverter(static(), "GBP", day)
	expectAmount(t, "pence into pounds", convert(c, 250, "GBX"), amount(2.5))
	if c.approximate() {
		t.Error("pence into pounds is exact")
	}

	for name, rates := range map[string]fx.Rates{"off": fx.Passthrough{}, "none": nil} {
		c = newConverter(rates, "EUR", day)
		expectAmount(t, name+": same currency", convert(c, 10, "EUR"), amount(10))
		expectAmount(t, name+": dollars", convert(c, 10, "USD"), nil)
		if got := c.missing(); !slices.Equal(got, []string{"USD"}) || c.approximate() {
			t.Errorf("%s: missing %v, approximate %v", name, got, c.approximate())
		}
	}

	// A failed lookup is an error, not a missing rate, and may work next time.
	failing := static()
	failing.err = errors.New("connection lost")
	c = newConverter(failing, "EUR", day)
	if _, ok, err := c.into(ctx, 10, "USD"); !errors.Is(err, failing.err) || ok {
		t.Errorf("failed lookup: ok %v, err %v", ok, err)
	}
	if got := c.missing(); len(got) != 0 {
		t.Errorf("missing after a failed lookup = %v, want none", got)
	}
	failing.err = nil
	expectAmount(t, "after the failure", convert(c, 10, "USD"), amount(8))
}
