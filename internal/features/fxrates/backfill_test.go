package fxrates_test

import (
	"context"
	"net/http"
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

	n, failed, err := fxrates.Backfill(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, to, logger)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 || len(failed) != 0 {
		t.Fatalf("inserted %d failed %v, want 5 and none", n, failed)
	}
	if q := stub.last["DKK"]; !strings.Contains(q, "startPeriod=2026-06-29") || !strings.Contains(q, "endPeriod=2026-07-03") {
		t.Fatalf("window %q", q)
	}
	n, failed, err = fxrates.Backfill(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, to, logger)
	if err != nil || n != 0 || len(failed) != 0 {
		t.Fatalf("second run %d %v %v", n, failed, err)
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
	if _, _, err := fxrates.Backfill(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, from, from.AddDate(0, 0, 4), logger); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stub.quotes(), ","); got != strings.Join(allECB, ",") {
		t.Fatalf("requested %s, want every supported code once each (never EUR or GBp)", got)
	}
}

func TestBackfillReportsFailedCurrencies(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "DKK", "CHF")
	stub := newRangeECBStub(t, map[string][]string{"CHF": {"2026-06-29"}})
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "D.DKK.") {
			return &http.Response{StatusCode: 500, Body: http.NoBody, Header: http.Header{}}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	logger, _ := logs()
	from := time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC)
	n, failed, err := fxrates.Backfill(context.Background(), app.Deps.DB, client, stub.srv.URL, from, from, logger)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(failed) != 1 || failed[0] != "DKK" {
		t.Fatalf("inserted %d failed %v, want 1 and [DKK]", n, failed)
	}
}
