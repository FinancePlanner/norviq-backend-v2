package dashboard

import (
	"testing"
	"time"

	"norviq-api/internal/features/statistics"

	"github.com/google/uuid"
)

var fxNow = time.Date(2026, 3, 16, 15, 30, 0, 0, time.UTC)

// fxSeed is the statistics brief's two-list user around fxNow: list A (the
// default) holds AAPL 10 × 90 USD, list B holds NOVO 2 × 650 DKK. Cached
// quotes AAPL 100 USD and NOVO 700 DKK, the day before's closes 98 and 686.
// The display currency is EUR, with EUR→USD 1.25 and EUR→DKK 7.0 stored.
func (a *dashApp) fxSeed(t *testing.T) (listA, listB uuid.UUID) {
	t.Helper()
	listA, listB = uuid.New(), uuid.New()
	a.exec(t, `INSERT INTO portfolio_lists (id, user_id, name, is_default, created_at) VALUES ($1, $3, 'A', true, now()), ($2, $3, 'B', false, now())`, listA, listB, a.user)
	a.exec(t, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, a.user)
	a.stock(t, listA, "AAPL", 10, 90)
	a.stock(t, listB, "NOVO", 2, 650)
	for _, q := range []struct {
		sym, ccy     string
		price, close float64
	}{{"AAPL", "USD", 100, 98}, {"NOVO", "DKK", 700, 686}} {
		a.exec(t, `INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1, 'p', $2, $3, $4, '2026-03-16T10:00:00Z', now())`,
			uuid.New(), q.sym, q.ccy, q.price)
		a.exec(t, `INSERT INTO price_history (id, symbol, date, open, high, low, close, created_at) VALUES ($1, $2, '2026-03-15', $3, $3, $3, $3, now())`,
			uuid.New(), q.sym, q.close)
	}
	for quote, rate := range map[string]string{"USD": "1.25", "DKK": "7.0"} {
		a.exec(t, `INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES (gen_random_uuid(), '2026-03-16', 'EUR', $1, $2::numeric)`, quote, rate)
	}
	return listA, listB
}

func (a *dashApp) stock(t *testing.T, list uuid.UUID, symbol string, shares, price float64) {
	t.Helper()
	a.exec(t, `INSERT INTO stocks (id, user_id, symbol, shares, buy_price, buy_date, created_at, portfolio_list_id)
		VALUES ($1, $2, $3, $4, $5, '2025-01-01', now(), $6)`, uuid.New(), a.user, symbol, shares, price, list)
}

// realStats is the statistics repository over the app's database at fxNow.
func (a *dashApp) realStats() *statistics.Repository {
	return statistics.NewRepository(a.Deps.DB).WithClock(func() time.Time { return fxNow })
}

// Characterisation: the dashboard over the real statistics overview with the
// flag off, as the code before display currency returns it. The day change
// is implied by each holding's rounded daily percent (2.04 %), so it is
// 19.99 + 27.99, not the quotes' 20 + 28.
func TestDashboardFlagOffDailyChangeLiteral(t *testing.T) {
	a := newDashApp(t, nil)
	a.fxSeed(t)
	svc := &Service{Stats: a.realStats()}
	got, err := svc.Dashboard(t.Context(), a.user)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalValue != 2400 || got.DailyChange != 47.98 || got.DailyChangePercent != 2.04 {
		t.Fatalf("%+v", got)
	}
	if len(got.TopPerformers) != 2 || got.TopPerformers[0].Symbol != "AAPL" || got.TopPerformers[0].Change != 19.99 ||
		got.TopPerformers[1].Symbol != "NOVO" || got.TopPerformers[1].Change != 27.99 {
		t.Fatalf("performers %+v", got.TopPerformers)
	}
}
