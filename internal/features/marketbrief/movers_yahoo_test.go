package marketbrief

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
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

func universeOf(symbols ...string) []marketdata.LargeCap {
	out := make([]marketdata.LargeCap, len(symbols))
	for i, s := range symbols {
		out[i] = marketdata.LargeCap{Symbol: s, Name: s + " Corp", MarketCap: float64(1000 - i)}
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

func TestYahooMoversErrors(t *testing.T) {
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
