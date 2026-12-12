package marketbrief

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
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

func universeOf(symbols ...string) []largeCap {
	out := make([]largeCap, len(symbols))
	for i, s := range symbols {
		out[i] = largeCap{Symbol: s, Name: s + " Corp", MarketCap: float64(1000 - i)}
	}
	return out
}

func moverSymbols(ms []marketdata.LargeCapMover) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Symbol)
	}
	return out
}

func TestYahooMoversRanksFromCloses(t *testing.T) {
	f := &fakeSpark{names: map[string]sparkName{
		"AAPL": {prev: 341.43, price: 338.65}, // -0.814%
		"NFLX": {prev: 59.99, price: 61.89},   // +3.167%
		"XOM":  {prev: 161.01, price: 152.54}, // -5.261%
		"LLY":  {prev: 1369.98, price: 1374.86},
		"FLAT": {prev: 10, price: 10},
	}}
	y := &yahooMovers{spark: f, universe: universeOf("AAPL", "NFLX", "XOM", "LLY", "FLAT")}
	g, l, err := y.LargeCapMovers(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(moverSymbols(g), []string{"NFLX", "LLY"}) || !reflect.DeepEqual(moverSymbols(l), []string{"XOM", "AAPL"}) {
		t.Fatalf("gainers %v losers %v", moverSymbols(g), moverSymbols(l))
	}
	// The % change is computed from the closes (Finnhub's dp that day), never
	// from spark's fulldayChangePercent.
	if math.Abs(l[1].ChangePct-(-0.8142)) > 0.001 || l[1].Price != 338.65 || l[1].Timestamp != sparkToday || l[1].Name != "AAPL Corp" {
		t.Fatalf("AAPL row: %+v", l[1])
	}
	if !reflect.DeepEqual(f.calls, []string{"1d:5", "5d:5"}) {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestYahooMoversDropsDisagreeingReadings(t *testing.T) {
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
	y := &yahooMovers{spark: f, universe: universeOf("OK", "PREV", "LAST", "DAY", "NOPREV", "NO5D", "ROUND", "CENT", "DIV")}
	g, _, err := y.LargeCapMovers(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := moverSymbols(g); !reflect.DeepEqual(got, []string{"OK", "ROUND", "CENT"}) {
		t.Fatalf("kept %v", got)
	}
}

func TestYahooMoversChunksAndTolerates(t *testing.T) {
	names := map[string]sparkName{}
	var syms []string
	for i := range 45 {
		s := fmt.Sprintf("S%02d", i)
		syms = append(syms, s)
		names[s] = sparkName{prev: 100, price: 100 + float64(i+1)/10}
	}
	f := &fakeSpark{names: names, failOn: map[string]bool{"S25": true}}
	y := &yahooMovers{spark: f, universe: universeOf(syms...)}
	g, l, err := y.LargeCapMovers(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	// Chunks of 20, 20, 5; the second fails on its 1d call and is skipped.
	if !reflect.DeepEqual(f.calls, []string{"1d:20", "5d:20", "1d:20", "1d:5", "5d:5"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if got := moverSymbols(g); !reflect.DeepEqual(got, []string{"S44", "S43", "S42"}) || len(l) != 0 {
		t.Fatalf("gainers %v losers %v", got, moverSymbols(l))
	}
}

func TestYahooMoversErrors(t *testing.T) {
	if _, _, err := (&yahooMovers{spark: &fakeSpark{}}).LargeCapMovers(context.Background(), 5); err == nil {
		t.Fatal("empty universe must error")
	}
	all := &fakeSpark{names: map[string]sparkName{"A": {prev: 1, price: 2}}, failOn: map[string]bool{"A": true}}
	if _, _, err := (&yahooMovers{spark: all, universe: universeOf("A")}).LargeCapMovers(context.Background(), 5); err == nil {
		t.Fatal("every chunk failing must error")
	}
	none := &fakeSpark{names: map[string]sparkName{}}
	if _, _, err := (&yahooMovers{spark: none, universe: universeOf("A")}).LargeCapMovers(context.Background(), 5); err == nil {
		t.Fatal("no usable name must error")
	}
}

func TestRankMovers(t *testing.T) {
	r := func(sym, name string, cap, pct float64) marketdata.LargeCapMover {
		return marketdata.LargeCapMover{Symbol: sym, Name: name, MarketCap: cap, ChangePct: pct, Price: 10}
	}
	rows := []marketdata.LargeCapMover{
		r("GOOGL", "Alphabet Inc.", 300, 2),
		r("GOOG", "Alphabet Inc.", 300, 2.1), // second class of one company: dropped
		r("B", "B", 100, 2),                  // ties GOOGL on %: larger cap first
		r("C", "C", 100, 2),                  // ties B on % and cap: symbol order
		r("D", "D", 50, -1),
		r("E", "E", 50, math.NaN()),
		{Symbol: "F", Name: "F", ChangePct: 5, Price: 0},
	}
	g, l := rankMovers(rows, 5)
	if !reflect.DeepEqual(moverSymbols(g), []string{"GOOGL", "B", "C"}) || !reflect.DeepEqual(moverSymbols(l), []string{"D"}) {
		t.Fatalf("gainers %v losers %v", moverSymbols(g), moverSymbols(l))
	}
	if g, l := rankMovers(rows, 0); len(g) != 0 || len(l) != 0 || g == nil || l == nil {
		t.Fatal("n=0 gives empty, non-nil sides")
	}
}

// The embedded universe is what production ranks: check it is sane.
func TestEmbeddedMoversUniverse(t *testing.T) {
	rows, err := loadMoversUniverse(moversUniverseJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 150 {
		t.Fatalf("want 150 names, got %d", len(rows))
	}
	seenSym, seenName := map[string]bool{}, map[string]bool{}
	for i, r := range rows {
		if r.Symbol == "" || r.Name == "" || r.MarketCap <= 0 {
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
	var f moversUniverseFile
	if err := json.Unmarshal(moversUniverseJSON, &f); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse("2006-01-02", f.AsOf); err != nil {
		t.Fatalf("asOf %q: %v", f.AsOf, err)
	}
	if _, err := loadMoversUniverse([]byte(`{"rows":[]}`)); err == nil {
		t.Fatal("an empty universe must fail to load")
	}
}
