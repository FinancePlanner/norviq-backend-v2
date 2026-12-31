package goalplanning

import (
	"context"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/features/expenses"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/server"
	"norviq-api/internal/store/goalplanningdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// planNow is in January 2027, so the window is the year 2026.
var planNow = time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)

type planEnv struct {
	*testutil.App
	t    *testing.T
	s    *service
	user uuid.UUID
}

func newPlanEnv(t *testing.T) *planEnv {
	t.Helper()
	app := testutil.NewApp(t, []server.Feature{Feature{}})
	return &planEnv{
		App: app, t: t, user: app.CreateUser("sarah@example.com"),
		// Every instant must come from the now argument.
		s: &service{db: app.Deps.DB, q: goalplanningdb.New(app.Deps.DB), now: func() time.Time {
			t.Error("the plan read the clock")
			return time.Time{}
		}},
	}
}

func (e *planEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e *planEnv) budget(m, currency string, salary float64) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO budget_snapshots (id, user_id, month_start, net_salary, target_shares, currency_code)
		VALUES ($1, $2, $3, $4, '{}', $5)`, id, e.user, month(e.t, m).start(), salary, currency)
	return id
}

// split is how an amount is shared: "personal" or "shared", and the own share.
type split struct {
	mode  string
	share float64
}

var (
	personal = split{"personal", 100}
	// A personal amount counts in full, whatever share is stored with it.
	personalWithShare = split{"personal", 30}
	shared40          = split{"shared", 40}
)

func (e *planEnv) planned(snapshot uuid.UUID, pillar string, value float64, s split) {
	e.t.Helper()
	e.exec(`INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, split_mode, user_share_percent)
		VALUES ($1, $2, $3, 'Item', $4, $5, $6, $7)`, uuid.New(), snapshot, e.user, value, pillar, s.mode, s.share)
}

func (e *planEnv) spent(day, pillar string, value float64, s split) {
	e.t.Helper()
	e.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on, split_mode, user_share_percent)
		VALUES ($1, $2, 'Expense', $3, $4, $5::date, $6, $7)`, uuid.New(), e.user, value, pillar, day, s.mode, s.share)
}

func (e *planEnv) rate(day, quote, rate string) {
	e.t.Helper()
	e.exec(`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1, $2::date, 'EUR', $3, $4::numeric)`, uuid.New(), day, quote, rate)
}

func (e *planEnv) records(c *converter) (records, withoutRate []monthRecord, latestSalary *float64) {
	e.t.Helper()
	in, err := e.s.loadRecords(context.Background(), e.user, planNow, c, true)
	if err != nil {
		e.t.Fatalf("loadRecords: %v", err)
	}
	expectMonths(e.t, "months with an amount too large", in.tooLarge)
	return in.records, in.withoutRate, in.latestSalary
}

func (e *planEnv) typical(c *converter, real *float64, yearly ...yearlyCost) *typicalMonth {
	e.t.Helper()
	got, _, err := e.s.loadTypicalMonth(context.Background(), e.user, planNow, c, real, yearly)
	if err != nil {
		e.t.Fatalf("loadTypicalMonth: %v", err)
	}
	return got
}

func euros() *converter { return newConverter(fx.Passthrough{}, "EUR", planNow) }

func recordMonths(records []monthRecord) []calendarMonth {
	var out []calendarMonth
	for _, r := range records {
		out = append(out, r.month)
	}
	return out
}

func expectSpending(t *testing.T, r monthRecord, want map[string]float64) {
	t.Helper()
	for pillar := range r.spending {
		if _, ok := want[pillar]; !ok {
			t.Errorf("%s: unexpected pillar %q: %v", r.month, pillar, r.spending[pillar])
		}
	}
	for pillar, v := range want {
		if !closeTo(r.spending[pillar], v) {
			t.Errorf("%s: %s = %v, want %v", r.month, pillar, r.spending[pillar], v)
		}
	}
}

func TestRecordsMatchMonthlyReports(t *testing.T) {
	e := newPlanEnv(t)
	for i, m := range []string{"2026-10", "2026-11", "2026-12"} {
		e.budget(m, "EUR", 3000+100*float64(i))
		extra := float64(i) * 10.1
		e.spent(m+"-01", "fundamentals", 900.55+extra, personal)
		e.spent(m+"-28", "Fundamentals", 12.3, personalWithShare)
		e.spent(m+"-15", "fundamentals", 333.33, shared40)
		e.spent(m+"-15", "fun", 80, shared40)
		e.spent(m+"-15", "fun", 19.99+extra, personal)
		e.spent(m+"-20", "future_you", 200, personal)
		e.spent(m+"-20", "futureYou", 50, shared40)
		e.spent(m+"-21", "Pet care", 45.5, personal)
		e.spent(m+"-22", "--", 7, personal) // no canonical form
	}
	svc, err := expenses.SharedService(e.Deps)
	if err != nil {
		t.Fatal(err)
	}
	from, to := month(t, "2026-01").start(), month(t, "2027-01").start().AddDate(0, 0, -1)
	reports, err := svc.GetMonthlyReports(context.Background(), e.Deps.DB, e.user, &from, &to)
	if err != nil {
		t.Fatal(err)
	}
	records, _, _ := e.records(euros())
	if len(reports) != 3 || len(records) != 3 {
		t.Fatalf("%d reports and %d records, want 3 of each", len(reports), len(records))
	}
	for i, r := range records {
		report := reports[i]
		if r.month.String() != report.MonthStart[:7] {
			t.Fatalf("record %s against report %s", r.month, report.MonthStart)
		}
		total := 0.0
		for _, v := range r.spending {
			total += v
		}
		if !closeTo(total, report.MyActual) {
			t.Errorf("%s: total %v, want %v", r.month, total, report.MyActual)
		}
		// The report also lists the standard pillars without spending.
		want := map[string]float64{}
		for pillar, v := range report.MyPillarActuals {
			if v != 0 {
				want[pillar] = v
			}
		}
		expectSpending(t, r, want)
		if want["futureYou"] != 220 || want["petCare"] != 45.5 || want["--"] != 7 {
			t.Errorf("%s: the report has %v", r.month, want)
		}
		expectAmount(t, r.month.String()+" salary", r.salary, &report.Salary)
		if r.currencyGuessed {
			t.Errorf("%s: currency guessed despite a budget", r.month)
		}
	}
}

func TestMonthWithoutBudgetStillCounts(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newPlanEnv(t)
	e.rate("2027-01-15", "USD", "1.25")
	e.budget("2026-03", "USD", 2500)
	e.budget("2026-07", "EUR", 3000)
	for _, day := range []string{"2026-01-10", "2026-03-10", "2026-05-10", "2026-06-10", "2026-12-10"} {
		e.spent(day, "fun", 100, personal)
	}
	records, _, _ := e.records(newConverter(portfolio.RatesFor(e.Deps.DB), "EUR", planNow))
	want := []struct {
		month   string
		fun     float64
		salary  *float64
		guessed bool
	}{
		{"2026-01", 80, nil, true}, // March is the nearest budget
		{"2026-03", 80, amount(2000), false},
		{"2026-05", 80, nil, true},  // March and July are as near: the earlier one
		{"2026-06", 100, nil, true}, // July is nearer
		{"2026-12", 100, nil, true},
	}
	if len(records) != len(want) {
		t.Fatalf("records for %v", monthTexts(recordMonths(records)))
	}
	for i, w := range want {
		r := records[i]
		if r.month.String() != w.month || r.currencyGuessed != w.guessed || !sameAmount(r.salary, w.salary) {
			t.Errorf("record %d = %s, guessed %v, salary %v, want %+v", i, r.month, r.currencyGuessed, show(r.salary), w)
		}
		expectSpending(t, r, map[string]float64{"fun": w.fun})
	}
	got := surplus(surplusInput{records: records, window: finishedMonths(planNow)})
	expectMonths(t, "monthsWithGuessedCurrency", got.monthsWithGuessedCurrency, "2026-01", "2026-05", "2026-06", "2026-12")
}

// The nearest budget can come after the window.
func TestDecemberTakesJanuarysCurrency(t *testing.T) {
	e := newPlanEnv(t)
	e.budget("2026-09", "EUR", 3000)
	e.budget("2027-01", "USD", 0)
	e.spent("2026-12-10", "fun", 100, personal)

	rates := fx.Static([]fx.DailyRate{{Date: planNow, Quote: "USD", Rate: "1.25"}})
	records, withoutRate, _ := e.records(newConverter(rates, "EUR", planNow))
	expectMonths(t, "months", recordMonths(records), "2026-12")
	expectMonths(t, "months without a rate", recordMonths(withoutRate))
	if len(records) == 1 {
		expectSpending(t, records[0], map[string]float64{"fun": 80})
	}
	got := surplus(surplusInput{records: records, withoutRate: withoutRate, window: finishedMonths(planNow)})
	expectMonths(t, "monthsWithGuessedCurrency", got.monthsWithGuessedCurrency, "2026-12")

	// Without a rate the month is not used, and its currency is still a guess.
	records, withoutRate, _ = e.records(newConverter(fx.Static(nil), "EUR", planNow))
	got = surplus(surplusInput{records: records, withoutRate: withoutRate, window: finishedMonths(planNow)})
	expectMonths(t, "monthsUsed", got.monthsUsed)
	expectMonths(t, "monthsWithoutRate", got.monthsWithoutRate, "2026-12")
	expectMonths(t, "monthsWithGuessedCurrency, no rate", got.monthsWithGuessedCurrency, "2026-12")
}

// Nothing of a month with an amount too large is converted, so its currency is
// neither missed nor a reason to call the plan approximate.
func TestMonthWithAnAmountTooLargeNeedsNoRate(t *testing.T) {
	usd := fx.Static([]fx.DailyRate{{Date: planNow, Quote: "USD", Rate: "1.25"}})
	for name, rates := range map[string]fx.Rates{"with a rate": usd, "without a rate": fx.Static(nil)} {
		t.Run(name, func(t *testing.T) {
			e := newPlanEnv(t)
			e.budget("2026-10", "EUR", 3000)
			e.spent("2026-10-10", "fun", 500, personal)
			e.planned(e.budget("2026-11", "USD", 3000), "fun", 100, personal)
			e.spent("2026-11-10", "fun", 1, personal)
			e.spent("2026-11-10", "pets", 2e12, personal)
			e.planned(e.budget("2026-12", "USD", 2e12), "fun", 100, personal)

			c := newConverter(rates, "EUR", planNow)
			in, err := e.s.loadRecords(context.Background(), e.user, planNow, c, true)
			if err != nil {
				t.Fatal(err)
			}
			expectMonths(t, "months", recordMonths(in.records), "2026-10")
			expectMonths(t, "months without a rate", recordMonths(in.withoutRate))
			expectMonths(t, "months with an amount too large", in.tooLarge, "2026-11", "2026-12")
			typical, tooLarge, err := e.s.loadTypicalMonth(context.Background(), e.user, planNow, c, amount(100), nil)
			if err != nil || typical != nil || tooLarge == nil || *tooLarge != month(t, "2026-12") {
				t.Errorf("typical month %+v, too large %v, error %v", typical, tooLarge, err)
			}
			if len(c.missing()) != 0 || c.approximate() {
				t.Errorf("missing %v, approximate %v, want none, false", c.missing(), c.approximate())
			}
		})
	}
}

// Only the currencies of salaries that the income is made of are converted.
func TestUnusedSalaryIsNotConverted(t *testing.T) {
	rates := fx.Static([]fx.DailyRate{{Date: planNow, Quote: "USD", Rate: "1.25"}})
	for _, tc := range []struct {
		name        string
		december    float64 // salary of the used month
		withSalary  bool
		latest      *float64
		approximate bool
	}{
		{"a used month has a salary", 3000, true, nil, false},
		{"no used month has a salary", 0, true, amount(3200), true},
		{"the user entered an income", 0, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPlanEnv(t)
			e.budget("2026-12", "EUR", tc.december)
			e.spent("2026-12-10", "fun", 100, personal)
			e.budget("2027-01", "USD", 4000)
			c := newConverter(rates, "EUR", planNow)
			in, err := e.s.loadRecords(context.Background(), e.user, planNow, c, tc.withSalary)
			if err != nil {
				t.Fatal(err)
			}
			records, latest := in.records, in.latestSalary
			expectMonths(t, "months", recordMonths(records), "2026-12")
			expectAmount(t, "latest salary", latest, tc.latest)
			if c.approximate() != tc.approximate {
				t.Errorf("approximate = %v, want %v", c.approximate(), tc.approximate)
			}
			if !tc.withSalary && len(records) == 1 && records[0].salary != nil {
				t.Errorf("salary = %v, want none", *records[0].salary)
			}

			c = newConverter(fx.Static(nil), "EUR", planNow)
			if _, err := e.s.loadRecords(context.Background(), e.user, planNow, c, tc.withSalary); err != nil {
				t.Fatal(err)
			}
			if got := len(c.missing()) > 0; got != tc.approximate {
				t.Errorf("missing = %v", c.missing())
			}
		})
	}
}

func TestNoBudgetAtAll(t *testing.T) {
	e := newPlanEnv(t)
	e.spent("2026-12-10", "fun", 100, personal)
	c := euros()
	records, _, latest := e.records(c)
	if len(records) != 1 || !records[0].currencyGuessed || records[0].salary != nil || latest != nil {
		t.Fatalf("records %+v, latest salary %v", records, show(latest))
	}
	expectSpending(t, records[0], map[string]float64{"fun": 100}) // in the plan currency
	if got := e.typical(c, amount(500)); got != nil {
		t.Errorf("typical month without a budget = %+v, want nil", got)
	}
}

func TestCurrentMonthNeverCounts(t *testing.T) {
	e := newPlanEnv(t)
	e.budget("2026-12", "EUR", 3000)
	e.budget("2027-01", "EUR", 3200)
	e.budget("2027-02", "EUR", 9000)
	e.spent("2025-12-31", "fun", 1, personal)
	e.spent("2026-01-01", "fun", 10, personal)
	e.spent("2026-12-31", "fun", 100, personal)
	e.spent("2027-01-01", "fun", 1000, personal)
	e.spent("2027-02-01", "fun", 10000, personal)
	other := e.CreateUser("other@example.com")
	e.exec(`INSERT INTO expenses (id, user_id, title, amount, pillar, occurred_on) VALUES ($1, $2, 'Theirs', 5, 'fun', '2026-06-10')`, uuid.New(), other)

	records, _, latest := e.records(euros())
	expectMonths(t, "months", recordMonths(records), "2026-01", "2026-12")
	if len(records) == 2 {
		expectSpending(t, records[0], map[string]float64{"fun": 10})
		expectSpending(t, records[1], map[string]float64{"fun": 100})
	}
	expectAmount(t, "latest salary", latest, nil) // December has one
}

func TestCopiedSalaryMonthsNeverCount(t *testing.T) {
	e := newPlanEnv(t)
	for _, m := range finishedMonths(planNow) {
		e.budget(m.String(), "EUR", 3260)
	}
	// This month's salary is known; next month's budget is only a plan.
	e.budget("2027-01", "EUR", 3300)
	e.budget("2027-02", "EUR", 9000)
	records, _, latest := e.records(euros())
	if len(records) != 0 {
		t.Errorf("records for %v, want none", monthTexts(recordMonths(records)))
	}
	expectAmount(t, "latest salary", latest, amount(3300))
	got := surplus(surplusInput{records: records, latestSalary: latest, window: finishedMonths(planNow)})
	expectAmount(t, "amount", got.amount, nil)
}

// The app stores a salary of 0 when it creates a month for its first expense.
func TestSalaryOfZeroIsUnknown(t *testing.T) {
	e := newPlanEnv(t)
	e.budget("2026-09", "EUR", 1000)
	e.budget("2026-10", "EUR", 3000)
	e.planned(e.budget("2026-12", "EUR", 0), "fun", 100, personal)
	e.budget("2027-02", "EUR", 9000)
	e.spent("2026-12-10", "fun", 100, personal)

	c := euros()
	records, withoutRate, latest := e.records(c)
	expectMonths(t, "months", recordMonths(records), "2026-12")
	expectAmount(t, "latest salary", latest, amount(3000))
	got := surplus(surplusInput{records: records, withoutRate: withoutRate, latestSalary: latest, window: finishedMonths(planNow)})
	expectAmount(t, "income", got.income, amount(3000))
	if got := e.typical(c, amount(500)); got != nil {
		t.Errorf("typical month without take-home = %+v, want nil", got)
	}
}

func TestSpendingInAnotherCurrency(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flag     string
		withRate bool
		counts   bool
	}{
		{"with a rate", "true", true, true},
		{"without a rate", "true", false, false},
		{"valuation off", "false", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FX_VALUATION_ENABLED", tc.flag)
			e := newPlanEnv(t)
			if tc.withRate {
				e.rate("2026-11-30", "USD", "2") // the month's own rate is not used
				e.rate("2027-01-15", "USD", "1.25")
			}
			november := e.budget("2026-11", "USD", 3000)
			e.planned(november, "fun", 1000, personal)
			e.spent("2026-11-10", "fun", 1250, personal)
			e.budget("2026-10", "EUR", 3000)
			e.spent("2026-10-10", "fun", 500, personal)

			c := newConverter(portfolio.RatesFor(e.Deps.DB), "EUR", planNow)
			records, withoutRate, latest := e.records(c)
			typical := e.typical(c, amount(100))
			if !tc.counts {
				expectMonths(t, "months", recordMonths(records), "2026-10")
				expectMonths(t, "months without a rate", recordMonths(withoutRate), "2026-11")
				expectAmount(t, "latest salary", latest, nil)
				if typical != nil {
					t.Errorf("typical month = %+v, want nil", typical)
				}
				if got := c.missing(); !slices.Equal(got, []string{"USD"}) || c.approximate() {
					t.Errorf("missing %v, approximate %v, want USD, false", got, c.approximate())
				}
				return
			}
			expectMonths(t, "months", recordMonths(records), "2026-10", "2026-11")
			expectMonths(t, "months without a rate", recordMonths(withoutRate))
			if len(records) == 2 {
				expectSpending(t, records[1], map[string]float64{"fun": 1000})
				expectAmount(t, "salary", records[1].salary, amount(2400))
			}
			expectAmount(t, "latest salary", latest, nil)
			if typical == nil || !closeTo(typical.takeHome, 2400) || !closeTo(typical.fun, 800) {
				t.Errorf("typical month = %+v, want take-home 2400 and Fun 800", typical)
			}
			if len(c.missing()) != 0 || !c.approximate() {
				t.Errorf("missing %v, approximate %v, want none, true", c.missing(), c.approximate())
			}
		})
	}
}

func TestTypicalMonthSarah(t *testing.T) {
	e := newPlanEnv(t)
	past := e.budget("2026-12", "EUR", 3260)
	e.planned(past, "fundamentals", 1000, personalWithShare)
	e.planned(past, "Fundamentals", 1865, shared40) // 746
	e.planned(past, "fun", 750, personal)
	e.planned(past, "future_you", 400, personal)
	e.planned(e.budget("2026-11", "EUR", 1), "fun", 1, personal)
	e.planned(e.budget("2027-02", "EUR", 2), "fun", 2, personal)

	got := e.typical(euros(), amount(514), yearlyCost{name: "Car insurance", amount: 600, month: 3})
	want := typicalMonth{takeHome: 3260, fundamentals: 1746, fun: 750, left: 764, gap: 250, yearlyCosts: 50, notFound: 200}
	if got == nil || *got != want {
		t.Fatalf("typical month = %+v, want %+v", got, want)
	}
	if got := e.typical(euros(), nil); got != nil {
		t.Errorf("typical month without a real number = %+v, want nil", got)
	}

	// This month's budget comes before the latest past one.
	current := e.budget("2027-01", "EUR", 3000)
	e.planned(current, "fun", 500, personal)
	e.planned(current, "pets", 300, shared40)
	got = e.typical(euros(), amount(514))
	want = typicalMonth{takeHome: 3000, fun: 500, other: 120, left: 2380, gap: 1866, notFound: 1866}
	if got == nil || *got != want {
		t.Errorf("typical month = %+v, want %+v", got, want)
	}
}

// plannedIn plans a personal amount in a category of the user.
func (e *planEnv) plannedIn(snapshot uuid.UUID, category, pillar string, value float64) {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO expense_categories (id, user_id, name, is_default) VALUES ($1, $2, $3, false)`, id, e.user, category)
	e.exec(`INSERT INTO budget_plan_items (id, snapshot_id, user_id, title, planned_amount, pillar, category_id)
		VALUES ($1, $2, $3, 'Item', $4, $5, $6)`, uuid.New(), snapshot, e.user, value, pillar, id)
}

// expectTypical compares the typical month next to a real number of 1000.
func (e *planEnv) expectTypical(want *typicalMonth) {
	e.t.Helper()
	got := e.typical(euros(), amount(1000))
	if got == nil || want == nil {
		if got != nil || want != nil {
			e.t.Errorf("typical month = %+v, want %+v", got, want)
		}
		return
	}
	if *got != *want {
		e.t.Errorf("typical month = %+v, want %+v", *got, *want)
	}
}

// A month created by an expense before a later budget has a salary and the
// subscriptions, but no plan. Older versions left the current month like that
// too.
func TestTypicalMonthSkipsMonthsWithoutAPlan(t *testing.T) {
	// The subscription is part of December's plan.
	december := &typicalMonth{takeHome: 3000, fundamentals: 1500, fun: 250, left: 1250, gap: 250, notFound: 250}
	planDecember := func(e *planEnv) {
		snapshot := e.budget("2026-12", "EUR", 3000)
		e.plannedIn(snapshot, "Rent", "fundamentals", 1500)
		e.planned(snapshot, "fun", 200, personal)
		e.plannedIn(snapshot, "SUBSCRIPTIONS", "fun", 50)
	}

	t.Run("salary never entered", func(t *testing.T) {
		e := newPlanEnv(t)
		planDecember(e)
		e.planned(e.budget("2027-01", "EUR", 0), "fun", 100, personal)
		e.expectTypical(december)
	})
	t.Run("only subscriptions", func(t *testing.T) {
		e := newPlanEnv(t)
		planDecember(e)
		e.plannedIn(e.budget("2027-01", "EUR", 3000), "Subscriptions", "fun", 50)
		e.expectTypical(december)
	})
	t.Run("created by the first expense", func(t *testing.T) {
		e := newPlanEnv(t)
		planDecember(e)
		svc, err := expenses.SharedService(e.Deps)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.EnsureSnapshotExists(context.Background(), e.Deps.DB, e.user, month(t, "2027-01").start(), ""); err != nil {
			t.Fatal(err)
		}
		var salary, planned float64
		if err := e.Deps.DB.QueryRow(context.Background(), `SELECT b.net_salary, sum(i.planned_amount)
			FROM budget_snapshots b JOIN budget_plan_items i ON i.snapshot_id = b.id
			WHERE b.user_id = $1 AND b.month_start = '2027-01-01' GROUP BY b.id`, e.user).Scan(&salary, &planned); err != nil {
			t.Fatal(err)
		}
		if salary != 3000 || planned != 1750 {
			t.Fatalf("January was created with salary %v and %v planned, want 3000 and 1750", salary, planned)
		}
		e.expectTypical(december)
	})
	t.Run("nothing planned but Future You", func(t *testing.T) {
		e := newPlanEnv(t)
		planDecember(e)
		january := e.budget("2027-01", "EUR", 3000)
		for _, pillar := range []string{"futureYou", "future_you", " Future You ", "FUTURE-YOU"} {
			e.planned(january, pillar, 100, personal)
		}
		e.planned(january, "fun", 0, personal)
		e.expectTypical(december)
	})
	t.Run("only such months", func(t *testing.T) {
		e := newPlanEnv(t)
		e.planned(e.budget("2026-10", "EUR", 0), "fun", 100, personal)
		e.budget("2026-11", "EUR", 3000)
		e.plannedIn(e.budget("2026-12", "EUR", 3000), "Subscriptions", "fun", 50)
		e.plannedIn(e.budget("2027-01", "EUR", 3000), "subscriptions", "fun", 50)
		e.planned(e.budget("2027-02", "EUR", 3000), "fun", 100, personal) // still to come
		e.expectTypical(nil)
	})
}
