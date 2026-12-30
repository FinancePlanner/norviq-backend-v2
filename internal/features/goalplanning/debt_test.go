package goalplanning

import (
	"math"
	"testing"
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
