package filings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/platform/edgar"
)

type memCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (c *memCache) Get(_ context.Context, key string, v any) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.m[key]
	return ok && json.Unmarshal(b, v) == nil
}

func (c *memCache) Set(_ context.Context, key string, v any, _ int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key], _ = json.Marshal(v)
}

type sec struct {
	lists, files atomic.Int32
	// fail answers a file request itself and says so.
	fail func(w http.ResponseWriter, n int32) bool
}

const tickerList = `{"0":{"cik_str":1045810,"ticker":"NVDA","title":"NVIDIA CORP"},"1":{"cik_str":19617,"ticker":"JPM","title":"JPM"},
"2":{"cik_str":7,"ticker":"SPY","title":"A fund"},"3":{"cik_str":19617,"ticker":"JPM-B","title":"JPM"}}`

func newClient(t *testing.T, s *sec) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "tickers.json") {
			s.lists.Add(1)
			_, _ = w.Write([]byte(tickerList))
			return
		}
		n := s.files.Add(1)
		if s.fail != nil && s.fail(w, n) {
			return
		}
		b, err := os.ReadFile("testdata/" + path.Base(r.URL.Path))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return New(Settings{
		SEC:        edgar.New(edgar.Settings{HTTP: srv.Client(), MinGap: time.Millisecond, RetryWait: time.Millisecond}),
		Cache:      &memCache{m: map[string][]byte{}},
		TickersURL: srv.URL + "/tickers.json", FactsURL: srv.URL + "/facts",
		Now: func() time.Time { return at("2026-12-30") },
	})
}

// The amounts are those of the companies' own reports.
func TestAnnualizedRealCompanies(t *testing.T) {
	c := newClient(t, &sec{})
	nvda, err := c.Annualized(t.Context(), "nvda")
	if err != nil {
		t.Fatal(err)
	}
	if nvda.End != "2026-10-25" || billions(nvda.Revenue[0].Value) != 361.81 || billions(nvda.NetIncome[0].Value) != 226.26 ||
		nvda.OperatingIncome == nil || billions(*nvda.OperatingIncome) != 239.09 {
		t.Errorf("%+v", nvda)
	}
	jpm, err := c.Annualized(t.Context(), "JPM.B")
	if err != nil {
		t.Fatal(err)
	}
	if len(jpm.Revenue) != 1 || jpm.Revenue[0].Tag != TagNetOfInterest || billions(jpm.Revenue[0].Value) != 203.15 ||
		billions(jpm.NetIncome[0].Value) != 65.98 || jpm.OperatingIncome != nil {
		t.Errorf("%+v", jpm)
	}
}

func TestAnnualizedReadsOnce(t *testing.T) {
	s := &sec{}
	c := newClient(t, s)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := c.Annualized(t.Context(), "NVDA"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := c.Annualized(t.Context(), "NVDA"); err != nil {
		t.Error(err)
	}
	// A company without figures is remembered too, and an unknown one is
	// refused from the list alone.
	for range 2 {
		for _, symbol := range []string{"SPY", "NOPE"} {
			if _, err := c.Annualized(t.Context(), symbol); !errors.Is(err, ErrNotCovered) {
				t.Errorf("%s: %v", symbol, err)
			}
		}
	}
	if s.lists.Load() != 1 || s.files.Load() != 2 {
		t.Errorf("%d lists and %d files read, want 1 and 2", s.lists.Load(), s.files.Load())
	}
}

// A connection that breaks off half way is asked again, and the first half
// leaves nothing behind.
func TestAnnualizedAfterBrokenDownload(t *testing.T) {
	c := newClient(t, &sec{fail: func(w http.ResponseWriter, n int32) bool {
		if n > 1 {
			return false
		}
		w.Header().Set("Content-Length", "100000")
		_, _ = w.Write([]byte(`{"facts":{"us-gaap":{"NetIncomeLoss":{"units":{"USD":[{"start":"2026-01-26","end":"2026-12-25","val":1,"form":"10-Q","filed":"2026-12-26"}]}},"Rev`))
		return true
	}})
	got, err := c.Annualized(t.Context(), "NVDA")
	if err != nil || got.End != "2026-10-25" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestAnnualizedFailureIsNotKept(t *testing.T) {
	broken := true
	c := newClient(t, &sec{fail: func(w http.ResponseWriter, _ int32) bool {
		if broken {
			_, _ = w.Write([]byte(`<html>try later</html>`))
		}
		return broken
	}})
	if _, err := c.Annualized(t.Context(), "NVDA"); err == nil || errors.Is(err, ErrNotCovered) {
		t.Errorf("a broken file: %v", err)
	}
	broken = false
	if _, err := c.Annualized(t.Context(), "NVDA"); err != nil {
		t.Errorf("afterwards: %v", err)
	}
}

// One caller giving up does not stop the work for the others.
func TestAnnualizedCallerLeaves(t *testing.T) {
	reached, release := make(chan struct{}), make(chan struct{})
	s := &sec{fail: func(http.ResponseWriter, int32) bool { close(reached); <-release; return false }}
	c := newClient(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error)
	go func() { _, err := c.Annualized(ctx, "NVDA"); left <- err }()
	<-reached
	cancel()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Errorf("the one who left: %v", err)
	}
	close(release)
	if _, err := c.Annualized(t.Context(), "NVDA"); err != nil {
		t.Error(err)
	}
	if s.files.Load() != 1 {
		t.Errorf("%d files read", s.files.Load())
	}
}
