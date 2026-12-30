package goalplanning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"norviq-api/internal/platform/marketdata"
)

// slowQuotes fails as a whole when asked for all symbols, and takes a second
// for each. It never answers for "SLOW".
type slowQuotes struct {
	mu                   sync.Mutex
	asked, running, most int
}

func (q *slowQuotes) QuoteBatch(context.Context, []string) (marketdata.QuoteBatchResponse, error) {
	return marketdata.QuoteBatchResponse{}, errors.New("unknown symbol")
}

func (q *slowQuotes) count(change int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.running += change
	q.asked += max(0, change)
	q.most = max(q.most, q.running)
}

func (q *slowQuotes) Quote(ctx context.Context, symbol string) (marketdata.QuoteResponse, error) {
	q.count(1)
	defer q.count(-1)
	after := time.Second
	if symbol == "SLOW" {
		after = time.Hour
	}
	select {
	case <-ctx.Done():
		return marketdata.QuoteResponse{}, ctx.Err()
	case <-time.After(after):
		return marketdata.QuoteResponse{CurrentPrice: 1}, nil
	}
}

func quotesOfPlan(quotes Quoter) *planQuotes {
	return &planQuotes{Quoter: quotes, logger: slog.New(slog.DiscardHandler)}
}

func askAll(ctx context.Context, quotes Quoter, symbols []string) (marketdata.QuoteBatchResponse, error) {
	return quotesOfPlan(quotes).QuoteBatch(ctx, symbols)
}

// Asking per symbol adds seconds to a request at most, however many symbols
// there are and however long one takes.
func TestSingleQuotesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		symbols := []string{"SLOW"}
		for i := range 30 {
			symbols = append(symbols, fmt.Sprintf("S%02d", i))
		}
		quotes := &slowQuotes{}
		start := time.Now()
		batch, err := askAll(t.Context(), quotes, symbols)
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != singleQuotesTimeout {
			t.Errorf("took %v, want %v", took, singleQuotesTimeout)
		}
		if quotes.most != singleQuotesAtOnce {
			t.Errorf("%d at once, want %d", quotes.most, singleQuotesAtOnce)
		}
		if len(batch.Quotes) != 30 {
			t.Fatalf("%d quotes, want 30", len(batch.Quotes))
		}
		for i, q := range batch.Quotes {
			if q.Symbol != symbols[i+1] || q.CurrentPrice != 1 {
				t.Errorf("quote %d is %+v, want %s", i, q, symbols[i+1])
			}
		}

		// Far too many to ask for in time: the rest is not asked for.
		quotes = &slowQuotes{}
		start = time.Now()
		if _, err := askAll(t.Context(), quotes, make([]string, 100)); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != singleQuotesTimeout || quotes.asked == 100 {
			t.Errorf("100 symbols took %v, and %d were asked for", took, quotes.asked)
		}
	})
}

// The portfolios of a plan are valued one after the other. The limit is for all
// of them together, and what was asked for once is not asked for again.
func TestSingleQuotesAreBoundedPerPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quotes := &slowQuotes{}
		plan := quotesOfPlan(quotes)
		start := time.Now()
		for i, tc := range []struct {
			symbols []string
			asked   int // in all, by then
			quoted  []string
			took    time.Duration // in all, by then
		}{
			{[]string{"A", "B"}, 2, []string{"A", "B"}, time.Second},
			{[]string{"A", "SLOW", "C"}, 4, []string{"A", "C"}, singleQuotesTimeout},
			{[]string{"SLOW", "B"}, 4, []string{"B"}, singleQuotesTimeout},
			{[]string{"SLOW", "C", "D"}, 4, []string{"C"}, singleQuotesTimeout}, // no time is left for D
		} {
			batch, err := plan.QuoteBatch(t.Context(), tc.symbols)
			if err != nil {
				t.Fatal(err)
			}
			var quoted []string
			for _, q := range batch.Quotes {
				quoted = append(quoted, q.Symbol)
			}
			if !slices.Equal(quoted, tc.quoted) || quotes.asked != tc.asked || time.Since(start) != tc.took {
				t.Errorf("portfolio %d: quotes for %v, %d asked for, after %v; want %v, %d, %v",
					i+1, quoted, quotes.asked, time.Since(start), tc.quoted, tc.asked, tc.took)
			}
		}
	})
}

func TestNoSingleQuotesForACancelledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	quotes := &slowQuotes{}
	if _, err := askAll(ctx, quotes, []string{"ACME"}); err == nil || quotes.asked != 0 {
		t.Errorf("error %v, and %d symbols asked for", err, quotes.asked)
	}
}
