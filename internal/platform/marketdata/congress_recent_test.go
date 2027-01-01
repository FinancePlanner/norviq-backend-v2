package marketdata

import (
	"net/http"
	"strconv"
	"testing"

	"norviq-api/internal/platform/cache"
)

// FMP refuses a limit above the plan's with no rows at all, so the website's
// request for 100 always came back empty.
func TestRecentCongressTradesStaysWithinThePlan(t *testing.T) {
	st := newStub(t)
	latest := func(symbol string) func(*http.Request) (int, any) {
		return func(r *http.Request) (int, any) {
			limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
			if err != nil || limit > 25 {
				return http.StatusPaymentRequired, "Premium Query Parameter: 'limit' must be between 0 and 25"
			}
			rows := make([]map[string]any, limit)
			for i := range rows {
				rows[i] = map[string]any{"symbol": symbol, "transactionDate": "2026-12-01", "firstName": "A", "lastName": "B", "type": "Purchase"}
			}
			return http.StatusOK, rows
		}
	}
	st.mu.Lock()
	st.routes["/stable/senate-latest"] = latest("NVDA")
	st.routes["/stable/house-latest"] = latest("AAPL")
	st.mu.Unlock()

	mem := cache.NewMemory()
	svc := &Service{Cache: mem, FMP: &FMP{BaseURL: st.srv.URL, APIKey: "test", Client: st.srv.Client(), Cache: mem}}
	for limit, want := range map[int]int{100: 50, 10: 10} {
		resp, err := svc.RecentCongressTrades(t.Context(), limit)
		if err != nil || len(resp.Trades) != want {
			t.Errorf("limit %d: %d trades, want %d (%v)", limit, len(resp.Trades), want, err)
		}
	}
}
