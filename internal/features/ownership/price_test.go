package ownership

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/datameta"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"

	"github.com/redis/go-redis/v9"
)

// yahooStub answers every chart request with status, or with bars.
type yahooStub struct {
	mu        sync.Mutex
	status    int
	currency  any // USD if nil, "" for none
	bars      []yahooBar
	requests  []*url.URL
	onRequest func(*http.Request)
}

type yahooBar struct {
	date  string
	close float64
}

func (y *yahooStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.requests = append(y.requests, r.URL)
	if y.onRequest != nil {
		y.onRequest(r)
	}
	if y.status != http.StatusOK {
		w.WriteHeader(y.status)
		return
	}
	meta := map[string]any{"symbol": path.Base(r.URL.Path), "exchangeTimezoneName": "America/New_York", "dataGranularity": "1d"}
	switch y.currency {
	case nil:
		meta["currency"] = "USD"
	case "":
	default:
		meta["currency"] = y.currency
	}
	times, closes := []int64{}, []float64{}
	for _, b := range y.bars {
		times, closes = append(times, day(b.date).Add(14*time.Hour+30*time.Minute).Unix()), append(closes, b.close)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"chart": map[string]any{"result": []any{map[string]any{
		"meta": meta, "timestamp": times, "indicators": map[string]any{"quote": []any{map[string]any{"close": closes}}},
	}}}})
}

func (y *yahooStub) set(status int, currency any, bars ...yahooBar) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.status, y.currency, y.bars = status, currency, bars
}

func (y *yahooStub) count() int {
	y.mu.Lock()
	defer y.mu.Unlock()
	return len(y.requests)
}

// memRedis has the two commands the price cache uses, and remembers how long
// each value was to live.
type memRedis struct {
	redis.UniversalClient
	mu     sync.Mutex
	values map[string]string
	ttl    map[string]time.Duration
}

func newMemRedis() *memRedis {
	return &memRedis{values: map[string]string{}, ttl: map[string]time.Duration{}}
}

func (m *memRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	cmd := redis.NewStringCmd(ctx)
	if v, ok := m.values[key]; ok {
		cmd.SetVal(v)
	} else {
		cmd.SetErr(redis.Nil)
	}
	return cmd
}

func (m *memRedis) SetEx(ctx context.Context, key string, value any, ttl time.Duration) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if raw, ok := value.([]byte); ok {
		m.values[key] = string(raw)
	}
	m.ttl[key] = ttl
	return redis.NewStatusCmd(ctx)
}

// lifetimes are the stored keys with their time to live.
func (m *memRedis) lifetimes() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k, d := range m.ttl {
		out = append(out, k+" "+d.String())
	}
	return strings.Join(out, ", ")
}

func TestPrice(t *testing.T) {
	a := newAPI(t)
	s := two("BRK.B", 1067983, 1000, 100, 200)
	seedImport(t, a.Deps.DB, []string{q2, q3}, s)
	a.yahoo.set(200, nil, yahooBar{"2026-09-25", 90}, yahooBar{"2026-09-29", 100}, yahooBar{"2026-10-01", 110}, yahooBar{"2026-11-30", 77.6})
	for range 2 {
		got := a.stock("BRK.B")
		if got.Insight != "added_price_fell" || got.Price == nil {
			t.Fatalf("%+v", got)
		}
		p := *got.Price
		if p.AtPeriodEnd != 100 || p.Latest != 77.6 || p.ChangePercent != -22.4 {
			t.Errorf("%+v", p)
		}
		if m := p.Meta; m.Source != "Yahoo Finance" || m.AsOf != "2026-11-30" || m.Cadence != datameta.Daily || !m.UpdatedAt.Equal(today) || m.Stale {
			t.Errorf("meta = %+v", m)
		}
	}
	if n := a.yahoo.count(); n != 1 {
		t.Fatalf("asked Yahoo %d times", n)
	}
	u := a.yahoo.requests[0]
	if q := u.Query(); path.Base(u.Path) != "BRK-B" || q.Get("period1") != strconv.FormatInt(day("2026-09-20").Unix(), 10) || q.Get("period2") != strconv.FormatInt(today.Unix(), 10) {
		t.Errorf("asked for %s", u)
	}
	if got := a.redis.lifetimes(); got != "ownership:price:v1:BRK.B:2026-09-30 1h0m0s" {
		t.Errorf("cached %s", got)
	}
}

// Ownership is shown without a price, and Yahoo is left alone for a while.
func TestPriceFailureKeepsOwnership(t *testing.T) {
	bars := []yahooBar{{"2026-09-30", 100}, {"2026-11-30", 80}}
	for name, c := range map[string]struct {
		status   int
		currency any
		bars     []yahooBar
	}{
		"down":                     {status: 500},
		"unknown symbol":           {status: 404},
		"no bars":                  {status: 200},
		"another currency":         {status: 200, currency: "CAD", bars: bars},
		"no currency":              {status: 200, currency: "", bars: bars},
		"listed after the quarter": {status: 200, bars: bars[1:]},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAPI(t)
			seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
			a.yahoo.set(c.status, c.currency, c.bars...)
			for range 2 {
				var got stockDTO
				body := a.get(stockPath+"BETA", &got)
				if got.Institutions == nil || strings.Contains(body, `"price"`) || strings.Contains(body, `"insight"`) {
					t.Errorf("%s", body)
				}
			}
			if n := a.yahoo.count(); n != 1 {
				t.Errorf("asked Yahoo %d times", n)
			}
			if got := a.redis.lifetimes(); got != "ownership:price:v1:BETA:2026-09-30 5m0s" {
				t.Errorf("cached %s", got)
			}
		})
	}
}

func TestPriceWithoutRedis(t *testing.T) {
	a := newAPI(t, func(d *server.Deps) { d.Redis = nil })
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	a.yahoo.set(200, nil, yahooBar{"2026-09-30", 100}, yahooBar{"2026-11-30", 80})
	for range 2 {
		if a.stock("BETA").Price == nil {
			t.Error("no price")
		}
	}
	if n := a.yahoo.count(); n != 2 {
		t.Errorf("asked Yahoo %d times", n)
	}
}

// A 10:1 split in October. The filings say $200 a share; Yahoo's whole series
// is in shares of after the split, so the stock rose 10% and did not fall 89%.
func TestPriceSurvivesSplit(t *testing.T) {
	a := newAPI(t)
	s := beta()
	s.quarters[1].price = 200
	seedImport(t, a.Deps.DB, []string{q2, q3}, s)
	a.yahoo.set(200, nil, yahooBar{"2026-09-30", 20}, yahooBar{"2026-11-30", 22})
	got := a.stock("BETA")
	if p := got.Price; p == nil || p.AtPeriodEnd != 20 || p.Latest != 22 || p.ChangePercent != 10 {
		t.Errorf("%+v", p)
	}
	if n := a.yahoo.count(); n != 1 {
		t.Errorf("asked Yahoo %d times", n)
	}
}

// A stock that stopped trading keeps its last close, marked as old.
func TestPriceOfAStoppedStock(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	a.yahoo.set(200, nil, yahooBar{"2026-09-30", 20}, yahooBar{"2026-11-23", 22})
	if p := a.stock("BETA").Price; p == nil || !p.Meta.Stale {
		t.Errorf("%+v", p)
	}
}

// silent never answers.
type silent struct{}

func (silent) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// On a fake clock: ownership does not wait longer than 5 seconds for Yahoo.
func TestPriceGivesUpAfterFiveSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stored := newMemRedis()
		p := &prices{
			chart: yahoochart.New("https://yahoo.test/", &http.Client{Transport: silent{}}, nil),
			cache: cache.New(stored, "ownership", nil), now: time.Now, log: slog.New(slog.DiscardHandler),
		}
		start := time.Now()
		if got := p.since(t.Context(), "BETA", day(q3)); got != nil {
			t.Errorf("%+v", got)
		}
		if waited := time.Since(start); waited != 5*time.Second {
			t.Errorf("waited %s", waited)
		}
		if got := stored.lifetimes(); got != "ownership:price:v1:BETA:2026-09-30 5m0s" {
			t.Errorf("cached %s", got)
		}
	})
}

// A caller that went away says nothing about Yahoo, so nothing is cached.
func TestPriceOfACanceledRequest(t *testing.T) {
	a := newAPI(t)
	seedImport(t, a.Deps.DB, []string{q2, q3}, beta())
	ctx, cancel := context.WithCancel(context.Background())
	a.yahoo.onRequest = func(r *http.Request) {
		cancel()
		<-r.Context().Done() // the feature gave up too
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Server.URL+stockPath+"BETA", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if resp, err := a.Server.Client().Do(req); err == nil {
		_ = resp.Body.Close()
	}
	a.Server.Close() // waits for the handler
	if n := a.yahoo.count(); n != 1 {
		t.Errorf("asked Yahoo %d times", n)
	}
	if got := a.redis.lifetimes(); got != "" {
		t.Errorf("cached %s", got)
	}
}
