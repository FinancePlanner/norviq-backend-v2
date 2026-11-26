package fx

import (
	"slices"
	"strings"
	"testing"
)

func TestSupportedCurrencies(t *testing.T) {
	// The 29 ECB reference-rate codes (retrieved 2026-11-26) plus EUR, and nothing else.
	want := strings.Fields("EUR USD JPY CZK DKK GBP HUF PLN RON SEK CHF ISK NOK TRY AUD BRL CAD CNY HKD IDR ILS INR KRW MXN MYR NZD PHP SGD THB ZAR")
	var got []string
	for c := range supported {
		got = append(got, c)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("supported set = %v, want %v", got, want)
	}
	for _, c := range want {
		if !Supported(c) {
			t.Errorf("Supported(%q) = false", c)
		}
	}
	for _, c := range []string{"TWD", "GBX", "usd", "Eur", ""} {
		if Supported(c) {
			t.Errorf("Supported(%q) = true, want false", c)
		}
	}
}
