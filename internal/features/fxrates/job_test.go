package fxrates_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/fxrates"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

type ecbStub struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits []string
	last map[string]string // quote -> raw query
}

func newECBStub(t *testing.T) *ecbStub {
	t.Helper()
	s := &ecbStub{last: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		s.mu.Lock()
		s.hits = append(s.hits, path)
		s.mu.Unlock()
		parts := strings.Split(path, "/")
		key := parts[len(parts)-1] // D.USD.EUR.SP00.A
		quote := strings.Split(key, ".")[1]
		s.mu.Lock()
		s.last[quote] = r.URL.RawQuery
		s.mu.Unlock()
		header := "OBS_STATUS,OBS_VALUE,KEY,TIME_PERIOD\n"
		switch quote {
		case "USD":
			_, _ = w.Write([]byte(header + "A,1.0512,EXR." + key + ",2026-11-24\nA,1.0480,EXR." + key + ",2026-11-21\n"))
		case "GBP":
			_, _ = w.Write([]byte(header + "A,0.8800,EXR." + key + ",2026-11-24\n"))
		case "DKK":
			_, _ = w.Write([]byte(header + "A,7.4600,EXR." + key + ",2026-11-24\n"))
		case "TWD", "NOK":
			_, _ = w.Write([]byte(header))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// newRangeECBStub serves the listed TARGET days per quote, whatever the
// requested window.
func newRangeECBStub(t *testing.T, days map[string][]string) *ecbStub {
	t.Helper()
	s := &ecbStub{last: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		key := parts[len(parts)-1]
		quote := strings.Split(key, ".")[1]
		s.mu.Lock()
		s.hits = append(s.hits, r.URL.Path)
		s.last[quote] = r.URL.RawQuery
		s.mu.Unlock()
		var b strings.Builder
		b.WriteString("OBS_STATUS,OBS_VALUE,KEY,TIME_PERIOD\n")
		for _, d := range days[quote] {
			b.WriteString("A,7.4600,EXR." + key + "," + d + "\n")
		}
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *ecbStub) quotes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, h := range s.hits {
		p := strings.Split(h, "/")
		out = append(out, strings.Split(p[len(p)-1], ".")[1])
	}
	sort.Strings(out)
	return out
}

func seed(t *testing.T, app *testutil.App, quoteCurrencies ...string) {
	t.Helper()
	ctx := context.Background()
	uid := app.CreateUser("fx@example.com")
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO portfolio_lists (id, user_id, name, base_currency, created_at) VALUES ($1,$2,'fx','USD', now())`,
		uuid.New(), uid); err != nil {
		t.Fatalf("seed list: %v", err)
	}
	for i, c := range quoteCurrencies {
		if _, err := app.Deps.DB.Exec(ctx,
			`INSERT INTO quote_cache (id, provider, symbol, currency, price, as_of, created_at) VALUES ($1,'t',$2,$3,1,now(),now())`,
			uuid.New(), "SYM"+string(rune('A'+i)), c); err != nil {
			t.Fatalf("seed quote: %v", err)
		}
	}
}

func logs() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestRunECBTick(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "GBp", "DKK", "EUR", "GBP")
	stub := newECBStub(t)
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	n, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 { // USD 2 + GBP 1 + DKK 1
		t.Fatalf("inserted %d", n)
	}
	if got := strings.Join(stub.quotes(), ","); got != strings.Join(allECB, ",") {
		t.Fatalf("requested %s", got)
	}
	if q := stub.last["USD"]; !strings.Contains(q, "startPeriod=2026-11-15") || !strings.Contains(q, "endPeriod=2026-11-25") {
		t.Fatalf("window %q", q)
	}
	n, err = fxrates.RunECBTick(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger)
	if err != nil || n != 0 {
		t.Fatalf("second run %d %v", n, err)
	}
	if strings.Contains(buf.String(), "fetch failed") {
		t.Fatalf("unexpected failure log: %s", buf.String())
	}
}

func TestRunECBTickUnsupportedAndFailure(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "TWD", "XYZ", "DKK")
	stub := newECBStub(t)
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	// A transport that fails DKK with 503 and passes the rest through.
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "D.DKK.") {
			return &http.Response{StatusCode: 503, Body: http.NoBody, Header: http.Header{}}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	n, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, client, stub.srv.URL, now, logger)
	if err != nil {
		t.Fatalf("tick must not fail: %v", err)
	}
	if n != 3 { // USD 2 + GBP 1; DKK fails, the rest answer 404
		t.Fatalf("inserted %d", n)
	}
	out := buf.String()
	for _, want := range []string{
		"level=DEBUG msg=\"fx_ecb_daily skipping unpublished currency\" currency=TWD",
		"level=DEBUG msg=\"fx_ecb_daily skipping unpublished currency\" currency=XYZ",
		"level=WARN msg=\"fx_ecb_daily fetch failed\" currency=DKK",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fetch failed\" currency=TWD") || strings.Contains(out, "fetch failed\" currency=XYZ") {
		t.Errorf("unsupported logged as failure:\n%s", out)
	}
}

func TestRunECBTickWarnsWhenKnownCurrencyStops(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "NOK")
	if _, err := app.Deps.DB.Exec(context.Background(),
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-11-20','EUR','NOK',11.7)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t) // answers 200 with no rows for NOK
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN msg=\"fx_ecb_daily no new fixings\" currency=NOK") {
		t.Errorf("missing warn in:\n%s", out)
	}
	if strings.Contains(out, "unsupported currency\" currency=NOK") {
		t.Errorf("known currency logged as unsupported:\n%s", out)
	}
}

func TestRunECBTickWarnsWhenKnownCurrencyGets404(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "DKK", "NOK")
	if _, err := app.Deps.DB.Exec(context.Background(),
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-11-20','EUR','DKK',7.46)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	// ECB answers 404 for both DKK (held) and NOK (never fetched).
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "D.DKK.") || strings.Contains(r.URL.Path, "D.NOK.") {
			return &http.Response{StatusCode: 404, Body: http.NoBody, Header: http.Header{}}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, client, stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	var warnDKK, infoNOK, infoDKK int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		switch {
		case rec["level"] == "WARN" && rec["msg"] == "fx_ecb_daily no new fixings" && rec["currency"] == "DKK":
			warnDKK++
			if st, ok := rec["status"].(float64); !ok || st != 404 {
				t.Errorf("DKK warn status = %v, want 404", rec["status"])
			}
			if l, ok := rec["latest"].(string); !ok || l == "" {
				t.Errorf("DKK warn latest = %v, want non-empty", rec["latest"])
			}
		case rec["level"] == "INFO" && rec["msg"] == "fx_ecb_daily unsupported currency" && rec["currency"] == "NOK":
			infoNOK++
		case rec["level"] == "INFO" && rec["msg"] == "fx_ecb_daily unsupported currency" && rec["currency"] == "DKK":
			infoDKK++
		}
	}
	if warnDKK != 1 || infoNOK != 1 || infoDKK != 0 {
		t.Errorf("warnDKK=%d infoNOK=%d infoDKK=%d in:\n%s", warnDKK, infoNOK, infoDKK, buf.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCurrenciesInUseIncludesStocks(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app)
	ctx := context.Background()
	uid := app.CreateUser("fx-stock@example.com")
	var listID uuid.UUID
	if err := app.Deps.DB.QueryRow(ctx, `SELECT id FROM portfolio_lists WHERE name = 'fx' LIMIT 1`).Scan(&listID); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO stocks (id, user_id, portfolio_list_id, symbol, shares, buy_price, buy_date, currency, created_at)
		 VALUES ($1,$2,$3,'NESN',1,1,'2026-01-02','CHF',now())`, uuid.New(), uid, listID); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stub.quotes(), ","); !strings.Contains(got, "CHF") {
		t.Fatalf("CHF not requested: %s", got)
	}
}

func TestCurrenciesInUseIncludesBudgetCurrency(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app)
	ctx := context.Background()
	uid := app.CreateUser("fx-budget@example.com")
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO budget_snapshots (id, user_id, month_start, net_salary, target_shares, currency_code)
		 VALUES ($1,$2,'2026-09-01',3000,'{}','SEK')`, uuid.New(), uid); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stub.quotes(), ","); !strings.Contains(got, "SEK") {
		t.Fatalf("SEK not requested: %s", got)
	}
}

func TestTickExtendsWindowForNewCurrency(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	seed(t, app, "DKK") // list base USD + a DKK quote
	var uid, lid uuid.UUID
	if err := app.Deps.DB.QueryRow(ctx, `SELECT user_id, id FROM portfolio_lists LIMIT 1`).Scan(&uid, &lid); err != nil {
		t.Fatal(err)
	}
	// Oldest snapshot day: Saturday 2026-07-04.
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis, cash_balance, position_count, source, priced_symbols, missing_symbols, created_at)
		 VALUES ($1,$2,$3,'2026-07-04','USD',0,0,0,0,'t',0,0,now())`, uuid.New(), uid, lid); err != nil {
		t.Fatal(err)
	}
	// USD already has a row on or before the oldest snapshot day.
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-07-03','EUR','USD',1.17)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newRangeECBStub(t, map[string][]string{
		"USD": {"2026-11-24"},
		"DKK": {"2026-06-29", "2026-06-30", "2026-07-01", "2026-07-02", "2026-07-03", "2026-11-24"},
	})
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if q := stub.last["DKK"]; !strings.Contains(q, "startPeriod=2026-06-27") {
		t.Fatalf("DKK window %q, want startPeriod=2026-06-27", q)
	}
	if q := stub.last["USD"]; !strings.Contains(q, "startPeriod=2026-07-04") {
		t.Fatalf("USD window %q, want startPeriod=2026-07-04", q)
	}
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if q := stub.last["DKK"]; !strings.Contains(q, "startPeriod=2026-11-15") {
		t.Fatalf("second tick DKK window %q, want startPeriod=2026-11-15", q)
	}
}

// allECB is every currency the tick must request: fx.Supported minus EUR.
var allECB = []string{
	"AUD", "BRL", "CAD", "CHF", "CNY", "CZK", "DKK", "GBP", "HKD", "HUF", "IDR", "ILS", "INR", "ISK",
	"JPY", "KRW", "MXN", "MYR", "NOK", "NZD", "PHP", "PLN", "RON", "SEK", "SGD", "THB", "TRY", "USD", "ZAR",
}

func (s *ecbStub) countFor(quote string) int {
	n := 0
	for _, q := range s.quotes() {
		if q == quote {
			n++
		}
	}
	return n
}

func TestTickFetchesEverySupportedCurrency(t *testing.T) {
	app := testutil.NewApp(t, nil) // nothing in use
	stub := newECBStub(t)
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(stub.quotes(), ","), strings.Join(allECB, ","); got != want {
		t.Fatalf("requested %s, want %s", got, want)
	}
}

func TestTickFillsGapSinceLastStoredRate(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-09-01','EUR','CHF',0.93)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if q := stub.last["CHF"]; !strings.Contains(q, "startPeriod=2026-09-02") {
		t.Fatalf("CHF window %q, want startPeriod=2026-09-02", q)
	}
	if q := stub.last["USD"]; !strings.Contains(q, "startPeriod=2026-11-15") {
		t.Fatalf("USD window %q, want startPeriod=2026-11-15", q)
	}
}

func TestTickRecentRateKeepsLookbackWindow(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-11-24','EUR','CHF',0.93)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if q := stub.last["CHF"]; !strings.Contains(q, "startPeriod=2026-11-15") {
		t.Fatalf("CHF window %q, want startPeriod=2026-11-15", q)
	}
}

func TestTickSkipsUnpublishedCodes(t *testing.T) {
	app := testutil.NewApp(t, nil)
	seed(t, app, "TWD", "GBX", "GBp")
	stub := newECBStub(t)
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(context.Background(), app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	for _, q := range stub.quotes() {
		if q == "TWD" || q == "GBX" || q == "GBp" || q == "EUR" {
			t.Fatalf("requested %s", q)
		}
	}
	out := buf.String()
	if !strings.Contains(out, "level=DEBUG msg=\"fx_ecb_daily skipping unpublished currency\" currency=TWD") {
		t.Errorf("missing debug log for TWD in:\n%s", out)
	}
	if strings.Contains(out, "currency=GBX") || strings.Contains(out, "currency=GBp") {
		t.Errorf("GBX/GBp must count as GBP and never be logged:\n%s", out)
	}
}

func TestCurrenciesInUseIncludesAccountBase(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	uid := app.CreateUser("fx-acct@example.com")
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO accounts (id, user_id, external_id, broker, base_currency, created_at) VALUES ($1,$2,'x','ibkr','TWD',now())`,
		uuid.New(), uid); err != nil {
		t.Fatal(err)
	}
	stub := newECBStub(t)
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "skipping unpublished currency\" currency=TWD") {
		t.Fatalf("account base currency not seen in use:\n%s", buf.String())
	}
}

func TestTickNewCurrencyStillBackfillsToOldestSnapshot(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	seed(t, app)
	var uid, lid uuid.UUID
	if err := app.Deps.DB.QueryRow(ctx, `SELECT user_id, id FROM portfolio_lists LIMIT 1`).Scan(&uid, &lid); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis, cash_balance, position_count, source, priced_symbols, missing_symbols, created_at)
		 VALUES ($1,$2,$3,'2026-07-04','USD',0,0,0,0,'t',0,0,now())`, uuid.New(), uid, lid); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO fx_daily_rates (id, date, base, quote, rate) VALUES ($1,'2026-07-03','EUR','USD',1.17)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stub := newRangeECBStub(t, map[string][]string{"USD": {"2026-11-24"}})
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger); err != nil {
		t.Fatal(err)
	}
	if q := stub.last["CHF"]; !strings.Contains(q, "startPeriod=2026-06-27") {
		t.Fatalf("CHF window %q, want startPeriod=2026-06-27", q)
	}
	if q := stub.last["USD"]; !strings.Contains(q, "startPeriod=2026-07-04") {
		t.Fatalf("USD window %q, want startPeriod=2026-07-04", q)
	}
}

// A supported code whose series comes back empty stays unknown and is asked
// for again, once, from D-7 on every tick.
func TestTickEmptySeriesIsRetriedOncePerTick(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	seed(t, app)
	var uid, lid uuid.UUID
	if err := app.Deps.DB.QueryRow(ctx, `SELECT user_id, id FROM portfolio_lists LIMIT 1`).Scan(&uid, &lid); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Deps.DB.Exec(ctx,
		`INSERT INTO portfolio_value_snapshots (id, user_id, portfolio_list_id, captured_on, currency, market_value, cost_basis, cash_balance, position_count, source, priced_symbols, missing_symbols, created_at)
		 VALUES ($1,$2,$3,'2026-07-04','USD',0,0,0,0,'t',0,0,now())`, uuid.New(), uid, lid); err != nil {
		t.Fatal(err)
	}
	stub := newRangeECBStub(t, map[string][]string{}) // every series empty
	logger, _ := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for tick := 1; tick <= 2; tick++ {
		n, err := fxrates.RunECBTick(ctx, app.Deps.DB, stub.srv.Client(), stub.srv.URL, now, logger)
		if err != nil || n != 0 {
			t.Fatalf("tick %d: inserted %d err %v", tick, n, err)
		}
		if got := stub.countFor("CHF"); got != tick {
			t.Fatalf("after tick %d CHF requested %d times, want %d", tick, got, tick)
		}
		if q := stub.last["CHF"]; !strings.Contains(q, "startPeriod=2026-06-27") {
			t.Fatalf("tick %d CHF window %q, want startPeriod=2026-06-27", tick, q)
		}
	}
}

func TestTickOneFailingCodeDoesNotBlockTheRest(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	stub := newRangeECBStub(t, map[string][]string{
		"AUD": {"2026-11-24"}, "JPY": {"2026-11-24"}, "ZAR": {"2026-11-24"}, "USD": {"2026-11-24"},
	})
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "D.JPY.") {
			return &http.Response{StatusCode: 500, Body: http.NoBody, Header: http.Header{}}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	logger, buf := logs()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	n, err := fxrates.RunECBTick(ctx, app.Deps.DB, client, stub.srv.URL, now, logger)
	if err != nil {
		t.Fatalf("tick must not fail: %v", err)
	}
	if n != 3 {
		t.Fatalf("inserted %d, want 3", n)
	}
	rows, err := app.Deps.DB.Query(ctx, `SELECT quote FROM fx_daily_rates ORDER BY quote`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			t.Fatal(err)
		}
		got = append(got, q)
	}
	if strings.Join(got, ",") != "AUD,USD,ZAR" {
		t.Fatalf("stored %v, want AUD,USD,ZAR", got)
	}
	if !strings.Contains(buf.String(), "fx_ecb_daily fetch failed\" currency=JPY") {
		t.Fatalf("missing JPY failure log:\n%s", buf.String())
	}
	if got := len(stub.quotes()); got != len(allECB)-1 { // JPY never reached the stub
		t.Fatalf("stub saw %d requests, want %d", got, len(allECB)-1)
	}
}
