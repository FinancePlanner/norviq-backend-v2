package market_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/marketdatadb"
	"norviq-api/internal/testutil"
)

// historyStub stands in for Finnhub (which never has candles, like our plan),
// FMP and Yahoo. A symbol without an entry is a 402 from FMP and a 404 from
// Yahoo.
type historyStub struct {
	fmp, yahoo             map[string]map[string]float64 // symbol to date to close
	fmpStatus, yahooStatus map[string]int                // symbol to a failing status
	yahooZone              string                        // exchange time zone
	yahooOpen              time.Duration                 // session open after local midnight
	yahooCurrency          string                        // "" is USD, "none" sends none

	mu    sync.Mutex
	calls []historyCall
}

type historyCall struct {
	provider, symbol string
	from             time.Time
}

func (h *historyStub) record(c historyCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, c)
}

// to lists the recorded calls of provider, for symbol ("" for all).
func (h *historyStub) to(provider, symbol string) []historyCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []historyCall
	for _, c := range h.calls {
		if c.provider == provider && (symbol == "" || c.symbol == symbol) {
			out = append(out, c)
		}
	}
	return out
}

func (h *historyStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/stock/candle":
		h.record(historyCall{provider: "finnhub", symbol: q.Get("symbol")})
		_, _ = w.Write([]byte(`{"s":"no_data"}`))
	case r.URL.Path == "/stock/profile2":
		_, _ = w.Write([]byte(`{"currency":"USD"}`))
	case r.URL.Path == "/stable/historical-price-eod/light":
		h.serveFMP(w, q.Get("symbol"), q.Get("from"))
	case strings.HasPrefix(r.URL.Path, "/chart/"):
		h.serveYahoo(w, strings.TrimPrefix(r.URL.Path, "/chart/"), q.Get("period1"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (h *historyStub) serveFMP(w http.ResponseWriter, symbol, rawFrom string) {
	from, _ := time.Parse("2006-01-02", rawFrom)
	h.record(historyCall{"fmp", symbol, from})
	closes, known := h.fmp[symbol]
	if status := h.fmpStatus[symbol]; status != 0 {
		w.WriteHeader(status)
		return
	}
	if !known {
		w.WriteHeader(http.StatusPaymentRequired)
		return
	}
	rows := []map[string]any{}
	for _, d := range sortedDates(closes) {
		if d >= rawFrom {
			rows = append(rows, map[string]any{"symbol": symbol, "date": d, "price": closes[d]})
		}
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (h *historyStub) serveYahoo(w http.ResponseWriter, symbol, period1 string) {
	sec, _ := strconv.ParseInt(period1, 10, 64)
	from := time.Unix(sec, 0).UTC()
	h.record(historyCall{"yahoo", symbol, from})
	closes, known := h.yahoo[symbol]
	if status := h.yahooStatus[symbol]; status != 0 {
		w.WriteHeader(status)
		return
	}
	if !known {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	zone, open := "America/New_York", 9*time.Hour+30*time.Minute
	if h.yahooZone != "" {
		zone, open = h.yahooZone, h.yahooOpen
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	timestamps, values := []int64{}, []float64{}
	for _, d := range sortedDates(closes) {
		midnight, _ := time.ParseInLocation("2006-01-02", d, loc)
		if at := midnight.Add(open); !at.Before(from) {
			timestamps = append(timestamps, at.Unix())
			values = append(values, closes[d])
		}
	}
	meta := map[string]any{"symbol": symbol, "exchangeTimezoneName": zone, "dataGranularity": "1d"}
	switch h.yahooCurrency {
	case "":
		meta["currency"] = "USD"
	case "none":
	default:
		meta["currency"] = h.yahooCurrency
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"chart": map[string]any{"result": []any{map[string]any{
		"meta": meta, "timestamp": timestamps,
		"indicators": map[string]any{"quote": []any{map[string]any{"close": values}}},
	}}}})
}

func sortedDates(closes map[string]float64) []string {
	out := make([]string, 0, len(closes))
	for d := range closes {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// sourcesApp builds an app whose three providers are stub, with Cadence on.
func sourcesApp(t *testing.T, stub *historyStub, source market.HistorySource) (*testutil.App, *marketdata.Service) {
	t.Helper()
	t.Setenv("CADENCE_ENABLED", "true")
	t.Setenv("CADENCE_HISTORY_SOURCE", string(source))
	t.Setenv("CADENCE_YAHOO_PAUSE_MS", "0")
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	app := testutil.NewApp(t, nil)
	svc := marketdata.NewFromSettings(
		marketdata.Settings{
			MarketProvider: "finnhub", FinnhubAPIKey: "test", FinnhubBaseURL: srv.URL,
			FMPAPIKey: "test", FMPBaseURL: srv.URL, YahooBaseURL: srv.URL + "/chart/",
		},
		marketdatadb.New(app.Deps.DB), nil, &http.Client{Timeout: 5 * time.Second}, slog.New(slog.DiscardHandler))
	svc.Cache = cache.NewMemory()
	// No FMP cache: its own 60 s cooldown would hide whether the sweep itself
	// stops calling a provider that is rate limited.
	svc.FMP.Cache = nil
	return app, svc
}

// seedHistory stores bars of symbol from provider and anchors the newest.
func seedHistory(t *testing.T, app *testutil.App, svc *marketdata.Service, symbol, provider string, closes map[string]float64, anchored bool) {
	t.Helper()
	ctx := context.Background()
	dates := sortedDates(closes)
	bars := make([]marketdata.PriceBarResponse, 0, len(dates))
	for _, d := range dates {
		c := closes[d]
		bars = append(bars, marketdata.PriceBarResponse{Date: d, Open: c, High: c, Low: c, Close: c})
	}
	if err := svc.UpsertMarketPriceBars(ctx, symbol, "USD", provider, true, bars); err != nil {
		t.Fatal(err)
	}
	if !anchored {
		return
	}
	last := dates[len(dates)-1]
	day, _ := time.Parse("2006-01-02", last)
	if err := marketdatadb.New(app.Deps.DB).UpsertMarketHistoryAnchor(ctx,
		marketdatadb.UpsertMarketHistoryAnchorParams{InstrumentKey: symbol, AnchorDate: day, AnchorClose: closes[last]}); err != nil {
		t.Fatal(err)
	}
}

// requireHistory checks the stored closes, that every bar comes from provider,
// and the anchor (wantAnchor "" means none).
func requireHistory(t *testing.T, app *testutil.App, symbol, provider string, want map[string]float64, wantAnchor string) {
	t.Helper()
	got := storedCloses(t, app, symbol)
	if len(got) != len(want) {
		t.Errorf("%s has bars %v, want %v", symbol, got, want)
	}
	for d, c := range want {
		if got[d] != c {
			t.Errorf("%s close on %s is %v, want %v", symbol, d, got[d], c)
		}
	}
	var others int
	if err := app.Deps.DB.QueryRow(context.Background(),
		`SELECT count(*) FROM market_price_bars WHERE instrument_key = $1 AND provider <> $2`, symbol, provider).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others != 0 {
		t.Errorf("%s has %d bars that are not from %s", symbol, others, provider)
	}
	date, c, ok := getAnchor(t, app, symbol)
	if ok != (wantAnchor != "") || date != wantAnchor || (ok && c != want[wantAnchor]) {
		t.Errorf("%s anchor %q %v, want %q %v", symbol, date, c, wantAnchor, want[wantAnchor])
	}
}

func TestSweepFallsBackToYahooOn402(t *testing.T) {
	dates := weekdays(10)
	want := seriesAt(dates, 40)
	stub := &historyStub{yahoo: map[string]map[string]float64{"HIMS": want}}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "HIMS")

	market.Sweep(context.Background(), app.Deps, svc)

	requireHistory(t, app, "HIMS", "yahoo", want, dates[9])
	if n := len(stub.to("fmp", "HIMS")); n != 1 {
		t.Errorf("%d FMP requests, want FMP tried once first", n)
	}
	calls := stub.to("yahoo", "HIMS")
	if len(calls) != 1 {
		t.Fatalf("Yahoo calls %v, want one", calls)
	}
	requireThirtyYearsBack(t, calls[0].from)
	if got := priceHistoryCount(t, app); got != 0 {
		t.Errorf("%d price_history rows: Yahoo bars must not reach the user-facing charts", got)
	}
}

func priceHistoryCount(t *testing.T, app *testutil.App) int {
	t.Helper()
	var n int
	if err := app.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM price_history`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSweepFallsBackToYahooWhenFMPEmpty(t *testing.T) {
	stub := &historyStub{fmp: map[string]map[string]float64{"APP.O": {}}}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "APP.O")

	market.Sweep(context.Background(), app.Deps, svc)

	calls := stub.to("yahoo", "APP.O")
	if len(calls) != 1 {
		t.Fatalf("Yahoo calls %v, want one", calls)
	}
	requireThirtyYearsBack(t, calls[0].from)
	requireHistory(t, app, "APP.O", "yahoo", nil, "")
}

func TestSweepKeepsFMPSymbolOn429(t *testing.T) {
	dates := weekdays(10)
	old := seriesAt(dates, 200)
	stub := &historyStub{
		fmpStatus: map[string]int{"AAPL": http.StatusTooManyRequests},
		yahoo:     map[string]map[string]float64{"AAPL": seriesAt(dates, 300)},
	}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "AAPL")
	seedHistory(t, app, svc, "AAPL", "fmp", old, true)

	market.Sweep(context.Background(), app.Deps, svc)

	if calls := stub.to("yahoo", "AAPL"); len(calls) != 0 {
		t.Errorf("Yahoo calls %v, want none: one symbol, one source", calls)
	}
	requireHistory(t, app, "AAPL", "fmp", old, dates[9])
}

func TestSweepStopsFMPButNotYahooAfter429(t *testing.T) {
	dates := weekdays(10)
	fresh := seriesAt(dates, 40)
	stored := seriesAt(dates, 40)
	delete(stored, dates[9])
	stub := &historyStub{
		fmpStatus: map[string]int{"AAPL": http.StatusTooManyRequests, "AMD": http.StatusTooManyRequests},
		yahoo:     map[string]map[string]float64{"HIMS": fresh, "ZETA": fresh},
	}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	for _, s := range []string{"AAPL", "AMD", "HIMS", "ZETA"} {
		addWatchlistSymbol(t, app, s)
	}
	seedHistory(t, app, svc, "AAPL", "fmp", seriesAt(dates, 200), true)
	seedHistory(t, app, svc, "AMD", "fmp", seriesAt(dates, 100), true)
	seedHistory(t, app, svc, "HIMS", "yahoo", stored, true)

	market.Sweep(context.Background(), app.Deps, svc)

	if calls := stub.to("fmp", ""); len(calls) != 1 {
		t.Errorf("FMP calls %v, want only the one that was refused", calls)
	}
	requireHistory(t, app, "HIMS", "yahoo", fresh, dates[9])
	// ZETA has no history yet, so it goes straight to the fallback.
	requireHistory(t, app, "ZETA", "yahoo", fresh, dates[9])
}

func TestSweepStopsYahooAfter429(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusForbidden, 999} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			dates := weekdays(10)
			want := seriesAt(dates, 40)
			stub := &historyStub{
				yahoo:       map[string]map[string]float64{"AAA": want, "CCC": want},
				yahooStatus: map[string]int{"BBB": status},
			}
			app, svc := sourcesApp(t, stub, market.SourceYahoo)
			for _, s := range []string{"AAA", "BBB", "CCC"} {
				addWatchlistSymbol(t, app, s)
			}
			old := seriesAt(dates, 40)
			delete(old, dates[9])
			for _, s := range []string{"AAA", "BBB", "CCC"} {
				seedHistory(t, app, svc, s, "yahoo", old, true)
			}

			market.Sweep(context.Background(), app.Deps, svc)

			if calls := stub.to("yahoo", ""); len(calls) != 2 {
				t.Errorf("Yahoo calls %v, want none after the refusal", calls)
			}
			requireHistory(t, app, "AAA", "yahoo", want, dates[9])
			requireHistory(t, app, "BBB", "yahoo", old, dates[8])
			requireHistory(t, app, "CCC", "yahoo", old, dates[8])
		})
	}
}

func TestSweepYahooSourceNeverCallsOthers(t *testing.T) {
	want := seriesAt(weekdays(10), 40)
	stub := &historyStub{yahoo: map[string]map[string]float64{"AAPL": want, "BRK-B": want}}
	app, svc := sourcesApp(t, stub, market.SourceYahoo)
	addWatchlistSymbol(t, app, "AAPL")

	market.Sweep(context.Background(), app.Deps, svc)

	if n := len(stub.to("finnhub", "")) + len(stub.to("fmp", "")); n != 0 {
		t.Errorf("%d Finnhub and FMP requests, want none", n)
	}
	if n := len(stub.to("yahoo", "")); n != 150 {
		t.Errorf("%d Yahoo requests, want one per large cap", n)
	}
	// A large cap nobody holds, stored under the app's spelling.
	requireHistory(t, app, "BRK.B", "yahoo", want, weekdays(1)[0])
}

func TestSweepRebuildDropsOtherProvider(t *testing.T) {
	dates := weekdays(10)
	want := seriesAt(dates, 500)
	delete(want, dates[4])
	stub := &historyStub{yahoo: map[string]map[string]float64{"SPY": want}}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "SPY")
	seedHistory(t, app, svc, "SPY", "fmp", seriesAt(dates, 490), false)
	// As if a request had stored this bar while the rebuild was running.
	if _, err := app.Deps.DB.Exec(context.Background(),
		`UPDATE market_price_bars SET updated_at = now() + interval '1 hour' WHERE instrument_key = 'SPY' AND date = $1::date`, dates[4]); err != nil {
		t.Fatal(err)
	}

	market.Sweep(context.Background(), app.Deps, svc)

	requireHistory(t, app, "SPY", "yahoo", want, dates[9])
}

func TestSweepFailedRebuildKeepsHistory(t *testing.T) {
	dates := weekdays(10)
	old := seriesAt(dates, 200)
	stub := &historyStub{yahooStatus: map[string]int{"AAPL": http.StatusInternalServerError}}
	app, svc := sourcesApp(t, stub, market.SourceYahoo)
	addWatchlistSymbol(t, app, "AAPL")
	seedHistory(t, app, svc, "AAPL", "fmp", old, true)

	market.Sweep(context.Background(), app.Deps, svc)

	requireHistory(t, app, "AAPL", "fmp", old, dates[9])
}

func TestSweepYahooRebuildThatCannotBeStoredKeepsHistory(t *testing.T) {
	dates := weekdays(10)
	old := seriesAt(dates, 200)
	stub := &historyStub{yahoo: map[string]map[string]float64{"AAPL": seriesAt(dates, 300)}}
	app, svc := sourcesApp(t, stub, market.SourceYahoo)
	addWatchlistSymbol(t, app, "AAPL")
	seedHistory(t, app, svc, "AAPL", "fmp", old, true)
	failingBarsStore(t, app, "AAPL")

	market.Sweep(context.Background(), app.Deps, svc)

	requireHistory(t, app, "AAPL", "fmp", old, dates[9])
}

// A split halves every close. Yahoo also leaves out one day it had before:
// that bar keeps its old close unless the rebuild removes it, and reads as a
// spike.
func TestSweepYahooSplitRebackfills(t *testing.T) {
	dates := weekdays(10)
	want := seriesAt(dates, 50)
	delete(want, dates[4])
	stub := &historyStub{yahoo: map[string]map[string]float64{"HIMS": want}}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "HIMS")
	seedHistory(t, app, svc, "HIMS", "yahoo", seriesAt(dates, 100), true)

	market.Sweep(context.Background(), app.Deps, svc)

	calls := stub.to("yahoo", "HIMS")
	if len(calls) != 2 {
		t.Fatalf("Yahoo calls %v, want the check and the full rebuild", calls)
	}
	requireThirtyYearsBack(t, calls[1].from)
	requireHistory(t, app, "HIMS", "yahoo", want, dates[9])
}

// In summer Sydney opens at 23:00 UTC of the day before, so a request starting
// at midnight UTC of the anchor date misses the anchor bar.
func TestSweepYahooAppendsAheadOfUTC(t *testing.T) {
	dates := []string{"2024-01-08", "2024-01-09", "2024-01-10", "2024-01-11", "2024-01-12"}
	fresh := seriesAt(dates, 40)
	stored := seriesAt(dates, 40)
	delete(stored, dates[4])
	stub := &historyStub{
		yahoo:     map[string]map[string]float64{"BHP.AX": fresh},
		yahooZone: "Australia/Sydney", yahooOpen: 10 * time.Hour,
	}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "BHP.AX")
	seedHistory(t, app, svc, "BHP.AX", "yahoo", stored, true)

	market.Sweep(context.Background(), app.Deps, svc)

	calls := stub.to("yahoo", "BHP.AX")
	if len(calls) != 1 || calls[0].from.Format("2006-01-02") != "2024-01-10" {
		t.Errorf("Yahoo calls %v, want one from the day before the anchor", calls)
	}
	requireHistory(t, app, "BHP.AX", "yahoo", fresh, dates[4])
}

func TestSweepYahooWithoutCurrencyStoresDefault(t *testing.T) {
	want := seriesAt(weekdays(3), 40)
	stub := &historyStub{yahoo: map[string]map[string]float64{"HIMS": want}, yahooCurrency: "none"}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "HIMS")

	market.Sweep(context.Background(), app.Deps, svc)

	got := barCurrencies(t, app, "HIMS")
	if len(got) != 3 || got[weekdays(1)[0]] != "USD" {
		t.Errorf("bar currencies %v, want three USD", got)
	}
}

func TestSweepAnchoredSymbolsFirst(t *testing.T) {
	dates := weekdays(10)
	stub := &historyStub{fmp: map[string]map[string]float64{"AAPL": seriesAt(dates, 200), "ZETA": seriesAt(dates, 20)}}
	app, svc := sourcesApp(t, stub, market.SourceFMP)
	addWatchlistSymbol(t, app, "AAPL")
	addWatchlistSymbol(t, app, "ZETA")
	seedHistory(t, app, svc, "ZETA", "fmp", seriesAt(dates, 20), true)

	market.Sweep(context.Background(), app.Deps, svc)

	calls := stub.to("fmp", "")
	if len(calls) != 2 || calls[0].symbol != "ZETA" || calls[1].symbol != "AAPL" {
		t.Errorf("FMP calls %v, want ZETA then AAPL", calls)
	}
}

func TestSweepYahooOffSkipsYahooSymbols(t *testing.T) {
	dates := weekdays(10)
	old := seriesAt(dates, 40)
	stub := &historyStub{fmp: map[string]map[string]float64{"HIMS": seriesAt(dates, 80)}}
	app, svc := sourcesApp(t, stub, market.SourceFMP)
	addWatchlistSymbol(t, app, "HIMS")
	seedHistory(t, app, svc, "HIMS", "yahoo", old, true)

	market.Sweep(context.Background(), app.Deps, svc)

	if n := len(stub.calls); n != 0 {
		t.Errorf("calls %v, want none", stub.calls)
	}
	requireHistory(t, app, "HIMS", "yahoo", old, dates[9])
}

// The end-of-sweep log is how production explains a missing history.
func TestSweepLogsWhyASymbolWasSkipped(t *testing.T) {
	stub := &historyStub{
		fmp:       map[string]map[string]float64{"A1I": {}, "KO": seriesAt(weekdays(3), 70)},
		fmpStatus: map[string]int{"ZZZ": http.StatusTooManyRequests},
	}
	app, svc := sourcesApp(t, stub, market.SourceFMP)
	for _, s := range []string{"A1I", "HIMS", "KO", "ZZZ"} {
		addWatchlistSymbol(t, app, s)
	}
	var buf strings.Builder
	app.Deps.Logger = slog.New(slog.NewTextHandler(&buf, nil))

	market.Sweep(context.Background(), app.Deps, svc)

	logs := buf.String()
	for _, want := range []string{
		"symbol=A1I source=fmp reason=no_data",
		"symbol=HIMS source=fmp reason=not_covered",
		"symbol=ZZZ source=fmp reason=rate_limited",
		"level=WARN msg=\"scenario_history_ingestion sweep done\" source=fmp updated=1 no_data=1 not_covered=1 rate_limited=1",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
}

func TestSweepPauseEndsWithTheContext(t *testing.T) {
	want := seriesAt(weekdays(3), 40)
	stub := &historyStub{yahoo: map[string]map[string]float64{"AAA": want, "BBB": want}}
	app, svc := sourcesApp(t, stub, market.SourceYahoo)
	t.Setenv("CADENCE_YAHOO_PAUSE_MS", "3600000")
	addWatchlistSymbol(t, app, "AAA")
	addWatchlistSymbol(t, app, "BBB")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		market.Sweep(ctx, app.Deps, svc)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("sweep still waiting after its context ended")
	}
	if calls := stub.to("yahoo", ""); len(calls) != 1 {
		t.Errorf("Yahoo calls %v, want one before the pause", calls)
	}
}

func TestSweepStoresPenceAsPounds(t *testing.T) {
	dates := weekdays(3)
	stub := &historyStub{yahoo: map[string]map[string]float64{"VOD.L": seriesAt(dates, 250)}, yahooCurrency: "GBp"}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "VOD.L")

	market.Sweep(context.Background(), app.Deps, svc)

	pound := 0.01 // a variable, so the products round as they do in the client
	requireHistory(t, app, "VOD.L", "yahoo", map[string]float64{dates[0]: 250 * pound, dates[1]: 251 * pound, dates[2]: 252 * pound}, dates[2])
	if got := barCurrencies(t, app, "VOD.L"); got[dates[0]] != "GBP" {
		t.Errorf("bar currencies %v, want GBP", got)
	}
}

// A US listing is in USD even when Yahoo names no currency, so that label
// replaces a wrong one stored earlier. A currency Yahoo does name wins.
func TestSweepYahooCurrencyOverStoredLabel(t *testing.T) {
	dates := weekdays(3)
	for name, tc := range map[string]struct{ yahoo, want string }{
		"none named": {"none", "USD"},
		"named":      {"CAD", "CAD"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &historyStub{yahoo: map[string]map[string]float64{"HIMS": seriesAt(dates, 40)}, yahooCurrency: tc.yahoo}
			app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
			addWatchlistSymbol(t, app, "HIMS")
			if err := svc.UpsertMarketPriceBars(context.Background(), "HIMS", "TWD", "yahoo", true,
				[]marketdata.PriceBarResponse{{Date: dates[0], Open: 40, High: 40, Low: 40, Close: 40}}); err != nil {
				t.Fatal(err)
			}

			market.Sweep(context.Background(), app.Deps, svc)

			got := barCurrencies(t, app, "HIMS")
			if len(got) != 3 || got[dates[0]] != tc.want || got[dates[2]] != tc.want {
				t.Errorf("bar currencies %v, want three %s", got, tc.want)
			}
		})
	}
}

// Without a currency nobody can tell 250 pence from 250 pounds.
func TestSweepRefusesForeignListingWithoutCurrency(t *testing.T) {
	dates := weekdays(3)
	old := map[string]float64{dates[0]: 2.5, dates[1]: 2.51, dates[2]: 2.52}
	stub := &historyStub{
		yahoo:         map[string]map[string]float64{"VOD.L": seriesAt(dates, 250), "BP.L": seriesAt(dates, 400)},
		yahooCurrency: "none",
	}
	app, svc := sourcesApp(t, stub, market.SourceFMPThenYahoo)
	addWatchlistSymbol(t, app, "VOD.L")
	addWatchlistSymbol(t, app, "BP.L")
	seedHistory(t, app, svc, "VOD.L", "yahoo", old, true)

	market.Sweep(context.Background(), app.Deps, svc)

	requireHistory(t, app, "VOD.L", "yahoo", old, dates[2])
	requireHistory(t, app, "BP.L", "yahoo", nil, "")
}

// A rebuild replaces everything, so a cut-off answer would lose the history
// for good: later sweeps only extend it.
func TestSweepRefusesTruncatedRebuild(t *testing.T) {
	dates := weekdays(10)
	old := seriesAt(dates, 100)
	for _, provider := range []string{"fmp", "yahoo"} {
		t.Run(provider, func(t *testing.T) {
			stub := &historyStub{yahoo: map[string]map[string]float64{"HIMS": seriesAt(dates[6:], 50)}}
			app, svc := sourcesApp(t, stub, market.SourceYahoo)
			addWatchlistSymbol(t, app, "HIMS")
			seedHistory(t, app, svc, "HIMS", provider, old, true)

			market.Sweep(context.Background(), app.Deps, svc)

			requireHistory(t, app, "HIMS", provider, old, dates[9])
		})
	}
}

// Opening a stock's chart stores the primary provider's candles. They must not
// land in a history that Yahoo built.
func TestHistoryRequestLeavesYahooHistoryAlone(t *testing.T) {
	dates := weekdays(5)
	old := seriesAt(dates, 40)
	app, svc := ingestApp(t, newCandleStub(t, seriesAt(dates, 90)))
	seedHistory(t, app, svc, "HIMS", "yahoo", old, true)
	seedHistory(t, app, svc, "AAPL", "fmp", old, true)

	for _, symbol := range []string{"HIMS", "AAPL"} {
		if _, err := svc.History(context.Background(), symbol, &dates[0], &dates[4]); err != nil {
			t.Fatal(err)
		}
	}

	requireHistory(t, app, "HIMS", "yahoo", old, dates[4])
	if got := storedCloses(t, app, "AAPL")[dates[0]]; got != 90 {
		t.Errorf("AAPL close %v, want 90: other histories are still refreshed", got)
	}
}
