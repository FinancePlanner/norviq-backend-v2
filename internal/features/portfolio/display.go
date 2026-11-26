package portfolio

import (
	"context"
	"errors"
	"strings"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/store/portfoliodb"
	"norviq-api/internal/store/usersdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Where a resolved display currency came from (displayCurrencySource).
const (
	DisplayCurrencySourceUser      = "user"
	DisplayCurrencySourcePortfolio = "portfolio"
	DisplayCurrencySourceLocale    = "locale"
	DisplayCurrencySourceDefault   = "default"
)

// DefaultDisplayCurrency is the last resort of the display-currency fallback.
const DefaultDisplayCurrency = "EUR"

// regionCurrency maps an Accept-Language region to its currency. A mapped
// currency must still pass fx.Supported.
var regionCurrency = map[string]string{
	"PT": "EUR", "ES": "EUR", "FR": "EUR", "DE": "EUR", "IT": "EUR",
	"NL": "EUR", "IE": "EUR", "BE": "EUR", "AT": "EUR", "FI": "EUR",
	"US": "USD", "GB": "GBP", "CA": "CAD", "CH": "CHF", "DK": "DKK",
	"SE": "SEK", "NO": "NOK", "PL": "PLN", "JP": "JPY", "AU": "AUD",
}

// ResolveDisplayCurrency is the currency a user's cross-portfolio totals are
// shown in, and where it came from: the user's own choice ("user"), else the
// base currency of their default actual portfolio ("portfolio"), else the
// region of the request's Accept-Language ("locale"), else EUR ("default").
// An empty acceptLanguage (Q, Telegram, jobs) skips the locale step. It makes
// no ECB call.
func ResolveDisplayCurrency(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, acceptLanguage string) (code string, source string, err error) {
	chosen, err := usersdb.New(db).UserDisplayCurrency(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	if chosen != nil && fx.Supported(*chosen) {
		return *chosen, DisplayCurrencySourceUser, nil
	}
	base, err := portfoliodb.New(db).DefaultActualPortfolioBase(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	if err == nil && fx.Supported(base) {
		return base, DisplayCurrencySourcePortfolio, nil
	}
	if code, ok := localeCurrency(acceptLanguage); ok {
		return code, DisplayCurrencySourceLocale, nil
	}
	return DefaultDisplayCurrency, DisplayCurrencySourceDefault, nil
}

// localeCurrency maps the region of the first Accept-Language tag (q-values
// ignored) to a supported currency.
func localeCurrency(acceptLanguage string) (string, bool) {
	first, _, _ := strings.Cut(acceptLanguage, ",")
	tag, _, _ := strings.Cut(first, ";")
	_, region, found := strings.Cut(strings.TrimSpace(tag), "-")
	if !found {
		return "", false
	}
	code, ok := regionCurrency[strings.ToUpper(region)]
	if !ok || !fx.Supported(code) {
		return "", false
	}
	return code, true
}
