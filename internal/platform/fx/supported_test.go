package fx

import "testing"

func TestSupportedCurrencies(t *testing.T) {
	for _, c := range []string{"EUR", "USD", "DKK", "CHF", "GBP"} {
		if !Supported(c) {
			t.Errorf("Supported(%q) = false, want true", c)
		}
	}
	for _, c := range []string{"TWD", "GBX", "usd", ""} {
		if Supported(c) {
			t.Errorf("Supported(%q) = true, want false", c)
		}
	}
	if len(supported) != 30 {
		t.Errorf("supported has %d codes, want 30 (29 ECB + EUR)", len(supported))
	}
}
