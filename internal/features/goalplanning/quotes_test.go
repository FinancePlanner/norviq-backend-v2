package goalplanning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/store/portfoliodb"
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
		if took := time.Since(start); took != quotesTimeout {
			t.Errorf("took %v, want %v", took, quotesTimeout)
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
		if took := time.Since(start); took != quotesTimeout || quotes.asked == 100 {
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
			{[]string{"A", "SLOW", "C"}, 4, []string{"A", "C"}, quotesTimeout},
			{[]string{"SLOW", "B"}, 4, []string{"B"}, quotesTimeout},
			{[]string{"SLOW", "C", "D"}, 4, []string{"C"}, quotesTimeout}, // no time is left for D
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

// batchThenSlow answers a batch call at once, and no call after the first. It
// leaves out "NONE", and names symbols its own way.
type batchThenSlow struct{ asked []string }

func (q *batchThenSlow) QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	q.asked = append(q.asked, symbols...)
	if len(q.asked) > len(symbols) {
		<-ctx.Done()
		return marketdata.QuoteBatchResponse{}, ctx.Err()
	}
	var out marketdata.QuoteBatchResponse
	for _, symbol := range symbols {
		if symbol != "NONE" {
			out.Quotes = append(out.Quotes, marketdata.QuoteResponse{Symbol: strings.ToLower(symbol), CurrentPrice: 150, Currency: "EUR"})
		}
	}
	return out, nil
}

func (q *batchThenSlow) Quote(ctx context.Context, symbol string) (marketdata.QuoteResponse, error) {
	q.asked = append(q.asked, symbol)
	<-ctx.Done()
	return marketdata.QuoteResponse{}, ctx.Err()
}

// A symbol has the price of the first portfolio in the others too, also when no
// time is left to ask for it again. The stored close is 90.
func TestASymbolHasOnePriceInThePlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quotes := &batchThenSlow{}
		valuation := portfolio.ValuationService{Quotes: quotesOfPlan(quotes), Closes: storedCloses{}}
		for i, tc := range []struct {
			symbols []string
			want    float64
		}{
			{[]string{"SAME", "NONE"}, 150 + 90},
			{[]string{"LATE"}, 90}, // uses up the time
			{[]string{"SAME", "NONE", "NEW"}, 150 + 90 + 90},
		} {
			var stocks []portfoliodb.Stock
			for _, symbol := range tc.symbols {
				stocks = append(stocks, portfoliodb.Stock{Symbol: symbol, Shares: 1, BuyPrice: 100})
			}
			v, err := valuation.Value(t.Context(), stocks, 0, "EUR", fx.Static(nil), time.Now())
			if err != nil || v.HoldingsMarketValue != tc.want {
				t.Errorf("portfolio %d is worth %v, error %v; want %v", i+1, v.HoldingsMarketValue, err, tc.want)
			}
		}
		if want := []string{"SAME", "NONE", "LATE"}; !slices.Equal(quotes.asked, want) {
			t.Errorf("asked for %v, want %v", quotes.asked, want)
		}
	})
}

// outage is a provider that is down: the batch call fails after a while, or
// never answers when that is 0, and neither does the one for a single symbol.
type outage struct {
	batchFails     time.Duration
	batches, alone atomic.Int32
}

func (q *outage) QuoteBatch(ctx context.Context, _ []string) (marketdata.QuoteBatchResponse, error) {
	q.batches.Add(1)
	if q.batchFails == 0 {
		<-ctx.Done()
		return marketdata.QuoteBatchResponse{}, ctx.Err()
	}
	select {
	case <-ctx.Done():
		return marketdata.QuoteBatchResponse{}, ctx.Err()
	case <-time.After(q.batchFails):
		return marketdata.QuoteBatchResponse{}, errors.New("provider is down")
	}
}

func (q *outage) Quote(ctx context.Context, _ string) (marketdata.QuoteResponse, error) {
	q.alone.Add(1)
	<-ctx.Done()
	return marketdata.QuoteResponse{}, ctx.Err()
}

// storedCloses has a close of 90 for every symbol, as long as it is asked in time.
type storedCloses struct{}

func (storedCloses) LastCloses(ctx context.Context, symbols []string, _ time.Time) (map[string]portfolio.Price, error) {
	closes := map[string]portfolio.Price{}
	for _, symbol := range symbols {
		closes[symbol] = portfolio.Price{Value: 90, Currency: "EUR", Factor: 1}
	}
	return closes, ctx.Err()
}

// A provider that is down delays a plan by the one limit, the batch call
// included, however many portfolios there are. They are then worth what the
// stored closes say.
func TestQuotesOfAnOutageAreBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		batchFails time.Duration
		alone      int32
	}{
		"the batch fails":   {300 * time.Millisecond, 3}, // the symbols of the first portfolio
		"the batch hangs":   {0, 0},
		"the batch is slow": {4 * time.Second, 3},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				quotes := &outage{batchFails: tc.batchFails}
				valuation := portfolio.ValuationService{Quotes: quotesOfPlan(quotes), Closes: storedCloses{}}
				start := time.Now()
				for i := range 20 {
					var stocks []portfoliodb.Stock
					for _, symbol := range []string{"SAME", fmt.Sprintf("A%d", i), fmt.Sprintf("B%d", i)} {
						stocks = append(stocks, portfoliodb.Stock{Symbol: symbol, Shares: 10, BuyPrice: 100})
					}
					v, err := valuation.Value(t.Context(), stocks, 0, "EUR", fx.Static(nil), start)
					if err != nil || v.HoldingsMarketValue != 2700 || len(v.Unpriced) != 0 {
						t.Fatalf("portfolio %d: worth %v without %v, error %v; want 2700", i, v.HoldingsMarketValue, v.Unpriced, err)
					}
				}
				if took := time.Since(start); took != quotesTimeout {
					t.Errorf("took %v, want %v", took, quotesTimeout)
				}
				if batches, alone := quotes.batches.Load(), quotes.alone.Load(); batches != 1 || alone != tc.alone {
					t.Errorf("%d batch calls and %d for one symbol, want 1 and %d", batches, alone, tc.alone)
				}
			})
		})
	}
}

func TestQuotesWithoutALogger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quotes := planQuotes{Quoter: &slowQuotes{}}
		batch, err := quotes.QuoteBatch(t.Context(), []string{"ACME"})
		if err != nil || len(batch.Quotes) != 1 {
			t.Errorf("quotes %+v, error %v", batch.Quotes, err)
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
