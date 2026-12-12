package market

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/newsprovider"
	"norviq-api/internal/store/marketnewsdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// memArchive is an in-memory marketnewsdb.Querier.
type memArchive struct {
	rows []marketnewsdb.MarketNewsArchive
}

func (m *memArchive) ArchivedNews(_ context.Context, a marketnewsdb.ArchivedNewsParams) ([]marketnewsdb.MarketNewsArchive, error) {
	var out []marketnewsdb.MarketNewsArchive
	for i := range m.rows {
		if m.rows[i].Symbol == a.Symbol && len(out) < int(a.Lim) {
			out = append(out, m.rows[i])
		}
	}
	return out, nil
}

func (m *memArchive) FindArchiveByHeadline(context.Context, marketnewsdb.FindArchiveByHeadlineParams) ([]marketnewsdb.MarketNewsArchive, error) {
	return nil, nil
}

func (m *memArchive) FindArchiveByURL(context.Context, marketnewsdb.FindArchiveByURLParams) (marketnewsdb.MarketNewsArchive, error) {
	return marketnewsdb.MarketNewsArchive{}, pgx.ErrNoRows
}

func (m *memArchive) InsertArchiveNews(_ context.Context, a marketnewsdb.InsertArchiveNewsParams) error {
	m.rows = append(m.rows, marketnewsdb.MarketNewsArchive{
		ID: a.ID, Provider: a.Provider, Symbol: a.Symbol, Headline: a.Headline, Url: a.Url,
		PublishedAt: a.PublishedAt, FetchedAt: a.FetchedAt, CreatedAt: a.Now,
	})
	return nil
}

func (m *memArchive) UpdateArchiveNews(context.Context, marketnewsdb.UpdateArchiveNewsParams) error {
	return nil
}

type stubGeneral struct {
	items []newsprovider.Item
	err   error
	calls int
}

func (s *stubGeneral) Name() string { return "finnhub" }
func (s *stubGeneral) Fetch(context.Context, []string) ([]newsprovider.Item, error) {
	return nil, nil
}

func (s *stubGeneral) FetchGeneral(context.Context) ([]newsprovider.Item, error) {
	s.calls++
	return s.items, s.err
}

func generalItem(headline string) newsprovider.Item {
	u := "https://example.com/" + headline
	return newsprovider.Item{Symbol: "GENERAL", Headline: headline, URL: &u, PublishedAt: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
}

// fmpNews is an FMP stub for /stable/news/general-latest that counts hits.
func fmpNews(t *testing.T) (*marketdata.FMP, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"title":"From FMP","url":"https://example.com/fmp","publishedDate":"2026-12-12 09:00:00","site":"fmp"}]`))
	}))
	t.Cleanup(srv.Close)
	return &marketdata.FMP{BaseURL: srv.URL, APIKey: "test", Client: srv.Client(), Logger: slog.New(slog.DiscardHandler)}, &hits
}

func newGeneralArchive(p newsprovider.Provider, fmp *marketdata.FMP, q *memArchive) *NewsArchive {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	a := &NewsArchive{Q: q, FMP: fmp, TTL: 900, Default: 50, Max: 200, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}
	if p != nil {
		a.Provider = p
	}
	return a
}

func TestGeneralNewsAsksTheChainBeforeFMP(t *testing.T) {
	fmp, hits := fmpNews(t)
	p := &stubGeneral{items: []newsprovider.Item{generalItem("a"), generalItem("b")}}
	out, err := newGeneralArchive(p, fmp, &memArchive{}).GeneralNews(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || p.calls != 1 || hits.Load() != 0 {
		t.Fatalf("got %d stories, chain calls %d, FMP hits %d", len(out), p.calls, hits.Load())
	}
}

func TestGeneralNewsFallsBackToFMP(t *testing.T) {
	for name, p := range map[string]*stubGeneral{
		"chain error": {err: errors.New("finnhub 429")},
		"chain empty": {items: []newsprovider.Item{{Symbol: "AAPL", Headline: "not general"}}},
	} {
		t.Run(name, func(t *testing.T) {
			fmp, hits := fmpNews(t)
			out, err := newGeneralArchive(p, fmp, &memArchive{}).GeneralNews(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if hits.Load() != 1 || len(out) != 1 || out[0].Title != "From FMP" {
				t.Fatalf("FMP hits %d, stories %+v", hits.Load(), out)
			}
		})
	}
}

func TestGeneralNewsFreshArchiveCallsNothing(t *testing.T) {
	fmp, hits := fmpNews(t)
	u := "https://example.com/x"
	q := &memArchive{rows: []marketnewsdb.MarketNewsArchive{{
		ID: uuid.New(), Provider: "finnhub", Symbol: "GENERAL", Headline: "x", Url: &u,
		FetchedAt: time.Date(2026, 12, 12, 9, 55, 0, 0, time.UTC),
	}}}
	p := &stubGeneral{}
	if _, err := newGeneralArchive(p, fmp, q).GeneralNews(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if p.calls != 0 || hits.Load() != 0 {
		t.Fatalf("chain calls %d, FMP hits %d", p.calls, hits.Load())
	}
}

func TestGeneralNewsErrorsOnlyWhenChainFailsAndArchiveEmpty(t *testing.T) {
	if _, err := newGeneralArchive(&stubGeneral{err: errors.New("down")}, nil, &memArchive{}).GeneralNews(context.Background(), nil); err == nil {
		t.Fatal("failed chain, no FMP, empty archive must error")
	}
	if out, err := newGeneralArchive(nil, nil, &memArchive{}).GeneralNews(context.Background(), nil); err != nil || len(out) != 0 {
		t.Fatalf("nothing configured: %v %v", out, err)
	}
}
