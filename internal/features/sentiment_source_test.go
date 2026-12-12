package features

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"norviq-api/internal/features/insights"
)

type stubSentimentStore struct {
	batchCalls    [][]string
	historyCalls  []string
	historyLimit  int
	trendingLimit int
	batch         insights.SymbolSentimentBatchResponse
	history       []insights.SymbolSentimentResponse
	trending      insights.TrendingResponse
	err           error
}

func (s *stubSentimentStore) Batch(_ context.Context, symbols []string, includeThemes bool) (insights.SymbolSentimentBatchResponse, error) {
	if includeThemes {
		panic("the sentiment tools never read themes")
	}
	s.batchCalls = append(s.batchCalls, symbols)
	return s.batch, s.err
}

func (s *stubSentimentStore) History(_ context.Context, symbol string, limit int) ([]insights.SymbolSentimentResponse, error) {
	s.historyCalls, s.historyLimit = append(s.historyCalls, symbol), limit
	return s.history, s.err
}

func (s *stubSentimentStore) Trending(_ context.Context, limit int) (insights.TrendingResponse, error) {
	s.trendingLimit = limit
	return s.trending, s.err
}

func trackedStore() *stubSentimentStore {
	return &stubSentimentStore{
		batch: insights.SymbolSentimentBatchResponse{Symbols: map[string]insights.SymbolSentimentResponse{
			"SOFI": {Symbol: "SOFI", AsOfDate: "2026-12-09", PostCount: 3, Label: "neutral"},
		}},
		history: []insights.SymbolSentimentResponse{{Symbol: "SOFI", AsOfDate: "2026-12-08", PostCount: 1}},
	}
}

func TestSymbolSentimentSourceReadsHistoryOnlyWhenAskedAndTracked(t *testing.T) {
	ctx := context.Background()

	store := trackedStore()
	symbol, _ := newSentimentSources(store)
	res, err := symbol(ctx, "sofi", false)
	if err != nil || !res.Tracked || res.History != nil || len(store.historyCalls) != 0 {
		t.Fatalf("free: res = %+v, err = %v, history calls = %v", res, err, store.historyCalls)
	}
	if !reflect.DeepEqual(store.batchCalls, [][]string{{"SOFI"}}) {
		t.Fatalf("batch calls = %v", store.batchCalls)
	}

	store = trackedStore()
	symbol, _ = newSentimentSources(store)
	res, err = symbol(ctx, "SOFI", true)
	if err != nil || len(res.History) != 1 || !reflect.DeepEqual(store.historyCalls, []string{"SOFI"}) || store.historyLimit != 30 {
		t.Fatalf("pro: res = %+v, err = %v, history calls = %v limit %d", res, err, store.historyCalls, store.historyLimit)
	}

	// Untracked: no History read, so no history behind tracked:false.
	store = trackedStore()
	symbol, _ = newSentimentSources(store)
	res, err = symbol(ctx, "XYZ", true)
	if err != nil || res.Tracked || res.History != nil || len(store.historyCalls) != 0 {
		t.Fatalf("untracked: res = %+v, err = %v, history calls = %v", res, err, store.historyCalls)
	}
}

func TestSymbolSentimentSourceRejectsBadSymbol(t *testing.T) {
	store := trackedStore()
	symbol, _ := newSentimentSources(store)
	if _, err := symbol(context.Background(), "sofi;drop", true); err == nil || len(store.batchCalls) != 0 {
		t.Fatalf("err = %v, batch calls = %v", err, store.batchCalls)
	}
}

func TestSentimentSourcesPassErrorsThrough(t *testing.T) {
	store := trackedStore()
	store.err = errors.New("db down")
	symbol, trending := newSentimentSources(store)
	if _, err := symbol(context.Background(), "SOFI", true); !errors.Is(err, store.err) {
		t.Fatalf("symbol err = %v", err)
	}
	if _, err := trending(context.Background()); !errors.Is(err, store.err) {
		t.Fatalf("trending err = %v", err)
	}
}

func TestTrendingSentimentSourceAsksForTen(t *testing.T) {
	asOf := "2026-12-09"
	store := &stubSentimentStore{trending: insights.TrendingResponse{
		AsOfDate:      &asOf,
		MostDiscussed: []insights.TrendingEntry{{Symbol: "NVDA", PostCount: 4, Label: "bullish"}},
	}}
	_, trending := newSentimentSources(store)
	res, err := trending(context.Background())
	if err != nil || store.trendingLimit != 10 || res.AsOfDate != asOf || len(res.MostDiscussed) != 1 {
		t.Fatalf("res = %+v, err = %v, limit = %d", res, err, store.trendingLimit)
	}
}
