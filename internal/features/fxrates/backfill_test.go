package fxrates_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/features/fxrates"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

func TestBackfillLoadsRange(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "DKK")
	stub := newRangeECBStub(t, map[string][]string{
		"DKK": {"2026-06-29", "2026-06-30", "2026-07-01", "2026-07-02", "2026-07-03"},
	})
	logger, _ := logs()
	from := time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)

	n, err := fxrates.Backfill(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, to, logger)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("inserted %d, want 5", n)
	}
	if q := stub.last["DKK"]; !strings.Contains(q, "startPeriod=2026-06-29") || !strings.Contains(q, "endPeriod=2026-07-03") {
		t.Fatalf("window %q", q)
	}
	n, err = fxrates.Backfill(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, to, logger)
	if err != nil || n != 0 {
		t.Fatalf("second run %d %v", n, err)
	}
}

func TestBackfillCurrencySet(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	seed(t, app) // one USD-base portfolio
	uid := app.CreateUser("fx2@example.com")
	if _, err := app.Deps.DB.Exec(ctx, `UPDATE users SET display_currency = 'EUR' WHERE id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1,'t','LSE1','GBp',1,now(),now())`,
		uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, _ := logs()
	from := time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)
	if _, err := fxrates.Backfill(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, from.AddDate(0, 0, 4), logger); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stub.quotes(), ","); got != "GBP,USD" {
		t.Fatalf("requested %s, want GBP,USD (once each, never EUR or GBp)", got)
	}
}
