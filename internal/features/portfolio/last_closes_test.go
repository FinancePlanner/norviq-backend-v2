package portfolio_test

import (
	"context"
	"testing"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/store/portfoliodb"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// countingDB wraps a DBTX and counts every statement issued through it.
type countingDB struct {
	portfoliodb.DBTX
	n int
}

func (c *countingDB) Exec(ctx context.Context, sql string, args ...interface{}) (pgconn.CommandTag, error) {
	c.n++
	return c.DBTX.Exec(ctx, sql, args...)
}

func (c *countingDB) Query(ctx context.Context, sql string, args ...interface{}) (pgx.Rows, error) {
	c.n++
	return c.DBTX.Query(ctx, sql, args...)
}

func (c *countingDB) QueryRow(ctx context.Context, sql string, args ...interface{}) pgx.Row {
	c.n++
	return c.DBTX.QueryRow(ctx, sql, args...)
}

// TestLastClosesBatchMatchesPerSymbol pins the per-symbol close rule: the
// latest bar decides, with no fallback to an earlier one, and the whole set is
// read in a single query.
func TestLastClosesBatchMatchesPerSymbol(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	day := portfolio.StartOfDay(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	put := func(key string, d time.Time, close float64, currency string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
			VALUES ($1, $2, $3, $3, $3, $3, $3, $4, 'test')`, key, d.Format("2006-01-02"), close, currency); err != nil {
			t.Fatal(err)
		}
	}
	// FRESH: an older good bar, then a recent good one (the latest decides).
	put("FRESH", portfolio.AddDays(day, -5), 10, "USD")
	put("FRESH", portfolio.AddDays(day, -1), 12.5, "USD")
	// STALE: only a close older than 31 days.
	put("STALE", portfolio.AddDays(day, -40), 7, "USD")
	// ZERO: a good earlier bar, then a latest bar at price 0: no fallback.
	put("ZERO", portfolio.AddDays(day, -6), 9, "USD")
	put("ZERO", portfolio.AddDays(day, -2), 0, "USD")
	// NOCCY: a latest bar with no currency.
	put("NOCCY", portfolio.AddDays(day, -3), 4, "")
	// GONE has no bars.

	run := func(symbols []string) (map[string]portfolio.Price, int) {
		t.Helper()
		db := &countingDB{DBTX: pool}
		got, err := portfolio.SnapshotValuator{DB: db}.LastCloses(ctx, symbols, day)
		if err != nil {
			t.Fatal(err)
		}
		return got, db.n
	}

	t.Run("four symbols", func(t *testing.T) {
		got, n := run([]string{"FRESH", "STALE", "ZERO", "GONE", "NOCCY"})
		if len(got) != 1 || got["FRESH"].Value != 12.5 || got["FRESH"].Currency != "USD" {
			t.Fatalf("got %+v, want only FRESH = 12.5 USD", got)
		}
		if n != 1 {
			t.Fatalf("issued %d queries, want exactly 1", n)
		}
	})

	t.Run("same key twice", func(t *testing.T) {
		got, n := run([]string{"fresh", " FRESH ", "Fresh"})
		if len(got) != 1 || got["FRESH"].Value != 12.5 {
			t.Fatalf("got %+v, want one FRESH = 12.5", got)
		}
		if n != 1 {
			t.Fatalf("issued %d queries, want exactly 1", n)
		}
	})

	t.Run("empty list", func(t *testing.T) {
		got, n := run(nil)
		if len(got) != 0 {
			t.Fatalf("got %+v, want empty", got)
		}
		if n != 0 {
			t.Fatalf("issued %d queries, want none", n)
		}
	})
}
