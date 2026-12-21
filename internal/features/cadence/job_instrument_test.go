package cadence_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/testutil"
)

// instrumentStub answers a fixed type per symbol and counts the questions.
type instrumentStub struct {
	mu    sync.Mutex
	types map[string]string
	err   error
	asked []string
	at    []time.Time
}

func (s *instrumentStub) InstrumentType(_ context.Context, symbol string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, symbol)
	s.at = append(s.at, time.Now())
	return s.types[symbol], s.err
}

func TestUserTagNoLongerMakesAStockAnETF(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	seedStock(t, app, "AAPL", "etf") // one user's tag
	src := &fundamentalsStub{factor: 2}
	computeWith(t, app, cadence.ComputeOptions{
		Fundamentals: src,
		Instruments:  &instrumentStub{types: map[string]string{"AAPL": "EQUITY"}},
		Rules:        cadence.RulesFor(cadence.LensValuation),
	})
	if src.calls == 0 {
		t.Error("a user's ETF tag kept the valuation lens from asking for fundamentals")
	}
	if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "valuation" {
		t.Errorf("basis = %s, want valuation", r.Basis)
	}
}

func TestUserTagAloneIsIgnoredWithoutAProvider(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	seedStock(t, app, "AAPL", "etf")
	src := &fundamentalsStub{factor: 2}
	computeWith(t, app, cadence.ComputeOptions{Fundamentals: src, Rules: cadence.RulesFor(cadence.LensValuation)})
	if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "valuation" {
		t.Errorf("basis = %s, want valuation: an unknown type is not an ETF", r.Basis)
	}
}

func TestProviderFundTypesAreETFs(t *testing.T) {
	for _, typ := range []string{"ETF", "MUTUALFUND", "INDEX", "etf"} {
		app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
		seedHistory(t, app, barsStart, false)
		src := &fundamentalsStub{factor: 2}
		computeWith(t, app, cadence.ComputeOptions{
			Fundamentals: src,
			Instruments:  &instrumentStub{types: map[string]string{"AAPL": typ}},
			Rules:        cadence.RulesFor(cadence.LensValuation),
		})
		if src.calls != 0 {
			t.Errorf("%s: %d fundamentals calls", typ, src.calls)
		}
		if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "trend" {
			t.Errorf("%s: basis = %s, want trend", typ, r.Basis)
		}
	}
}

func TestInstrumentTypeFailureIsNotAnETF(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	seedHistory(t, app, barsStart, false)
	src := &fundamentalsStub{factor: 2}
	computeWith(t, app, cadence.ComputeOptions{
		Fundamentals: src,
		Instruments:  &instrumentStub{err: errors.New("yahoo down")},
		Rules:        cadence.RulesFor(cadence.LensValuation),
	})
	if r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth)); r.Basis != "valuation" {
		t.Errorf("basis = %s, want valuation", r.Basis)
	}
}

// seedInstrumentType stores a provider type checked at checked.
func seedInstrumentType(t *testing.T, app *testutil.App, symbol, typ string, checked time.Time) {
	t.Helper()
	if _, err := app.Deps.DB.Exec(context.Background(),
		`INSERT INTO cadence_instrument_types (symbol, instrument_type, checked_at) VALUES ($1, $2, $3)`, symbol, typ, checked); err != nil {
		t.Fatal(err)
	}
}

func TestSweepAsksYahooOnlyForMissingOrStaleTypes(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	// AAPL was checked yesterday as an ETF; MSFT 31 days ago as an equity.
	seedInstrumentType(t, app, "AAPL", "ETF", novNow.AddDate(0, 0, -1))
	seedInstrumentType(t, app, "MSFT", "EQUITY", novNow.AddDate(0, 0, -31))
	stub := &instrumentStub{types: map[string]string{"AAPL": "EQUITY", "MSFT": "ETF"}}
	svc.Instruments = stub

	cadence.Sweep(context.Background(), app.Deps, svc, novNow)

	if len(stub.asked) != 1 || stub.asked[0] != "MSFT" {
		t.Fatalf("asked Yahoo for %v, want only the stale MSFT", stub.asked)
	}
	var typ string
	var checked time.Time
	if err := app.Deps.DB.QueryRow(context.Background(),
		`SELECT instrument_type, checked_at FROM cadence_instrument_types WHERE symbol = 'MSFT'`).Scan(&typ, &checked); err != nil {
		t.Fatal(err)
	}
	if typ != "ETF" || !checked.Equal(novNow) {
		t.Errorf("MSFT stored %q at %s, want ETF at %s", typ, checked, novNow)
	}
	if r := newestBasis(t, app, "AAPL"); r.Basis != "trend" {
		t.Errorf("AAPL basis = %s: the stored ETF type must hold", r.Basis)
	}
}

func TestSweepStopsAskingYahooAfterARefusal(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	stub := &instrumentStub{err: errors.New("yahoochart: status 429")}
	svc.Instruments = stub
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	if len(stub.asked) != 1 {
		t.Errorf("asked Yahoo %d times after a refusal, want 1", len(stub.asked))
	}
	var n int
	if err := app.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM cadence_instrument_types`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d types stored after a refusal", n)
	}
}

func TestSweepRemembersAnUnknownTypeForAWeek(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	stub := &instrumentStub{types: map[string]string{}}
	svc.Instruments = stub
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	cadence.Sweep(context.Background(), app.Deps, svc, novNow.Add(6*time.Hour))
	if len(stub.asked) != 2 {
		t.Fatalf("asked %v, want each symbol once across two sweeps a few hours apart", stub.asked)
	}
	cadence.Sweep(context.Background(), app.Deps, svc, novNow.AddDate(0, 0, 8))
	if len(stub.asked) != 4 {
		t.Errorf("asked %d times, want both symbols again after a week", len(stub.asked))
	}
}

func TestSweepKeepsAStaleTypeWhenYahooRefusesOrForgets(t *testing.T) {
	for name, stub := range map[string]*instrumentStub{
		"refusal": {err: errors.New("yahoochart: status 429")},
		"empty":   {types: map[string]string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CADENCE_ZONE_LENS", "valuation")
			app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
				_ = json.NewEncoder(w).Encode(financials("AAPL", 2))
			})
			seedInstrumentType(t, app, "AAPL", "ETF", novNow.AddDate(0, 0, -40))
			svc.Instruments = stub
			cadence.Sweep(context.Background(), app.Deps, svc, novNow)
			if r := newestBasis(t, app, "AAPL"); r.Basis != "trend" {
				t.Errorf("AAPL basis = %s: the stale ETF type must still hold", r.Basis)
			}
			var typ string
			if err := app.Deps.DB.QueryRow(context.Background(),
				`SELECT instrument_type FROM cadence_instrument_types WHERE symbol = 'AAPL'`).Scan(&typ); err != nil {
				t.Fatal(err)
			}
			if typ != "ETF" {
				t.Errorf("stored type = %q, want ETF kept", typ)
			}
		})
	}
}

func TestSymbolWithoutBarsIsNotLookedUp(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	stub := &instrumentStub{types: map[string]string{"ZZZZ": "EQUITY"}}
	if err := cadence.ComputeSymbol(context.Background(), app.Deps, cadence.ComputeOptions{
		Instruments: stub, Rules: cadence.DefaultRules,
	}, "ZZZZ", novNow); err != nil {
		t.Fatal(err)
	}
	if len(stub.asked) != 0 {
		t.Errorf("asked Yahoo about %v, a symbol with no bars", stub.asked)
	}
}

func TestSweepLogCountsFundsAndUnknownTypes(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	var buf bytes.Buffer
	app.Deps.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	svc.Instruments = &instrumentStub{types: map[string]string{"AAPL": "ETF"}} // MSFT unknown
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	var line map[string]any
	for _, l := range bytes.Split(buf.Bytes(), []byte("\n")) {
		if bytes.Contains(l, []byte(`"cadence_zones swept"`)) {
			if err := json.Unmarshal(l, &line); err != nil {
				t.Fatal(err)
			}
		}
	}
	if line == nil {
		t.Fatalf("no swept line in %s", buf.String())
	}
	if line["funds"] != float64(1) || line["types_unknown"] != float64(1) {
		t.Errorf("funds = %v, types_unknown = %v; want 1 and 1", line["funds"], line["types_unknown"])
	}
}

func TestSweepTrustsAKnownTypeFor30Days(t *testing.T) {
	t.Setenv("CADENCE_ZONE_LENS", "valuation")
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	seedInstrumentType(t, app, "AAPL", "EQUITY", novNow.AddDate(0, 0, -10))
	seedInstrumentType(t, app, "MSFT", "ETF", novNow.AddDate(0, 0, -29))
	stub := &instrumentStub{}
	svc.Instruments = stub
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	if len(stub.asked) != 0 {
		t.Errorf("asked Yahoo for %v; known types younger than 30 days must hold", stub.asked)
	}
}

// A lookup that failed with no type on file may be hiding a fund: no growth
// call is spent on it and its guard stays unchecked.
func TestFailedTypeLookupSkipsTheGrowthLookup(t *testing.T) {
	refusal := errors.New("yahoochart: status 429")
	for name, tc := range map[string]struct {
		stub       *instrumentStub
		cached     bool
		storedType string
		storedAge  int // days; 0 stores nothing
		wantCalls  int32
		wantCheck  bool
	}{
		"direct error":                  {stub: &instrumentStub{err: refusal}},
		"refused, nothing stored":       {stub: &instrumentStub{err: refusal}, cached: true},
		"yahoo answers unknown":         {stub: &instrumentStub{types: map[string]string{}}, cached: true, wantCalls: 1, wantCheck: true},
		"refused, stale equity stored":  {stub: &instrumentStub{err: refusal}, cached: true, storedType: "EQUITY", storedAge: 40, wantCalls: 1, wantCheck: true},
		"refused, stale unknown stored": {stub: &instrumentStub{err: refusal}, cached: true, storedAge: 10, wantCalls: 1, wantCheck: true},
		"refused, stale ETF stored":     {stub: &instrumentStub{err: refusal}, cached: true, storedType: "ETF", storedAge: 40, wantCheck: true},
	} {
		t.Run(name, func(t *testing.T) {
			growth := newGrowthStub(t, 200, weakGrowth)
			app, svc := newEnv(t, growth)
			seedHistory(t, app, barsStart, true)
			if tc.storedAge > 0 {
				seedInstrumentType(t, app, "AAPL", tc.storedType, novNow.AddDate(0, 0, -tc.storedAge))
			}
			var src marketdata.InstrumentSource = tc.stub
			if tc.cached {
				src = cadence.NewCachedInstruments(app.Deps.DB, tc.stub, novNow)
			}
			computeWith(t, app, cadence.ComputeOptions{Growth: svc, Instruments: src, Rules: cadence.DefaultRules})
			if got := growth.calls.Load(); got != tc.wantCalls {
				t.Errorf("%d growth calls, want %d", got, tc.wantCalls)
			}
			r := newest(rowsFor(t, app, "AAPL", cadence.TimeframeMonth))
			if r.GuardChecked != tc.wantCheck {
				t.Errorf("guard_checked = %v, want %v", r.GuardChecked, tc.wantCheck)
			}
			if !tc.wantCheck && (r.GuardReason != nil || r.CappedZone != r.Zone) {
				t.Errorf("an unchecked guard capped the zone: %s -> %s (%s)", r.Zone, r.CappedZone, str(r.GuardReason))
			}
		})
	}
}

// After the first refusal the sweep asks Yahoo no more, and every later symbol
// with nothing stored is unverified too.
func TestRefusalLeavesLaterSymbolsUnverified(t *testing.T) {
	app, _ := newEnv(t, newGrowthStub(t, 200, "[]"))
	stub := &instrumentStub{err: errors.New("yahoochart: status 429")}
	src := cadence.NewCachedInstruments(app.Deps.DB, stub, novNow)
	seedInstrumentType(t, app, "KNOWN", "EQUITY", novNow.AddDate(0, 0, -40))
	for _, sym := range []string{"AAA", "BBB"} {
		if _, err := src.InstrumentType(context.Background(), sym); !errors.Is(err, cadence.ErrTypeUnverified) {
			t.Errorf("%s: err = %v, want unverified", sym, err)
		}
	}
	if typ, err := src.InstrumentType(context.Background(), "KNOWN"); err != nil || typ != "EQUITY" {
		t.Errorf("KNOWN = %q, %v; want the stale stored type and no error", typ, err)
	}
	if len(stub.asked) != 1 {
		t.Errorf("asked Yahoo %d times, want 1", len(stub.asked))
	}
}

func TestSweepLogCountsFailedTypes(t *testing.T) {
	app, svc, _ := sweepEnvWith(t, func(w http.ResponseWriter, _ string) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	var buf bytes.Buffer
	app.Deps.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	svc.Instruments = &instrumentStub{err: errors.New("yahoochart: status 429")}
	cadence.Sweep(context.Background(), app.Deps, svc, novNow)
	if !bytes.Contains(buf.Bytes(), []byte(`"types_unknown":0,"types_failed":2`)) {
		t.Errorf("swept line does not count 2 failed types and 0 unknown: %s", buf.String())
	}
	if n := bytes.Count(buf.Bytes(), []byte("instrument type")); n != 1 {
		t.Errorf("%d instrument type log lines, want the one refusal line", n)
	}
}
