package assistant_test

import (
	"strings"
	"testing"
)

// While FX valuation is enabled the view-summary cache key carries the
// user's display currency, so a currency change never serves a narrative of
// amounts in the old one (TestViewSummaryCache pins the key without it).
func TestViewSummaryCacheKeyDisplayCurrency(t *testing.T) {
	t.Setenv("FX_VALUATION_ENABLED", "true")
	e := newInsightsEnv(t, nil, str(`{"title":"Spend","body":"You spent."}`))
	id, tok := e.pro("vs-fx@example.com")
	legacy := "viewsummary:ai:v1:expenses:" + strings.ToUpper(id.String())
	setCurrency := func(code string) {
		t.Helper()
		if _, err := e.Deps.DB.Exec(t.Context(), `UPDATE users SET display_currency = $2 WHERE id = $1`, id, code); err != nil {
			t.Fatal(err)
		}
	}

	setCurrency("DKK")
	r := e.Do("GET", viewPath("expenses"), tok, nil)
	expectStatus(t, r, 200)
	if e.cache.Has(legacy) || !e.cache.Has(legacy+":DKK") || e.chat.count() != 1 {
		t.Fatalf("first %s", r.Body)
	}
	r = e.Do("GET", viewPath("expenses"), tok, nil)
	if !strings.Contains(string(r.Body), `"isCached":true`) || e.chat.count() != 1 {
		t.Fatalf("same currency must hit: %s", r.Body)
	}

	setCurrency("EUR")
	r = e.Do("GET", viewPath("expenses"), tok, nil)
	if !strings.Contains(string(r.Body), `"isCached":false`) || e.chat.count() != 2 || !e.cache.Has(legacy+":EUR") {
		t.Fatalf("new currency must miss: %s", r.Body)
	}
}
