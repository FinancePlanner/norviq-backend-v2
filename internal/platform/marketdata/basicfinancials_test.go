package marketdata

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"

	"norviq-api/internal/platform/cache"
	"norviq-api/internal/store/marketdatadb"
)

// slowProvider answers BasicFinancials once release is closed.
type slowProvider struct {
	Disabled
	asked   chan struct{}
	release chan struct{}
}

func (p *slowProvider) BasicFinancials(ctx context.Context, symbol string) (*BasicFinancials, error) {
	close(p.asked) // a second fetch would panic
	select {
	case <-p.release:
		if symbol == "PANIC" {
			panic("bad data")
		}
		return &BasicFinancials{Symbol: symbol}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type emptyStore struct{ marketdatadb.Querier }

func (emptyStore) GetBasicFinancialsCache(context.Context, marketdatadb.GetBasicFinancialsCacheParams) (marketdatadb.GetBasicFinancialsCacheRow, error) {
	return marketdatadb.GetBasicFinancialsCacheRow{}, pgx.ErrNoRows
}

func (emptyStore) UpsertBasicFinancialsCache(context.Context, marketdatadb.UpsertBasicFinancialsCacheParams) (string, error) {
	return "", nil
}

// The caller that started a fetch may leave at once, and the one that waits
// for the same company still gets its answer.
func TestBasicFinancialsOutliveTheirCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &slowProvider{asked: make(chan struct{}), release: make(chan struct{})}
		s := &Service{Provider: p, Q: emptyStore{}, Cache: cache.New(nil, "test", nil)}
		ctx, leave := context.WithCancel(t.Context())
		first, second := make(chan error), make(chan error)
		go func() { _, err := s.BasicFinancials(ctx, "NVDA"); first <- err }()
		<-p.asked
		go func() { _, err := s.BasicFinancials(t.Context(), "NVDA"); second <- err }()
		synctest.Wait() // both are waiting
		leave()
		if err := <-first; err == nil {
			t.Error("the caller that left got an answer")
		}
		close(p.release)
		if err := <-second; err != nil {
			t.Error(err)
		}
	})
}

func TestBasicFinancialsPanicIsAnError(t *testing.T) {
	p := &slowProvider{asked: make(chan struct{}), release: make(chan struct{})}
	close(p.release)
	s := &Service{Provider: p, Q: emptyStore{}, Cache: cache.New(nil, "test", nil)}
	if _, err := s.BasicFinancials(t.Context(), "PANIC"); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}
