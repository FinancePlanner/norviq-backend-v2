package marketdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/yahoochart"
)

// A Thursday session: bars open 09:30 New York.
var (
	sparkToday     = time.Date(2026, 12, 10, 14, 30, 0, 0, time.UTC).Unix()
	sparkYesterday = time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC).Unix()
)

// sparkName is one name's readings: prev and price, plus overrides that make
// the two ranges disagree.
type sparkName struct {
	prev, price float64
	prev5       float64 // 5d second-to-last close; 0 means prev
	last5       float64 // 5d last close; 0 means price
	lastTS5     int64   // 5d last bar; 0 means sparkToday
	oneDayOnly  bool    // absent from the 5d answer
}

type fakeSpark struct {
	names  map[string]sparkName
	failOn map[string]bool // a chunk holding one of these fails
	calls  []string        // "1d:3" = a 1d call with 3 symbols
}

func (f *fakeSpark) Spark(_ context.Context, symbols []string, rng string) (map[string]yahoochart.SparkSeries, error) {
	f.calls = append(f.calls, fmt.Sprintf("%s:%d", rng, len(symbols)))
	if len(symbols) > yahoochart.SparkMaxSymbols {
		return nil, errors.New("too many symbols")
	}
	out := map[string]yahoochart.SparkSeries{}
	for _, s := range symbols {
		if f.failOn[s] {
			return nil, errors.New("spark answered 429")
		}
		n, ok := f.names[s]
		if !ok {
			continue
		}
		switch rng {
		case "1d":
			out[s] = yahoochart.SparkSeries{Symbol: s, Timestamps: []int64{sparkToday}, Closes: []float64{n.price}, ChartPreviousClose: n.prev}
		case "5d":
			if n.oneDayOnly {
				continue
			}
			prev5, last5, ts := n.prev5, n.last5, n.lastTS5
			if prev5 == 0 {
				prev5 = n.prev
			}
			if last5 == 0 {
				last5 = n.price
			}
			if ts == 0 {
				ts = sparkToday
			}
			out[s] = yahoochart.SparkSeries{Symbol: s, Timestamps: []int64{sparkYesterday, ts}, Closes: []float64{prev5, last5}, ChartPreviousClose: 1}
		}
	}
	return out, nil
}

func universeOf(symbols ...string) []LargeCap {
	out := make([]LargeCap, len(symbols))
	for i, s := range symbols {
		out[i] = LargeCap{Symbol: s, Name: s + " Corp", Sector: "Tech", MarketCap: float64(1000 - i)}
	}
	return out
}

func rowSymbols(rows []LargeCapMover) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.Symbol)
	}
	return out
}

func TestLargeCapSessionDropsDisagreeingReadings(t *testing.T) {
	f := &fakeSpark{names: map[string]sparkName{
		"OK":     {prev: 100, price: 102},
		"PREV":   {prev: 100, price: 102, prev5: 97},                   // chartPreviousClose two sessions back
		"LAST":   {prev: 100, price: 102, last5: 103},                  // ranges end on different closes
		"DAY":    {prev: 100, price: 102, lastTS5: sparkYesterday + 1}, // 5d ends a day earlier
		"NOPREV": {prev: 0, price: 102},
		"NO5D":   {prev: 100, price: 102, oneDayOnly: true},
		"ROUND":  {prev: 100, price: 102, prev5: 100.005},    // within tolerance
		"CENT":   {prev: 85.44, price: 86, prev5: 85.43},     // a cent of rounding (SNDK, 2026-12-11)
		"DIV":    {prev: 124.372, price: 125, prev5: 124.62}, // ex-dividend: adjusted vs raw (WMT)
	}}
	rows, err := LargeCapSession(context.Background(), f, universeOf("OK", "PREV", "LAST", "DAY", "NOPREV", "NO5D", "ROUND", "CENT", "DIV"), nil, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := rowSymbols(rows); !reflect.DeepEqual(got, []string{"OK", "ROUND", "CENT"}) {
		t.Fatalf("kept %v", got)
	}
	if r := rows[0]; r.ChangePct < 1.9999 || r.ChangePct > 2.0001 || r.Sector != "Tech" || r.Timestamp != sparkToday {
		t.Fatalf("row %+v", r)
	}
}

// With the market open the two readings are further apart (measured on
// 2026-12-28): the live snapshot keeps those names, the brief's movers do not.
func TestLargeCapsKeepsNamesWhileTheMarketIsOpen(t *testing.T) {
	names := map[string]sparkName{
		"JPM":  {prev: 311.72, price: 311.405, prev5: 311.5},    // official close and daily bar
		"LLY":  {prev: 1350.55, price: 1341.09, prev5: 1349.81}, // 0.05% apart
		"CRWD": {prev: 500, price: 510.6, last5: 510},           // moved between the calls
		"MO":   {prev: 76.3382, price: 77, prev5: 77.42},        // ex-dividend: 1.4%
		"AAPL": {prev: 345.67, price: 345.515, prev5: 342.43},   // two sessions back: 0.9%
	}
	s := &Service{Spark: &fakeSpark{names: names}, Cache: cache.NewMemory()}
	snap, err := s.LargeCaps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := rowSymbols(snap.Rows)
	slices.Sort(got)
	if !slices.Equal(got, []string{"CRWD", "JPM", "LLY"}) {
		t.Errorf("live snapshot kept %v", got)
	}
	rows, err := LargeCapSession(context.Background(), &fakeSpark{names: names}, universeOf("JPM", "LLY", "CRWD", "MO", "AAPL"), nil, "t")
	if err == nil {
		t.Errorf("the brief's movers kept %v", rowSymbols(rows))
	}
}

// After the close the readings match, so a name that is off by a small
// dividend is left out rather than shown with the wrong sign.
func TestLargeCapsIsStrictAfterTheClose(t *testing.T) {
	names := map[string]sparkName{"TXN": {prev: 344.74, price: 344.90, prev5: 345}} // +0.05%, truly -0.03%
	universe, err := USLargeCaps()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range universe[:20] {
		if c.Symbol != "TXN" {
			names[c.Symbol] = sparkName{prev: 100, price: 101}
		}
	}
	s := &Service{Spark: &fakeSpark{names: names}, Cache: cache.NewMemory()}
	snap, err := s.LargeCaps(context.Background())
	if err != nil || len(snap.Rows) != len(names)-1 || slices.Contains(rowSymbols(snap.Rows), "TXN") {
		t.Errorf("%v %v", rowSymbols(snap.Rows), err)
	}
}

type panicSpark struct{}

func (panicSpark) Spark(context.Context, []string, string) (map[string]yahoochart.SparkSeries, error) {
	panic("bad answer")
}

func TestLargeCapsFailure(t *testing.T) {
	f := &fakeSpark{}
	c := cache.NewMemory()
	s := &Service{Spark: f, Cache: c}
	for range 3 {
		if _, err := s.LargeCaps(context.Background()); err == nil {
			t.Fatal("no prices, no error")
		}
	}
	if len(f.calls) != 16 {
		t.Errorf("%d Yahoo calls for three requests, want 16", len(f.calls))
	}
	if _, err := (&Service{Spark: panicSpark{}, Cache: cache.NewMemory()}).LargeCaps(context.Background()); err == nil {
		t.Error("a panic must be an error")
	}
}

func TestLargeCapSessionChunksAndTolerates(t *testing.T) {
	names := map[string]sparkName{}
	var syms []string
	for i := range 45 {
		s := fmt.Sprintf("S%02d", i)
		syms = append(syms, s)
		names[s] = sparkName{prev: 100, price: 100 + float64(i+1)/10}
	}
	f := &fakeSpark{names: names, failOn: map[string]bool{"S25": true}}
	rows, err := LargeCapSession(context.Background(), f, universeOf(syms...), nil, "t")
	if err != nil {
		t.Fatal(err)
	}
	// Chunks of 20, 20, 5; the second fails on its 1d call and is skipped.
	if !reflect.DeepEqual(f.calls, []string{"1d:20", "5d:20", "1d:20", "1d:5", "5d:5"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if len(rows) != 25 || rows[0].Symbol != "S00" || rows[24].Symbol != "S44" {
		t.Fatalf("rows %v", rowSymbols(rows))
	}
}

func TestLargeCapSessionErrors(t *testing.T) {
	if _, err := LargeCapSession(context.Background(), &fakeSpark{}, nil, nil, "t"); err == nil {
		t.Fatal("empty universe must error")
	}
	if _, err := LargeCapSession(context.Background(), nil, universeOf("A"), nil, "t"); err == nil {
		t.Fatal("no spark source must error")
	}
	all := &fakeSpark{names: map[string]sparkName{"A": {prev: 1, price: 2}}, failOn: map[string]bool{"A": true}}
	if _, err := LargeCapSession(context.Background(), all, universeOf("A"), nil, "t"); err == nil {
		t.Fatal("every chunk failing must error")
	}
	if _, err := LargeCapSession(context.Background(), &fakeSpark{}, universeOf("A"), nil, "t"); err == nil {
		t.Fatal("no usable name must error")
	}
}

// The embedded universe is what production ranks and draws: check it is sane.
func TestEmbeddedUSLargeCaps(t *testing.T) {
	rows, err := USLargeCaps()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 150 {
		t.Fatalf("want 150 names, got %d", len(rows))
	}
	seenSym, seenName := map[string]bool{}, map[string]bool{}
	for i, r := range rows {
		if r.Symbol == "" || r.Name == "" || r.Sector == "" || r.MarketCap <= 0 {
			t.Fatalf("row %d incomplete: %+v", i, r)
		}
		if seenSym[r.Symbol] || seenName[r.Name] {
			t.Fatalf("duplicate %+v", r)
		}
		seenSym[r.Symbol], seenName[r.Name] = true, true
		if i > 0 && r.MarketCap > rows[i-1].MarketCap {
			t.Fatalf("not sorted by cap at %d: %+v after %+v", i, r, rows[i-1])
		}
		if slices.Contains([]byte(r.Symbol), '.') {
			t.Fatalf("Yahoo spelling uses '-', not '.': %q", r.Symbol)
		}
	}
	var f largeCapsFile
	if err := json.Unmarshal(usLargeCapsJSON, &f); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse("2006-01-02", f.AsOf); err != nil {
		t.Fatalf("asOf %q: %v", f.AsOf, err)
	}
	if _, err := parseLargeCaps([]byte(`{"rows":[]}`)); err == nil {
		t.Fatal("an empty universe must fail to load")
	}
}

func TestOverviewHeatmapFromYahoo(t *testing.T) {
	f := &fakeSpark{names: map[string]sparkName{
		"AAPL": {prev: 100, price: 101},
		"JPM":  {prev: 200, price: 196},
	}}
	s := &Service{Spark: f, Cache: cache.NewMemory()}
	tiles := s.overviewHeatmap(context.Background())
	if len(tiles) != 2 || tiles[0].Symbol != "AAPL" || tiles[1].Symbol != "JPM" {
		t.Fatalf("tiles %+v", tiles)
	}
	if a := tiles[0]; a.Sector != "Information Technology" || a.Name != "Apple Inc." || a.MarketCap <= 0 || a.ChangePct < 0.9999 || a.ChangePct > 1.0001 {
		t.Fatalf("AAPL tile %+v", a)
	}
	if j := tiles[1]; j.Sector != "Financials" || j.ChangePct > -1.9999 || j.ChangePct < -2.0001 {
		t.Fatalf("JPM tile %+v", j)
	}
	// 150 names: eight chunks, a 1d and a 5d call each.
	if len(f.calls) != 16 {
		t.Fatalf("calls %v", f.calls)
	}
	// Cached: a second overview makes no Yahoo call.
	if again := s.overviewHeatmap(context.Background()); len(again) != 2 || len(f.calls) != 16 {
		t.Fatalf("not cached: %d tiles, %d calls", len(again), len(f.calls))
	}
}

func TestOverviewHeatmapDegrades(t *testing.T) {
	if tiles := (&Service{Cache: cache.NewMemory()}).overviewHeatmap(context.Background()); tiles == nil || len(tiles) != 0 {
		t.Fatalf("no spark source: %+v", tiles)
	}
	c := cache.NewMemory()
	s := &Service{Spark: &fakeSpark{}, Cache: c}
	if tiles := s.overviewHeatmap(context.Background()); tiles == nil || len(tiles) != 0 {
		t.Fatalf("no quotes: %+v", tiles)
	}
	var cached LargeCapSnapshot
	if c.Get(context.Background(), largeCapsKey, &cached) {
		t.Fatal("an empty heatmap must not be cached")
	}
}

// Callers arriving together, and the heat map after them, share one fetch,
// and what the cache gives back still knows its session.
func TestLargeCapsSharesOneFetch(t *testing.T) {
	f := &fakeSpark{names: map[string]sparkName{"AAPL": {prev: 100, price: 101}}}
	at := time.Date(2026, 12, 28, 19, 5, 0, 0, time.UTC)
	s := &Service{Spark: f, Cache: cache.NewMemory(), Now: func() time.Time { return at }}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.LargeCaps(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	snap, err := s.LargeCaps(context.Background())
	if err != nil || len(snap.Rows) != 1 || snap.Rows[0].Timestamp != sparkToday || snap.FetchedAt != at.Unix() {
		t.Errorf("cached: %+v %v", snap, err)
	}
	if tiles := s.overviewHeatmap(context.Background()); len(tiles) != 1 {
		t.Errorf("tiles %+v", tiles)
	}
	if len(f.calls) != 16 {
		t.Errorf("%d Yahoo calls, want 16", len(f.calls))
	}
}

// ttlCache records how long each value was kept, and like Redis stores
// nothing on a context that has ended.
type ttlCache struct {
	cache.Cache
	ttl []int
}

func (c *ttlCache) Set(ctx context.Context, key string, v any, ttl int) {
	if ctx.Err() != nil {
		return
	}
	c.ttl = append(c.ttl, ttl)
	c.Cache.Set(ctx, key, v, ttl)
}

// slowSpark takes a while for every call and gives up when its context ends.
type slowSpark struct {
	fakeSpark
	each time.Duration
}

func (f *slowSpark) Spark(ctx context.Context, symbols []string, rng string) (map[string]yahoochart.SparkSeries, error) {
	select {
	case <-time.After(f.each):
		return f.fakeSpark.Spark(ctx, symbols, rng)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestLargeCapsPartialAndSlow(t *testing.T) {
	names := map[string]sparkName{"AAPL": {prev: 100, price: 101}, "JPM": {prev: 200, price: 196}}
	t.Run("a failed chunk is said and kept a minute", func(t *testing.T) {
		c := &ttlCache{Cache: cache.NewMemory()}
		s := &Service{Spark: &fakeSpark{names: map[string]sparkName{"AAPL": {prev: 100, price: 101}, "GD": {prev: 200, price: 196}}, failOn: map[string]bool{"AAPL": true}}, Cache: c}
		snap, err := s.LargeCaps(context.Background())
		if err != nil || snap.FailedChunks != 1 || len(snap.Rows) != 1 || !slices.Equal(c.ttl, []int{60}) {
			t.Errorf("%+v %v, kept %v", snap, err, c.ttl)
		}
	})
	t.Run("slow answers are whole and kept", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := &ttlCache{Cache: cache.NewMemory()}
			s := &Service{Spark: &slowSpark{fakeSpark{names: names}, 5 * time.Second}, Cache: c}
			snap, err := s.LargeCaps(context.Background())
			if err != nil || snap.FailedChunks != 0 || len(snap.Rows) != 2 || !slices.Equal(c.ttl, []int{300}) {
				t.Errorf("%+v %v, kept %v", snap, err, c.ttl)
			}
		})
	})
	t.Run("a fill cut short is kept and says so", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := &ttlCache{Cache: cache.NewMemory()}
			s := &Service{Spark: &slowSpark{fakeSpark{names: names}, 11 * time.Second}, Cache: c}
			if snap, err := s.LargeCaps(context.Background()); err != nil || snap.FailedChunks == 0 || !slices.Equal(c.ttl, []int{60}) {
				t.Errorf("%+v %v, kept %v", snap, err, c.ttl)
			}
		})
	})
	t.Run("a caller that leaves does not stop the fill", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &Service{Spark: &slowSpark{fakeSpark{names: names}, time.Second}, Cache: cache.NewMemory()}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := s.LargeCaps(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("left early: %v", err)
			}
			time.Sleep(20 * time.Second)
			if _, ok := s.cachedLargeCaps(context.Background()); !ok {
				t.Error("nothing kept for the next caller")
			}
		})
	})
}
