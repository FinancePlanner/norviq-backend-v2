package fx

import "sort"

// supported is the set of currencies a user may pick as a display currency:
// the euro plus every currency the ECB publishes a euro reference rate for.
//
// Source: https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html
// (retrieved 2026-11-26; cross-checked against the daily eurofxref XML, rate
// date 2026-11-25). Codes are uppercase ISO 4217. TWD is not published, so it
// is not here. Update this set when the ECB adds or drops a currency.
var supported = map[string]struct{}{
	"EUR": {},
	"USD": {}, "JPY": {}, "CZK": {}, "DKK": {}, "GBP": {}, "HUF": {}, "PLN": {}, "RON": {}, "SEK": {}, "CHF": {},
	"ISK": {}, "NOK": {}, "TRY": {}, "AUD": {}, "BRL": {}, "CAD": {}, "CNY": {}, "HKD": {}, "IDR": {}, "ILS": {},
	"INR": {}, "KRW": {}, "MXN": {}, "MYR": {}, "NZD": {}, "PHP": {}, "SGD": {}, "THB": {}, "ZAR": {},
}

// Supported reports whether code is EUR or an ECB-published reference-rate
// currency. It is case-sensitive: only uppercase codes pass.
func Supported(code string) bool {
	_, ok := supported[code]
	return ok
}

// SupportedCodes lists every supported code, EUR included, sorted.
func SupportedCodes() []string {
	out := make([]string, 0, len(supported))
	for c := range supported {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}
