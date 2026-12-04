package marketbrief

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
)

type stubMovers struct {
	mu              sync.Mutex
	calls           int
	n               []int
	gainers, losers []marketdata.LargeCapMover
	err             error
}

func (s *stubMovers) LargeCapMovers(_ context.Context, n int) ([]marketdata.LargeCapMover, []marketdata.LargeCapMover, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.n = append(s.n, n)
	return s.gainers, s.losers, s.err
}

func nyTime(t *testing.T, date string, hour, minute int) int64 {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, loc).Unix()
}

func eveningDue(date string) Due { return Due{TradingDate: date, Slot: SlotEvening} }

// eveningDraft is a draft the Close slot accepts: it only takes "story" items.
func eveningDraft(count int) string {
	return strings.ReplaceAll(draftJSON(count), `"kind":"highlight"`, `"kind":"story"`)
}

func moversGenerator(src MoversSource) (*LLMGenerator, *scriptedClient) {
	web := &scriptedClient{replies: []any{eveningDraft(5)}}
	g := newGenerator([]yahoochart.Quote{daxQuote}, web, &scriptedClient{})
	g.Movers = src
	return g, web
}

func hasMissingMovers(e *Edition) bool {
	for _, m := range e.Quality.Missing {
		if m == MissingMovers {
			return true
		}
	}
	return false
}

func TestMoversEveningOnly(t *testing.T) {
	stub := &stubMovers{}
	g, web := moversGenerator(stub)
	web.replies = []any{draftJSON(5)}
	brief, err := g.Generate(context.Background(), Due{TradingDate: "2026-12-03", Slot: SlotMorning})
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 0 || brief.Edition.Movers != nil || hasMissingMovers(brief.Edition) {
		t.Fatalf("calls=%d movers=%v missing=%v", stub.calls, brief.Edition.Movers, brief.Edition.Quality.Missing)
	}
}

func TestMoversInFactsAndEdition(t *testing.T) {
	older, newest := nyTime(t, "2026-12-03", 15, 59), nyTime(t, "2026-12-03", 16, 0)
	stub := &stubMovers{
		gainers: []marketdata.LargeCapMover{
			{Symbol: "AAA", Name: "Alpha Inc", Price: 101.234, ChangePct: 7.456, Timestamp: older},
			{Symbol: "BBB", Name: "Beta Corp", Price: 50.005, ChangePct: 3.111, Timestamp: newest},
		},
		losers: []marketdata.LargeCapMover{{Symbol: "CCC", Name: "Gamma Co", Price: 20.5, ChangePct: -4.449, Timestamp: older}},
	}
	g, web := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 1 || stub.n[0] != moversPerSide {
		t.Fatalf("calls=%d n=%v", stub.calls, stub.n)
	}
	if !strings.Contains(web.calls[0][1].ContentString(), `"movers":{"gainers":[`) {
		t.Fatalf("FACTS lack movers: %s", web.calls[0][1].ContentString())
	}
	m := brief.Edition.Movers
	if m == nil || len(m.Gainers) != 2 || len(m.Losers) != 1 || m.Universe != "us_large_cap" {
		t.Fatalf("%+v", m)
	}
	if m.AsOf != formatISOSeconds(time.Unix(newest, 0)) {
		t.Fatalf("asOf %s", m.AsOf)
	}
	if g0 := m.Gainers[0]; g0.Symbol != "AAA" || g0.Name != "Alpha Inc" || g0.Price != 101.23 || g0.ChangePct != 7.46 || g0.CatalystItem != nil {
		t.Fatalf("%+v", g0)
	}
	if l0 := m.Losers[0]; l0.ChangePct != -4.45 || l0.Price != 20.5 {
		t.Fatalf("%+v", l0)
	}
	if hasMissingMovers(brief.Edition) || brief.Edition.Quality.Degraded {
		t.Fatalf("%+v", brief.Edition.Quality)
	}
}

func TestMoversDegradeUnavailable(t *testing.T) {
	stub := &stubMovers{err: errors.New("fmp down")}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	q := brief.Edition.Quality
	if brief.Edition.Movers != nil || q.MissingReasons[MissingMovers] != ReasonUnavailable || q.Degraded || brief.Responses[0].Degraded {
		t.Fatalf("%+v movers=%v", q, brief.Edition.Movers)
	}
}

func TestMoversHolidaySkips(t *testing.T) {
	stub := &stubMovers{}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-25"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 0 || brief.Edition.Movers != nil || brief.Edition.Quality.MissingReasons[MissingMovers] != ReasonHoliday {
		t.Fatalf("calls=%d %+v", stub.calls, brief.Edition.Quality)
	}
}

func TestMoversShortenedSessionFetches(t *testing.T) {
	ts := nyTime(t, "2026-11-27", 13, 0)
	stub := &stubMovers{gainers: []marketdata.LargeCapMover{{Symbol: "AAA", Name: "Alpha", Price: 10, ChangePct: 2, Timestamp: ts}}}
	g, _ := moversGenerator(stub)
	brief, err := g.Generate(context.Background(), eveningDue("2026-11-27"))
	if err != nil {
		t.Fatal(err)
	}
	if stub.calls != 1 || brief.Edition.Movers == nil || len(brief.Edition.Movers.Gainers) != 1 {
		t.Fatalf("calls=%d movers=%+v", stub.calls, brief.Edition.Movers)
	}
}

func TestMoversPreviousSessionDropped(t *testing.T) {
	prev, today := nyTime(t, "2026-12-02", 16, 0), nyTime(t, "2026-12-03", 16, 0)
	t.Run("all previous", func(t *testing.T) {
		stub := &stubMovers{
			gainers: []marketdata.LargeCapMover{{Symbol: "AAA", Price: 10, ChangePct: 2, Timestamp: prev}},
			losers:  []marketdata.LargeCapMover{{Symbol: "BBB", Price: 10, ChangePct: -2, Timestamp: prev}},
		}
		g, _ := moversGenerator(stub)
		brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
		if err != nil {
			t.Fatal(err)
		}
		q := brief.Edition.Quality
		if brief.Edition.Movers != nil || q.MissingReasons[MissingMovers] != ReasonPreviousSession || q.Degraded {
			t.Fatalf("%+v", q)
		}
	})
	t.Run("mixed", func(t *testing.T) {
		stub := &stubMovers{
			gainers: []marketdata.LargeCapMover{
				{Symbol: "OLD", Price: 10, ChangePct: 9, Timestamp: prev},
				{Symbol: "NEW", Price: 10, ChangePct: 5, Timestamp: today},
			},
			losers: []marketdata.LargeCapMover{{Symbol: "OLD2", Price: 10, ChangePct: -9, Timestamp: prev}},
		}
		g, _ := moversGenerator(stub)
		brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
		if err != nil {
			t.Fatal(err)
		}
		m := brief.Edition.Movers
		if m == nil || len(m.Gainers) != 1 || m.Gainers[0].Symbol != "NEW" || len(m.Losers) != 0 || hasMissingMovers(brief.Edition) {
			t.Fatalf("%+v", m)
		}
	})
}

func TestMoversNilSourceAbsent(t *testing.T) {
	g, web := moversGenerator(nil)
	brief, err := g.Generate(context.Background(), eveningDue("2026-12-03"))
	if err != nil {
		t.Fatal(err)
	}
	if brief.Edition.Movers != nil || hasMissingMovers(brief.Edition) || strings.Contains(web.calls[0][1].ContentString(), `"movers"`) {
		t.Fatalf("%+v", brief.Edition.Quality)
	}
}

func TestMoverNumbers(t *testing.T) {
	if (Facts{}).MoverNumbers() != nil {
		t.Fatal("nil Movers must give nil")
	}
	f := Facts{Movers: &FactMovers{
		Gainers: []FactMover{{Price: 10.5, ChangePercent: 2.25}},
		Losers:  []FactMover{{Price: 20, ChangePercent: -3.5}},
	}}
	got := f.MoverNumbers()
	want := []float64{10.5, 2.25, 20, -3.5}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
}
