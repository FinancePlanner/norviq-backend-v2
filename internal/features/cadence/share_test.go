package cadence_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/cadence"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// shareMarket stubs company profiles and quotes.
type shareMarket struct {
	mu       sync.Mutex
	profiles map[string][2]string // symbol: name, currency
	quotes   map[string]float64
	asked    int // quote requests
	fail     bool
	slow     bool // quotes never come
}

func (m *shareMarket) Profile(_ context.Context, symbol string) (marketdata.CompanyProfileResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.profiles[symbol]
	if !ok || m.fail {
		return marketdata.CompanyProfileResponse{}, errors.New("no profile")
	}
	return marketdata.CompanyProfileResponse{Name: &p[0], Currency: &p[1]}, nil
}

func (m *shareMarket) QuoteBatch(ctx context.Context, symbols []string) (marketdata.QuoteBatchResponse, error) {
	if m.slow {
		<-ctx.Done()
		return marketdata.QuoteBatchResponse{}, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked++
	if m.fail {
		return marketdata.QuoteBatchResponse{}, errors.New("no quotes")
	}
	var out marketdata.QuoteBatchResponse
	for _, s := range symbols {
		if price, ok := m.quotes[s]; ok {
			out.Quotes = append(out.Quotes, marketdata.QuoteResponse{Symbol: s, CurrentPrice: price, Currency: "USD", Timestamp: float64(routesNow.Unix())})
		}
	}
	return out, nil
}

func shareApp(t *testing.T, m *shareMarket) *testutil.App {
	t.Helper()
	t.Setenv("CADENCE_ENABLED", "true")
	t.Setenv("FX_VALUATION_ENABLED", "true")
	return testutil.NewApp(t, []server.Feature{cadence.Feature{Now: func() time.Time { return routesNow }, Profiles: m, Quotes: m}})
}

func newShareMarket() *shareMarket {
	return &shareMarket{
		profiles: map[string][2]string{"AAPL": {"Apple Inc.", "USD"}, "MSFT": {"Microsoft Corporation", "USD"}},
		quotes:   map[string]float64{"AAPL": 2, "MSFT": 2},
	}
}

func seedShare(t *testing.T, app *testutil.App) {
	t.Helper()
	seedMonthly(t, app, "M")
	seed(t, app,
		seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 210, zone: "x3", confirmed: true},
		seedRow{symbol: "AAPL", tf: "M", periodEnd: monthEndOf(2026, time.November), closeV: 212.5, zone: "x2"},
		seedRow{symbol: "MSFT", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 400, zone: "extended", confirmed: true},
		seedRow{symbol: "NEWCO", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 9, zone: "insufficient", confirmed: true},
	)
	mustExec(t, app, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ('AAPL', '2026-11-13', 1, 1, 1, 1, 1, 'USD', 'test'), ('MSFT', '2026-11-13', 1, 1, 1, 1, 1, 'USD', 'test')`)
}

type shareSet struct {
	Items []struct {
		Symbol, Zone, AsOf string
		Name               *string
		Lines              []cadence.ShareLineDTO
	}
	Skipped []cadence.ShareSkippedDTO
}

func getSet(t *testing.T, app *testutil.App, token, query string) shareSet {
	t.Helper()
	r := app.Do("GET", "/v1/cadence/share?"+query, token, nil)
	if r.Status != 200 {
		t.Fatalf("%s: status %d: %s", query, r.Status, r.Body)
	}
	if cc := r.Header.Get("Cache-Control"); cc != "private, no-store" {
		t.Errorf("Cache-Control %q", cc)
	}
	var out shareSet
	r.JSON(t, &out)
	return out
}

func postText(lines []cadence.ShareLineDTO, private bool) string {
	var out []string
	for _, l := range lines {
		if private || !l.Private {
			out = append(out, l.Text)
		}
	}
	return strings.ReplaceAll(strings.Join(out, "\n"), "\u00a0", " ")
}

func TestShareSet(t *testing.T) {
	app := shareApp(t, newShareMarket())
	me := app.CreateUser(uuid.NewString() + "@example.com")
	tok := app.Token(me)
	seedShare(t, app)
	hold(t, app, me, "AAPL")
	hold(t, app, me, "AAPL") // a second lot of one share at 1
	set := getSet(t, app, tok, "symbols=msft,AAPL,,aapl,NEWCO,GONE")
	if len(set.Items) != 2 || set.Items[0].Symbol != "MSFT" || set.Items[1].Symbol != "AAPL" {
		t.Fatalf("items %+v", set.Items)
	}
	if fmt.Sprint(set.Skipped) != "[{NEWCO unranked} {GONE pending}]" {
		t.Errorf("skipped %v", set.Skipped)
	}
	apple := set.Items[1]
	if apple.Zone != "x2" || apple.AsOf != "2026-11-29" || apple.Name == nil || *apple.Name != "Apple Inc." {
		t.Errorf("the forming reading leads: %+v", apple)
	}
	const public = `Apple Inc. $AAPL
Cadence zone: 2x (monthly)
Price: $212.50, 29 Nov 2026
A little low against its own price trend. Lower than 82% of the last 15 years.
Not financial advice. norviq.org`
	if got := postText(apple.Lines, false); got != public {
		t.Errorf("post:\n%s\nwant\n%s", got, public)
	}
	if got := postText(apple.Lines, true); !strings.Contains(got, "2026\nAmount invested: $2.00\nPortfolio share: 100%\nAverage price: $1.00\nA little") {
		t.Errorf("post with the position:\n%s", got)
	}
	// Watched or merely looked up: nothing about money.
	if a, b := postText(set.Items[0].Lines, true), postText(set.Items[0].Lines, false); a != b {
		t.Errorf("a stock not held has position lines:\n%s", a)
	}
	if got := postText(getSet(t, app, tok, "symbols=AAPL&lang=pt-PT").Items[0].Lines, true); !strings.Contains(got, "Zona Cadence: 2x (mensal)\nPreço: 212,50 US$, 29 nov 2026\nValor investido: 2,00 US$") {
		t.Errorf("pt-PT:\n%s", got)
	}
}

func TestShareWithoutProfilesOrQuotes(t *testing.T) {
	m := newShareMarket()
	m.fail = true
	app := shareApp(t, m)
	me := app.CreateUser(uuid.NewString() + "@example.com")
	seedShare(t, app)
	hold(t, app, me, "AAPL")
	it := getSet(t, app, app.Token(me), "symbols=AAPL").Items[0]
	got := postText(it.Lines, true)
	// The stored closes carry their currency, and the cost needs no quote.
	if it.Name != nil || !strings.HasPrefix(got, "$AAPL\n") || !strings.Contains(got, "Price: $212.50, ") || !strings.Contains(got, "Amount invested: $1.00\n") {
		t.Errorf("without a profile:\n%s", got)
	}
	if strings.Contains(got, "share:") {
		t.Errorf("a share without a quote:\n%s", got)
	}
}

// A share class is a US listing: the currency its company reports in does not
// take the dollar sign away.
func TestShareClassOfForeignReporterIsDollars(t *testing.T) {
	m := newShareMarket()
	m.profiles["HEI.A"] = [2]string{"Class A Co.", "EUR"}
	app := shareApp(t, m)
	tok := app.Token(app.CreateUser(uuid.NewString() + "@example.com"))
	seed(t, app, seedRow{symbol: "HEI.A", tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 70, zone: "x3", confirmed: true})
	mustExec(t, app, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
		VALUES ('HEI.A', '2026-10-30', 70, 70, 70, 70, 70, 'USD', 'finnhub')`)
	items := getSet(t, app, tok, "symbols=HEI.A").Items
	if got := postText(items[0].Lines, true); !strings.Contains(got, "Price: $70.00, ") {
		t.Errorf("share class:\n%s", got)
	}
}

// Finnhub's pence closes are stored under "GBP", Yahoo's are pounds.
func TestSharePenceIsNotPounds(t *testing.T) {
	app := shareApp(t, newShareMarket())
	tok := app.Token(app.CreateUser(uuid.NewString() + "@example.com"))
	for symbol, provider := range map[string]string{"VOD.L": "finnhub", "BP.L": "yahoo"} {
		seed(t, app, seedRow{symbol: symbol, tf: "M", periodEnd: monthEndOf(2026, time.October), closeV: 70, zone: "x3", confirmed: true})
		mustExec(t, app, `INSERT INTO market_price_bars (instrument_key, date, open, high, low, close, adjusted_close, currency, provider)
			VALUES ($1, '2026-10-30', 70, 70, 70, 70, 70, 'GBP', $2)`, symbol, provider)
	}
	items := getSet(t, app, tok, "symbols=VOD.L,BP.L").Items
	if got := postText(items[0].Lines, true); !strings.Contains(got, "Price: 70.00, ") {
		t.Errorf("pence:\n%s", got)
	}
	if got := postText(items[1].Lines, true); !strings.Contains(got, "Price: £70.00, ") {
		t.Errorf("pounds:\n%s", got)
	}
}

// Slow quotes cost the portfolio share, not the post.
func TestShareDoesNotWaitForSlowQuotes(t *testing.T) {
	m := newShareMarket()
	m.slow = true
	app := shareApp(t, m)
	me := app.CreateUser(uuid.NewString() + "@example.com")
	seedShare(t, app)
	hold(t, app, me, "AAPL")
	start := time.Now()
	got := postText(getSet(t, app, app.Token(me), "symbols=AAPL").Items[0].Lines, true)
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("took %s", took)
	}
	if !strings.Contains(got, "Amount invested: $1.00\nAverage price: ") {
		t.Errorf("post:\n%s", got)
	}
}

// Nothing the user holds is in the set: no quotes are worth waiting for.
func TestShareAsksNoQuotesForOtherStocks(t *testing.T) {
	m := newShareMarket()
	app := shareApp(t, m)
	me := app.CreateUser(uuid.NewString() + "@example.com")
	seedShare(t, app)
	hold(t, app, me, "MSFT")
	getSet(t, app, app.Token(me), "symbols=AAPL")
	if m.asked != 0 {
		t.Errorf("%d quote requests", m.asked)
	}
}

func TestShareLimitsAndScopes(t *testing.T) {
	app := shareApp(t, newShareMarket())
	me := app.CreateUser(uuid.NewString() + "@example.com")
	tok := app.Token(me)
	seedShare(t, app)
	hold(t, app, me, "AAPL")
	eleven := "A,B,C,D,E,F,G,H,I,J,K"
	for path, want := range map[string]int{
		"/share":                   400,
		"/share?symbols=,":         400,
		"/share?symbols=" + eleven: 400,
		"/share?symbols=" + strings.Repeat("A", 40): 400,
		"/share/overview":                        400,
		"/share/overview?symbols=" + eleven:      400,
		"/share/overview?symbols=AAPL&shape=x":   400,
		"/share/overview?symbols=GONE":           404,
		"/share/stocks/AAPL?shape=square":        400,
		"/share/stocks/GONE":                     404,
		"/share/stocks/NEWCO":                    404,
		"/share/stocks/%00":                      400,
		"/share?symbols=AAPL,%00":                400,
		"/zones/%00":                             400,
		"/share/stocks/aapl":                     200,
		"/share/overview?symbols=MSFT,AAPL,GONE": 200,
	} {
		if r := app.Do("GET", "/v1/cadence"+path, tok, nil); r.Status != want {
			t.Errorf("%s = %d, want %d: %.200s", path, r.Status, want, r.Body)
		}
		if r := app.Do("GET", "/v1/cadence"+path, "", nil); r.Status != 401 {
			t.Errorf("%s signed out = %d", path, r.Status)
		}
	}

	pat := func(scopes ...string) string {
		token := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
		mustExec(t, app, `INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
			VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`, uuid.New(), me, auth.SHA256Hex(token), scopes)
		return token
	}
	other := pat(string(auth.ScopePortfolioRead))
	for _, path := range []string{"/share?symbols=AAPL", "/share/stocks/AAPL", "/share/overview?symbols=AAPL"} {
		if r := app.Do("GET", "/v1/cadence"+path, other, nil); r.Status != 403 {
			t.Errorf("%s without market:read = %d", path, r.Status)
		}
	}
	// market:read alone gets the post, without what the user holds.
	lines := getSet(t, app, pat(string(auth.ScopeMarketRead)), "symbols=AAPL").Items[0].Lines
	if a, b := postText(lines, true), postText(lines, false); a != b {
		t.Errorf("a token without portfolio:read sees the position:\n%s", a)
	}
}

func TestShareImages(t *testing.T) {
	app := shareApp(t, newShareMarket())
	me, other := app.CreateUser(uuid.NewString()+"@example.com"), app.CreateUser(uuid.NewString()+"@example.com")
	seedShare(t, app)
	mustExec(t, app, `INSERT INTO stock_valuations (id, user_id, symbol, bear_low, bear_high, base_low, base_high, bull_low, bull_high, created_at)
		VALUES ($1, $2, 'aapl', 100, 120, 130, 150, 160, 200, now())`, uuid.New(), me)
	etags := map[string]string{}
	for path, size := range map[string][2]int{
		"/share/stocks/AAPL":                                          {1600, 900},
		"/share/stocks/AAPL?shape=portrait":                           {1080, 1350},
		"/share/stocks/AAPL?lang=pt-PT":                               {1600, 900},
		"/share/overview?symbols=AAPL,MSFT":                           {1600, 900},
		"/share/overview?symbols=MSFT,AAPL":                           {1600, 900},
		"/share/overview?symbols=AAPL,MSFT&shape=portrait&lang=pt-PT": {1080, 1350},
	} {
		r := app.Do("GET", "/v1/cadence"+path, app.Token(me), nil)
		if r.Status != 200 || r.Header.Get("Content-Type") != "image/png" || r.Header.Get("Cache-Control") != "private, no-cache" {
			t.Fatalf("%s: %d %v", path, r.Status, r.Header)
		}
		img, err := png.Decode(bytes.NewReader(r.Body))
		if err != nil || img.Bounds().Dx() != size[0] || img.Bounds().Dy() != size[1] {
			t.Errorf("%s: %v %v", path, img, err)
		}
		if was, ok := etags[r.Header.Get("ETag")]; ok {
			t.Errorf("%s and %s share an ETag", path, was)
		}
		etags[r.Header.Get("ETag")] = path
	}
	// A user whose bull case holds the stock at Steady gets another picture.
	mine := app.Do("GET", "/v1/cadence/share/stocks/AAPL", app.Token(me), nil)
	theirs := app.Do("GET", "/v1/cadence/share/stocks/AAPL", app.Token(other), nil)
	if mine.Header.Get("ETag") == theirs.Header.Get("ETag") || bytes.Equal(mine.Body, theirs.Body) {
		t.Error("two different readings share one image")
	}
	if cd := mine.Header.Get("Content-Disposition"); cd != `inline; filename="norviq-cadence-aapl.png"` {
		t.Errorf("file name %q", cd)
	}
}

// An image the client already has is not drawn or sent again.
func TestShareImageNotModified(t *testing.T) {
	app := shareApp(t, newShareMarket())
	tok := app.Token(app.CreateUser(uuid.NewString() + "@example.com"))
	seedShare(t, app)
	const path = "/v1/cadence/share/stocks/AAPL"
	etag := app.Do("GET", path, tok, nil).Header.Get("ETag")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, app.Server.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("If-None-Match", etag)
	resp, err := app.Server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusNotModified || len(body) != 0 || resp.Header.Get("ETag") != etag {
		t.Errorf("status %d, %d bytes, ETag %q", resp.StatusCode, len(body), resp.Header.Get("ETag"))
	}
}
