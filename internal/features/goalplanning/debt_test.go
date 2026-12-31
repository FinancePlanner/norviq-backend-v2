package goalplanning

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"testing"
	"time"

	"norviq-api/internal/store/goalplanningdb"
)

func nearly(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	if math.Abs(got-want) > tolerance {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
}

func TestDebtPayment(t *testing.T) {
	nearly(t, "18%", debtPayment(2400, 0.18, 12), 220.03, 0.01)
	nearly(t, "no interest", debtPayment(2400, 0, 12), 200, 0.000_001)
	nearly(t, "due now", debtPayment(2400, 0.18, 0), 2400*1.015, 0.000_001)
	nearly(t, "nothing owed", debtPayment(0, 0.18, 12), 0, 0)
}

func TestDebtMonths(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		balance, rate, payment float64
		want                   *int
	}{
		{"the minimum alone takes five years", 2400, 0.18, 60, intPtr(62)},
		{"a payment equal to the interest never clears it", 2400, 0.18, 36, nil},
		{"a payment below the interest never clears it", 2400, 0.18, 30, nil},
		{"no payment", 2400, 0, 0, nil},
		{"no interest", 2400, 0, 200, intPtr(12)},
		{"nothing owed", 0, 0.18, 60, intPtr(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := debtMonths(tc.balance, tc.rate, tc.payment)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %v, want %v", deref(got), deref(tc.want))
			}
		})
	}
}

func deref(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestDebtBalanceAfter(t *testing.T) {
	nearly(t, "cleared on schedule", debtBalanceAfter(2400, 0.18, 220.04, 12, nil), 0, 0)
	nearly(t, "minimum only, one month", debtBalanceAfter(2400, 0.18, 60, 1, nil), 2376, 0.000_001)
	nearly(t, "extra money in the first month", debtBalanceAfter(2400, 0.18, 60, 1, map[int]float64{1: 100}), 2276, 0.000_001)
	nearly(t, "extra money in the open month", debtBalanceAfter(2400, 0.18, 60, 0, map[int]float64{1: 400}), 2000, 0.000_001)
	nearly(t, "never below zero", debtBalanceAfter(100, 0.18, 60, 5, map[int]float64{9: 50}), 0, 0)
}

// exactInterest walks the debt with 300 decimal digits. Its last payment is what
// is left by then.
func exactInterest(balance, annualRate, payment float64, months int) float64 {
	number := func(v float64) *big.Float { return new(big.Float).SetPrec(1000).SetFloat64(v) }
	left, total := number(balance), number(0)
	rate := new(big.Float).Quo(number(annualRate), number(12))
	for month := 1; month <= months && left.Sign() > 0; month++ {
		interest := new(big.Float).Mul(left, rate)
		total.Add(total, interest)
		left.Add(left, interest)
		left.Sub(left, number(payment))
	}
	out, _ := total.Float64()
	return out
}

// A float error in the balance grows by the interest every month, so walking a
// long, expensive debt month by month ends far from the truth.
func TestDebtInterestIsExact(t *testing.T) {
	d := planGoal{kind: planDebt, balance: 2400, debtRate: 1, minimum: 60, months: 480}.debtDTO()
	nearly(t, "payment", d.Payment, 200, 0.000_001)
	nearly(t, "interest", d.Interest, 93_600, 0.01)

	// The minimum is that payment already, also after a conversion.
	for _, rate := range []float64{1, 0.8, 1.15214} {
		for _, months := range []int{360, 480, 1200} {
			d := planGoal{kind: planDebt, balance: 2400 * rate, debtRate: 1, minimum: 200 * rate, months: months}.debtDTO()
			what := fmt.Sprintf("a minimum of 200 * %v over %d months", rate, months)
			nearly(t, what+": new money", d.NewMoney, 0, 0.000_001)
			nearly(t, what+": interest", d.Interest, (200*float64(months)-2400)*rate, 0.01)
		}
	}

	for _, rate := range []float64{0, 0.05, 0.18, 0.3, 1} {
		for _, months := range []int{1, 13, 120, 480, 1200} {
			g := planGoal{kind: planDebt, balance: 2400, debtRate: rate, months: months}
			d := g.debtDTO()
			// The level payment clears the debt with the last month.
			nearly(t, fmt.Sprintf("%v over %d months", rate, months), d.Interest, d.Payment*float64(months)-2400, 0.01)
			if d.Interest < 0 {
				t.Errorf("%v over %d months: interest %v", rate, months, d.Interest)
			}

			// A minimum above that payment clears it earlier.
			g.minimum = d.Payment*1.05 + 1
			d = g.debtDTO()
			want := exactInterest(2400, rate, g.minimum, months)
			nearly(t, fmt.Sprintf("minimum above it, %v over %d months", rate, months), d.Interest, want, 0.01)
			if d.InterestOnMinimum == nil {
				t.Fatalf("%v over %d months: never clears on a minimum of %v", rate, months, g.minimum)
			}
			nearly(t, fmt.Sprintf("on the minimum, %v over %d months", rate, months), *d.InterestOnMinimum, want, 0.01)
		}
	}
}

// Savings and debts have no other warning today. Should one come, the plan has
// no reason to hide it.
func TestThePlanKeepsOtherWarnings(t *testing.T) {
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	goal := &goalplanningdb.FinancialGoal{TargetAmount: 2400, TargetDate: now.AddDate(1, 0, 0), CreatedAt: &now}
	forecast := &goalForecast{open: monthOf(now), path: []float64{0}}
	const never = "The monthly payment doesn't cover the interest, so this debt never clears."
	for _, tc := range []struct{ has, want []string }{
		{[]string{"Estimated.", never}, []string{"Estimated."}},
		{[]string{never}, []string{}},
		{[]string{}, []string{}},
	} {
		p := Progress{Warnings: tc.has}
		forecast.project(&p, goal, now)
		if !reflect.DeepEqual(p.Warnings, tc.want) {
			t.Errorf("warnings %#v, want %#v", p.Warnings, tc.want)
		}
	}
}
