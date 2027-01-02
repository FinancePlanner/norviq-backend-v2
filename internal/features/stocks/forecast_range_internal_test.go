package stocks

import (
	"math"
	"testing"
)

func TestForecastPERange(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	for name, tc := range map[string]struct {
		forward, trailing *float64
		low, high         float64
	}{
		"expected earnings, not a weak year's": {v(40), v(108), 36, 44},
		"no expected earnings":                 {nil, v(30), 27, 33},
		"an expected loss":                     {v(-12), v(30), 27, 33},
		"neither":                              {nil, nil, 18, 22},
		"never closes":                         {v(4), nil, 8, 9},
	} {
		t.Run(name, func(t *testing.T) {
			low, high := forecastPERange(tc.forward, tc.trailing)
			if math.Abs(low-tc.low) > 1e-9 || math.Abs(high-tc.high) > 1e-9 {
				t.Errorf("%v to %v, want %v to %v", low, high, tc.low, tc.high)
			}
		})
	}
}
