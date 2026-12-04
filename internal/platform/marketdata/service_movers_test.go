package marketdata

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type moverRow struct {
	sym, name string
	cap       float64
	pct       float64
	price     float64
	ts        int
}

// stubMovers serves the screener universe and /stable/quote from rows. A chunk
// whose symbols include a name in failOn answers 500.
func stubMovers(fx *fixture, rows []moverRow, omit map[string]bool, failOn ...string) {
	universe := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		universe = append(universe, map[string]any{"symbol": r.sym, "companyName": r.name, "marketCap": r.cap, "sector": "Tech"})
	}
	fx.stub.on("/stable/company-screener", 200, universe)
	fx.stub.mu.Lock()
	defer fx.stub.mu.Unlock()
	fx.stub.routes["/stable/quote"] = func(r *http.Request) (int, any) {
		syms := strings.Split(r.URL.Query().Get("symbol"), ",")
		for _, f := range failOn {
			if slices.Contains(syms, f) {
				return 500, "boom"
			}
		}
		out := []map[string]any{}
		for _, r := range rows {
			if omit[r.sym] || !slices.Contains(syms, r.sym) {
				continue
			}
			out = append(out, map[string]any{"symbol": r.sym, "name": r.name, "price": r.price, "changePercentage": r.pct, "change": 1, "timestamp": r.ts})
		}
		return 200, out
	}
}

func row(sym string, cap, pct float64) moverRow {
	return moverRow{sym: sym, name: sym + " Corp", cap: cap, pct: pct, price: 100, ts: 1730000000}
}

func syms(ms []LargeCapMover) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Symbol)
	}
	return out
}

func TestLargeCapMoversRanks(t *testing.T) {
	fx := newFixture(t, false, true)
	// The two +3 rows carry 300e9 (B) and 200e9 (C): the larger cap wins the tie.
	stubMovers(fx, []moverRow{
		row("A", 700e9, 5), row("B", 300e9, 3), row("C", 200e9, 3), row("D", 400e9, -1),
		row("E", 350e9, -4), row("F", 250e9, 0), row("G", 150e9, 2),
	}, nil)
	g, l, err := fx.svc.LargeCapMovers(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := syms(g); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("gainers %v", got)
	}
	if got := syms(l); !slices.Equal(got, []string{"E", "D"}) {
		t.Fatalf("losers %v", got)
	}
	if g[1].MarketCap != 300e9 || g[0].Timestamp != 1730000000 || g[0].Name != "A Corp" {
		t.Fatalf("fields %+v", g)
	}
}

func TestLargeCapMoversTieBreaks(t *testing.T) {
	fx := newFixture(t, false, true)
	// Equal pct and equal cap: symbol asc. Different cap: cap desc even if listed later.
	stubMovers(fx, []moverRow{row("ZZ", 500e9, 3), row("AA", 500e9, 3), row("MM", 100e9, 3)}, nil)
	g, _, err := fx.svc.LargeCapMovers(context.Background(), 3)
	if err != nil || !slices.Equal(syms(g), []string{"AA", "ZZ", "MM"}) {
		t.Fatalf("%v %v", syms(g), err)
	}
}

func TestLargeCapMoversDedupesShareClasses(t *testing.T) {
	fx := newFixture(t, false, true)
	a := row("GOOGL", 2000e9, 4)
	a.name = "Alphabet Inc."
	b := row("GOOG", 1900e9, 4)
	b.name = " alphabet inc. "
	stubMovers(fx, []moverRow{a, b, row("X", 100e9, 1)}, nil)
	g, _, err := fx.svc.LargeCapMovers(context.Background(), 5)
	if err != nil || !slices.Equal(syms(g), []string{"GOOGL", "X"}) {
		t.Fatalf("%v %v", syms(g), err)
	}
}

func TestLargeCapMoversDropsBadRows(t *testing.T) {
	fx := newFixture(t, false, true)
	zeroPrice, zeroTS := row("P0", 500e9, 9), row("T0", 400e9, 8)
	zeroPrice.price = 0
	zeroTS.ts = 0
	stubMovers(fx, []moverRow{zeroPrice, zeroTS, row("GONE", 300e9, 7), row("OK", 200e9, 1)}, map[string]bool{"GONE": true})
	g, _, err := fx.svc.LargeCapMovers(context.Background(), 5)
	if err != nil || !slices.Equal(syms(g), []string{"OK"}) {
		t.Fatalf("%v %v", syms(g), err)
	}
}

func TestLargeCapMoversOneSided(t *testing.T) {
	fx := newFixture(t, false, true)
	stubMovers(fx, []moverRow{row("A", 300e9, 1), row("B", 200e9, 2)}, nil)
	g, l, err := fx.svc.LargeCapMovers(context.Background(), 3)
	if err != nil || len(g) != 2 || l == nil || len(l) != 0 {
		t.Fatalf("g=%v l=%#v err=%v", g, l, err)
	}
}

func bigUniverse(n int) []moverRow {
	rows := make([]moverRow, 0, n)
	for i := 0; i < n; i++ {
		// Descending caps, alternating sign, so each chunk has movers.
		pct := float64(i%7 + 1)
		if i%2 == 1 {
			pct = -pct
		}
		rows = append(rows, row(fmt.Sprintf("S%03d", i), float64(1000-i)*1e9, pct))
	}
	return rows
}

func TestLargeCapMoversChunksAndTolerates(t *testing.T) {
	ctx := context.Background()
	rows := bigUniverse(120)

	fx := newFixture(t, false, true)
	stubMovers(fx, rows, nil)
	if _, _, err := fx.svc.LargeCapMovers(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := fx.stub.count("/stable/quote"); got != 3 {
		t.Fatalf("quote calls = %d, want 3", got)
	}

	// One chunk (the middle one, holding S050) fails: the rest still rank.
	fx = newFixture(t, false, true)
	stubMovers(fx, rows, nil, "S050")
	g, l, err := fx.svc.LargeCapMovers(ctx, 200)
	if err != nil || len(g) == 0 || len(l) == 0 {
		t.Fatalf("partial failure: g=%d l=%d err=%v", len(g), len(l), err)
	}
	for _, m := range append(g, l...) {
		var idx int
		if _, err := fmt.Sscanf(m.Symbol, "S%d", &idx); err != nil {
			t.Fatal(err)
		}
		if idx >= 50 && idx < 100 {
			t.Fatalf("%s came from the failed chunk", m.Symbol)
		}
	}

	// Every chunk fails.
	fx = newFixture(t, false, true)
	stubMovers(fx, rows, nil, "S000", "S050", "S100")
	if _, _, err := fx.svc.LargeCapMovers(ctx, 5); err == nil {
		t.Fatal("want error when every chunk fails")
	}
}

func TestLargeCapMoversNoFMP(t *testing.T) {
	fx := newFixture(t, false, false)
	if _, _, err := fx.svc.LargeCapMovers(context.Background(), 5); err == nil {
		t.Fatal("want RequireFMP error")
	}
}

func TestLargeCapMoversEmptyQuotesErrors(t *testing.T) {
	// Every chunk answers 200 with [] : nothing usable, so an error, not an empty ranking.
	fx := newFixture(t, false, true)
	stubMovers(fx, []moverRow{row("A", 300e9, 1), row("B", 200e9, -2)}, map[string]bool{"A": true, "B": true})
	g, l, err := fx.svc.LargeCapMovers(context.Background(), 5)
	if err == nil || g != nil || l != nil {
		t.Fatalf("want error and nil slices, got g=%v l=%v err=%v", g, l, err)
	}
}

func TestLargeCapMoversEmptyUniverseErrors(t *testing.T) {
	fx := newFixture(t, false, true)
	stubMovers(fx, nil, nil)
	g, l, err := fx.svc.LargeCapMovers(context.Background(), 5)
	if err == nil || g != nil || l != nil {
		t.Fatalf("want error and nil slices, got g=%v l=%v err=%v", g, l, err)
	}
}

func TestLargeCapMoversScreenerFailure(t *testing.T) {
	fx := newFixture(t, false, true)
	fx.stub.on("/stable/company-screener", 500, "boom")
	g, l, err := fx.svc.LargeCapMovers(context.Background(), 5)
	if err == nil || g != nil || l != nil {
		t.Fatalf("want error and nil slices, got g=%v l=%v err=%v", g, l, err)
	}
}
