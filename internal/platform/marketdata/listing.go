package marketdata

import "regexp"

// usListing is a symbol without an exchange suffix: no colon, and no dot
// other than the one before share class A or B (BRK.B).
var usListing = regexp.MustCompile(`^[^.:]+(\.[AB])?$`)

// usCurrency is what every US listing trades in.
const usCurrency = "USD"

// IsUSListing reports whether the upper-case symbol names a US listing.
// Migration 00027 applies the same pattern in SQL.
func IsUSListing(symbol string) bool { return usListing.MatchString(symbol) }

// listingCurrency is the currency of symbol's prices when the provider did
// not name one, and whether it is certain: always USD for a US listing,
// otherwise fallback, which the cache must not write over a stored currency.
func listingCurrency(symbol, fallback string) (string, bool) {
	if IsUSListing(symbol) {
		return usCurrency, true
	}
	return fallback, false
}
