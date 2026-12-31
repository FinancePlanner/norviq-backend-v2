package portfolio_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A US listing whose company reports in another currency counts in dollars:
// its holding needs no rate and is not left out.
func TestUSListingOfForeignReporterCountsInDollars(t *testing.T) {
	parityEnv(t, "true")
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/quote":
			_, _ = fmt.Fprintf(w, `{"c":340.75,"pc":338,"t":%d}`, time.Now().Unix())
		case "/stock/profile2":
			_, _ = w.Write([]byte(`{"currency":"TWD"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.Close)
	t.Setenv("FINNHUB_BASE_URL", stub.URL)
	a := parityApp(t)
	h := &harness{App: a}
	user := h.CreateUser("us-listing@example.com")
	list := h.list(user, "Main", true)
	h.stock(user, list, "TSM", 4, 200)

	s := h.unpricedSummary(t, user, "?portfolioId="+list.String())
	if s.TotalValue != 4*340.75 || s.TotalCost != 800 || len(s.Unpriced) != 0 || len(s.FxMissing) != 0 {
		t.Fatalf("%+v", s.raw)
	}
}
