package marketshare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/filings"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/redis/go-redis/v9"
)

// firm is one company of the fake sources.
type firm struct {
	report  filings.Company
	quote   marketdata.QuoteResponse
	profile marketdata.CompanyProfileResponse
	basics  marketdata.BasicFinancialsResponse
}

type fakeFirms struct {
	firms  map[string]*firm
	asked  atomic.Int32 // questions to the market data provider
	broken error
	logos  atomic.Int32 // logos read
}

func (f *fakeFirms) Annualized(_ context.Context, symbol string) (filings.Company, error) {
	c, ok := f.firms[symbol]
	if !ok {
		return filings.Company{}, filings.ErrNotCovered
	}
	return c.report, nil
}

func (f *fakeFirms) Quote(_ context.Context, symbol string) (marketdata.QuoteResponse, error) {
	f.asked.Add(1)
	return f.firms[symbol].quote, f.broken
}

func (f *fakeFirms) Profile(_ context.Context, symbol string) (marketdata.CompanyProfileResponse, error) {
	return f.firms[symbol].profile, nil
}

func (f *fakeFirms) BasicFinancials(_ context.Context, symbol string) (marketdata.BasicFinancialsResponse, error) {
	return f.firms[symbol].basics, nil
}

func ptr[T any](v T) *T { return &v }

// newFirm is a company whose sources agree. Amounts are in billions of dollars.
func newFirm(t *testing.T, name string, value, revenue, net float64) *firm {
	t.Helper()
	metric := map[string]marketdata.MetricValue{
		"marketCapitalization": marketdata.NumberValue(value * 1e3),
		"psTTM":                marketdata.NumberValue(value / revenue),
		"forwardPE":            marketdata.NumberValue(20),
	}
	if net > 0 {
		metric["peTTM"] = marketdata.NumberValue(value / net)
	}
	return &firm{
		report: filings.Company{
			End:             "2026-09-30",
			Filed:           "2026-12-20",
			Revenue:         []filings.Amount{{Tag: filings.TagRevenues, Value: revenue * 1e9}},
			NetIncome:       []filings.Amount{{Tag: "NetIncomeLoss", Value: net * 1e9}},
			OperatingIncome: ptr(net * 1.2e9),
		},
		quote: marketdata.QuoteResponse{CurrentPrice: 100, PreviousClose: ptr(99.0), Timestamp: float64(ny(t, "2026-12-28 16:00").Unix())},
		profile: marketdata.CompanyProfileResponse{
			Name: ptr(name), Currency: ptr("USD"), FinnhubIndustry: ptr("Technology"),
			ShareOutstanding: ptr(value * 10), MarketCapitalization: ptr(value * 1e3),
			Logo: ptr("https://static2.finnhub.io/" + name + ".png"),
		},
		basics: marketdata.BasicFinancialsResponse{Metric: metric},
	}
}

func day(t *testing.T) time.Time { return ny(t, "2026-12-28 18:00") }

func threeFirms(t *testing.T) *fakeFirms {
	return &fakeFirms{firms: map[string]*firm{
		"AAA": newFirm(t, "Alpha Corp", 3360, 361.81, 226.26), "BBB": newFirm(t, "Beta & Co", 18.7, 6.48, -2.97), "CC.B": newFirm(t, "Gamma Inc", 826.4, 203.15, 65.98),
	}}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int, body []byte) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}
}

func pngOf(w, h int) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)))
	return b.Bytes()
}

// countingRedis counts the requests of every limit, as the real script does.
type countingRedis struct {
	*testutil.MemRedis
	mu   sync.Mutex
	seen map[string]int64
}

func (c *countingRedis) EvalSha(ctx context.Context, _ string, keys []string, _ ...any) *redis.Cmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen[keys[0]]++
	cmd := redis.NewCmd(ctx)
	cmd.SetVal(c.seen[keys[0]])
	return cmd
}

func comparisonApp(t *testing.T, f *fakeFirms, mutate ...func(*server.Deps)) *testutil.App {
	t.Helper()
	return testutil.NewApp(t, []server.Feature{Feature{
		Prices: &fakePrices{}, Companies: f, Reports: f,
		LogoTransport: transport(func(*http.Request) (*http.Response, error) {
			f.logos.Add(1)
			return answer(200, pngOf(64, 64)), nil
		}),
		Now: func() time.Time { return ny(t, "2026-12-28 18:00") },
	}}, mutate...)
}

func TestComparisonImage(t *testing.T) {
	f := threeFirms(t)
	app := comparisonApp(t, f)
	token := app.Token(app.CreateUser("compare@example.com"))
	seen := map[string]bool{}
	for path, file := range map[string]string{
		"symbols=AAA,BBB":                 "norviq-aaa-bbb-2026-12-28.png",
		"symbols=BBB,AAA":                 "norviq-bbb-aaa-2026-12-28.png",
		"symbols=AAA,BBB&lang=pt-PT":      "norviq-aaa-bbb-2026-12-28.png",
		"symbols=aaa,%20bbb,cc-b&lang=en": "norviq-aaa-bbb-ccb-2026-12-28.png",
	} {
		path = "/v1/market/share/comparison?" + path
		r := get(t, app, path, token, "")
		if r.status != http.StatusOK || !bytes.HasPrefix(r.body, pngMagic) || r.header.Get("Cache-Control") != "private, max-age=300" {
			t.Fatalf("%s: %d %s", path, r.status, r.body[:min(200, len(r.body))])
		}
		if got := r.header.Get("Content-Disposition"); got != `inline; filename="`+file+`"` {
			t.Errorf("%s: %s", path, got)
		}
		etag := r.header.Get("ETag")
		if etag == "" || seen[etag] {
			t.Errorf("%s: ETag %q is missing or shared", path, etag)
		}
		seen[etag] = true
		if again := get(t, app, path, token, etag); again.status != http.StatusNotModified {
			t.Errorf("%s again: %d", path, again.status)
		}
	}
}

func TestComparisonRefusals(t *testing.T) {
	f := threeFirms(t)
	euro := newFirm(t, "Euro", 10, 5, 1)
	euro.profile.Currency = ptr("EUR")
	f.firms["EUR"] = euro
	app := comparisonApp(t, f)
	token := app.Token(app.CreateUser("compare-refused@example.com"))
	check := func(token, query string, status int, code, symbol string) {
		t.Helper()
		r := get(t, app, "/v1/market/share/comparison"+query, token, "")
		var e struct {
			Error struct {
				Code    string            `json:"code"`
				Details map[string]string `json:"details"`
			} `json:"error"`
			Code    string            `json:"code"`
			Details map[string]string `json:"details"`
		}
		_ = json.Unmarshal(r.body, &e)
		if r.status != status || e.Code+e.Error.Code != code || e.Details["symbol"]+e.Error.Details["symbol"] != symbol || r.header.Get("ETag") != "" {
			t.Errorf("%s: %d %s", query, r.status, r.body)
		}
	}
	check("", "?symbols=AAA,BBB", http.StatusUnauthorized, "unauthorized", "")
	check(token, "", http.StatusBadRequest, "comparison_symbols", "")
	check(token, "?symbols=AAA,ZZZ", http.StatusUnprocessableEntity, "comparison_not_covered", "ZZZ")
	check(token, "?symbols=AAA,EUR", http.StatusUnprocessableEntity, "comparison_not_covered", "EUR")
	f.firms["BBB"].quote.Timestamp -= 24 * 3600
	check(token, "?symbols=AAA,BBB", http.StatusBadGateway, "internal_server_error", "")
	f.broken = errors.New("the provider is down")
	check(token, "?symbols=AAA,BBB", http.StatusBadGateway, "internal_server_error", "")
}

func TestComparisonRateLimit(t *testing.T) {
	app := comparisonApp(t, threeFirms(t), func(d *server.Deps) {
		d.Limiter.Redis = &countingRedis{MemRedis: testutil.NewMemRedis(), seen: map[string]int64{}}
	})
	token := app.Token(app.CreateUser("compare-often@example.com"))
	for i := range 11 {
		want := http.StatusOK
		if i == 10 {
			want = http.StatusTooManyRequests
		}
		if r := get(t, app, "/v1/market/share/comparison?symbols=AAA,BBB", token, ""); r.status != want {
			t.Fatalf("request %d: %d, want %d", i+1, r.status, want)
		}
	}
}

func TestParseSymbols(t *testing.T) {
	//nolint:gocritic // the spaces are what is tested
	for raw, want := range map[string]string{
		"NVDA,AMD": "NVDA AMD", " nvda , brk-b,GOOGL": "NVDA BRK.B GOOGL", "A,B,": "A B",
		"": "", "NVDA": "", "A,B,C,D": "", "NVDA,nvda": "", "BRK.B,BRK-B": "", "NVDA,../etc": "", "NVDA,A\"B": "", "NVDA,TOOLONGX": "",
		"NVDA,\nAMD\r": "NVDA AMD", strings.Repeat("A,", 60): "",
	} {
		got, err := parseSymbols(raw)
		if strings.Join(got, " ") != want || (err == nil) != (want != "") {
			t.Errorf("%q: %v %v, want %q", raw, got, err, want)
		}
		if e, ok := errors.AsType[*httpx.Error](err); err != nil && (!ok || e.Status != 400 || e.Code != "comparison_symbols") {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestCompanyFigures(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*firm)
		ok     bool
	}{
		"sources agree":           {func(*firm) {}, true},
		"not in dollars":          {func(f *firm) { f.profile.Currency = ptr("TWD") }, false},
		"no currency":             {func(f *firm) { f.profile.Currency = nil }, false},
		"no share count":          {func(f *firm) { f.profile.ShareOutstanding = nil }, false},
		"shares of another class": {func(f *firm) { *f.profile.ShareOutstanding /= 1500 }, false},
		"a blank name":            {func(f *firm) { f.profile.Name = ptr(" ") }, false},
		"no price":                {func(f *firm) { f.quote.CurrentPrice = 0 }, false},
		// The profile is from before today's jump.
		"a jump today":       {func(f *firm) { f.quote.CurrentPrice = 125 }, true},
		"revenue in doubt":   {func(f *firm) { f.report.Revenue[0].Value *= 1.2 }, false},
		"net income unclear": {func(f *firm) { f.report.NetIncome[0].Value *= 0.8 }, false},
		// The provider has not read the newest report yet.
		"the provider is a quarter behind": {func(f *firm) {
			f.report.Revenue[0] = filings.Amount{Tag: filings.TagRevenues, Value: 440e9, Before: ptr(361.81e9)}
		}, true},
		"the provider stays a quarter behind": {func(f *firm) {
			f.report.Filed = "2026-11-20"
			f.report.Revenue[0] = filings.Amount{Tag: filings.TagRevenues, Value: 440e9, Before: ptr(361.81e9)}
		}, false},
		"no ratios": {func(f *firm) { f.basics.Metric = nil }, false},
		// The profile is older than yesterday's jump, the financials are not.
		"a jump yesterday": {func(f *firm) {
			f.quote.CurrentPrice, f.quote.PreviousClose = 125, ptr(124.0)
			*f.profile.MarketCapitalization /= 1.25
			*f.profile.ShareOutstanding /= 1.25
		}, true},
		"a small split, likewise":                   {func(f *firm) { f.quote.CurrentPrice, f.quote.PreviousClose = 100/1.5, ptr(100.0) }, false},
		"a split, with yesterday's price as it was": {func(f *firm) { f.quote.CurrentPrice, f.quote.PreviousClose = 10, ptr(100.0) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := threeFirms(t)
			c.change(f.firms["AAA"])
			got, err := companyFigures(t.Context(), "AAA", f, f, day(t))
			_, refused := errors.AsType[*errNotCovered](err)
			if (err == nil) != c.ok || refused == c.ok {
				t.Errorf("%+v %v", got, err)
			}
		})
	}

	f := threeFirms(t)
	got, err := companyFigures(t.Context(), "AAA", f, f, day(t))
	if err != nil || got.name != "Alpha" || got.marketValue != 3360e9 || got.revenue != 361.81e9 || *got.forwardPE != 20 {
		t.Errorf("%+v %v", got, err)
	}
	// Berkshire's share count is of its A shares.
	brk := newFirm(t, "Berkshire Hathaway Inc", 1250, 395, 77)
	*brk.profile.ShareOutstanding /= 1500
	f.firms["BRK.B"] = brk
	if got, err := companyFigures(t.Context(), "BRK.B", f, f, day(t)); err != nil || got.marketValue != 1250e9 {
		t.Errorf("BRK.B: %+v %v", got, err)
	}
	// Losses ahead have no multiple: a negative one would look the cheapest.
	f.firms["AAA"].basics.Metric["forwardPE"] = marketdata.NumberValue(-8)
	if got, _ = companyFigures(t.Context(), "AAA", f, f, day(t)); got.forwardPE != nil {
		t.Errorf("forward P/E %v", *got.forwardPE)
	}
	// An unknown company costs the provider nothing.
	f.asked.Store(0)
	if _, err = companyFigures(t.Context(), "ZZZ", f, f, day(t)); err == nil || f.asked.Load() != 0 {
		t.Errorf("%v after %d questions", err, f.asked.Load())
	}
}

func TestPickRevenue(t *testing.T) {
	const contracts = "RevenueFromContractWithCustomerExcludingAssessedTax"
	a := func(tag string, v float64) filings.Amount { return filings.Amount{Tag: tag, Value: v} }
	before := func(tag string, v, b float64) filings.Amount { return filings.Amount{Tag: tag, Value: v, Before: &b} }
	const finance = "Financial Services"
	for name, c := range map[string]struct {
		amounts   []filings.Amount
		reference float64
		industry  string
		fresh     bool
		want      float64 // 0: refused
	}{
		"the total, not the contracts": {[]filings.Amount{a(filings.TagRevenues, 395), a(contracts, 270)}, 395, finance, false, 395},
		"only contracts, and they fit": {[]filings.Amount{a(contracts, 45.9)}, 45.9, finance, false, 45.9},
		"only a part":                  {[]filings.Amount{a(contracts, 10)}, 92, "Banking", false, 0},
		"a bank's own total":           {[]filings.Amount{a(contracts, 43.9), a(filings.TagNetOfInterest, 77.6)}, 82.7, finance, false, 77.6},
		"a broker before interest":     {[]filings.Amount{a(filings.TagRevenues, 27.1)}, 30.5, finance, false, 27.1},
		"a broker above the provider":  {[]filings.Amount{a(filings.TagRevenues, 34)}, 30.5, finance, false, 0},
		"a bank above the provider":    {[]filings.Amount{a(filings.TagNetOfInterest, 500)}, 100, "Banking", false, 0},
		"a bank far below it":          {[]filings.Amount{a(filings.TagRevenues, 1)}, 100, "Banking", false, 0},
		"others may not be below":      {[]filings.Amount{a(filings.TagRevenues, 27.1)}, 30.5, "Utilities", false, 0},
		"no reference":                 {[]filings.Amount{a(filings.TagRevenues, 9)}, 0, "", false, 0},
		"no sales yet":                 {[]filings.Amount{a(filings.TagRevenues, 0)}, 0, "", false, 0},
		// The older figure of a part does not beat the newest total.
		"the newest figure first": {[]filings.Amount{before(filings.TagRevenues, 97, 104), before(contracts, 88, 99)}, 99, "", true, 97},
		// A part may be as large now as the whole was a quarter earlier.
		"nor a part":        {[]filings.Amount{before(filings.TagRevenues, 120, 100), before(contracts, 100, 84)}, 100, "", true, 120},
		"a quarter behind":  {[]filings.Amount{before(filings.TagRevenues, 120, 100)}, 100, "", true, 120},
		"but not for long":  {[]filings.Amount{before(filings.TagRevenues, 120, 100)}, 100, "", false, 0},
		"nor by any amount": {[]filings.Amount{before(filings.TagRevenues, 300, 100)}, 100, "", true, 0},
	} {
		if got, ok := pickRevenue(c.amounts, c.reference, c.industry, c.fresh); ok != (c.want != 0) || ok && got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, ok, c.want)
		}
	}
}

func TestPickNetIncome(t *testing.T) {
	const own = "NetIncomeLoss"
	for name, c := range map[string]struct {
		amounts   []filings.Amount
		reference float64
		fresh     bool
		want      float64 // 0: refused
	}{
		"the shareholders' part":                       {[]filings.Amount{{Tag: own, Value: 3.56}, {Tag: filings.TagProfitLoss, Value: 6.86}}, 3.5, false, 3.56},
		"a quarter behind, not the other owners' part": {[]filings.Amount{{Tag: own, Value: 80, Before: ptr(90.0)}, {Tag: filings.TagProfitLoss, Value: 88, Before: ptr(99.0)}}, 90, true, 80},
		"a loss":                            {[]filings.Amount{{Tag: own, Value: -3}}, 0, false, -3},
		"a loss with other owners' part":    {[]filings.Amount{{Tag: filings.TagProfitLoss, Value: -3}}, 0, false, 0},
		"a profit the provider knows not":   {[]filings.Amount{{Tag: own, Value: 40, Before: ptr(38.0)}}, 0, true, 0},
		"a first profit":                    {[]filings.Amount{{Tag: own, Value: 4, Before: ptr(-2.0)}}, 0, true, 4},
		"a first loss":                      {[]filings.Amount{{Tag: own, Value: -4, Before: ptr(2.0)}}, 2, true, -4},
		"a first loss, long after a report": {[]filings.Amount{{Tag: own, Value: -4, Before: ptr(2.0)}}, 2, false, 0},
	} {
		if got, ok := pickNetIncome(c.amounts, c.reference, c.fresh); ok != (c.want != 0) || ok && got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, ok, c.want)
		}
	}
}

func TestCompare(t *testing.T) {
	for name, c := range map[string]struct {
		values []*float64
		higher bool
		want   string // B best, W worst, . plain
	}{
		"higher is better":  {[]*float64{ptr(3.0), ptr(1.0), ptr(2.0)}, true, "BW."},
		"lower is better":   {[]*float64{ptr(3.0), ptr(1.0), ptr(2.0)}, false, "WB."},
		"a gap":             {[]*float64{ptr(3.0), nil, ptr(2.0)}, true, "B.W"},
		"one value":         {[]*float64{ptr(3.0), nil, nil}, true, "..."},
		"none":              {[]*float64{nil, nil}, true, ".."},
		"prints the same":   {[]*float64{ptr(3.01), ptr(3.02)}, true, ".."},
		"two share the top": {[]*float64{ptr(3.01), ptr(3.02), ptr(1.0)}, true, "BBW"},
		"both lose":         {[]*float64{ptr(-3.0), ptr(-1.0)}, true, "WB"},
	} {
		got := ""
		for _, cell := range compare(c.values, c.higher, func(v float64) string { return wordsEN.decimal(v, 1) }) {
			got += map[export.ComparisonTone]string{export.TonePlain: ".", export.ToneBest: "B", export.ToneWorst: "W"}[cell.Tone]
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestDollars(t *testing.T) {
	for v, want := range map[float64][2]string{
		3.36e12: {"$3.36T", "$3 360 mil M"}, 361.81e9: {"$361.81B", "$361,81 mil M"}, -2.97e9: {"−$2.97B", "−$2,97 mil M"},
		412.5e6: {"$412.50M", "$412,50 M"}, 999.996e6: {"$1.00B", "$1,00 mil M"}, 999.996e9: {"$1.00T", "$1 000 mil M"},
		999.99e9: {"$999.99B", "$999,99 mil M"},
	} {
		if en, pt := wordsEN.dollars(v), wordsPT.dollars(v); en != want[0] || pt != want[1] {
			t.Errorf("%v: %q %q, want %q", v, en, pt, want)
		}
	}
	for v, want := range map[float64]string{14.52: "14,5×", 0.117: "0,12×", 0.996: "1,0×"} {
		if got := wordsPT.multiple(v); got != want {
			t.Errorf("%v: %s, want %s", v, got, want)
		}
	}
}

func TestPricedSession(t *testing.T) {
	for name, c := range map[string]struct {
		prices []string
		now    string
		want   string
	}{
		"after the close":            {[]string{"2026-12-28 16:00", "2026-12-28 15:59"}, "2026-12-28 18:00", "Close of 28 December 2026"},
		"next morning":               {[]string{"2026-12-28 16:00", "2026-12-28 16:00"}, "2026-12-29 08:00", "Close of 28 December 2026"},
		"during the day, the oldest": {[]string{"2026-12-28 14:05", "2026-12-28 14:03"}, "2026-12-28 14:06", "28 December 2026, 14:03 New York, market open"},
		"an old price is no close":   {[]string{"2026-12-28 16:00", "2026-12-28 11:00"}, "2026-12-28 18:00", "28 December 2026, 11:00 New York"},
		"different days":             {[]string{"2026-12-28 16:00", "2026-12-24 13:00"}, "2026-12-28 18:00", ""},
		"both old, as in an outage":  {[]string{"2026-12-21 16:00", "2026-12-21 16:00"}, "2026-12-28 11:00", ""},
		"yesterday's, before trades": {[]string{"2026-12-24 13:00", "2026-12-24 13:00"}, "2026-12-28 09:31", "Close of 24 December 2026"},
	} {
		var columns []figures
		for _, p := range c.prices {
			columns = append(columns, figures{pricedAt: ny(t, p)})
		}
		s, err := pricedSession(columns, ny(t, c.now))
		got := ""
		if err == nil {
			got = s.dateLine(wordsEN)
		}
		if got != c.want {
			t.Errorf("%s: %q %v, want %q", name, got, err, c.want)
		}
	}
}

// Every text of a comparison is there, fits whole, ends with the disclaimer
// and tells nobody to trade.
func TestComparisonTexts(t *testing.T) {
	trade := regexp.MustCompile(`(?i)\b(buy|sell|compr\w+|vend\w+)\b`)
	f := threeFirms(t)
	for lang, disclaimer := range map[string]string{"en": "Not financial advice.", "pt-PT": "Não é aconselhamento financeiro."} {
		for _, symbols := range [][]string{{"AAA", "BBB"}, {"AAA", "BBB", "CC.B"}} {
			var columns []figures
			for _, s := range symbols {
				c, err := companyFigures(t.Context(), s, f, f, day(t))
				if err != nil {
					t.Fatal(err)
				}
				columns = append(columns, c)
			}
			s, err := pricedSession(columns, ny(t, "2026-12-28 18:00"))
			if err != nil {
				t.Fatal(err)
			}
			m := buildComparison(columns, make([][]byte, len(columns)), s, lang)
			rec := &textSpy{PNGSurface: export.NewPNGSurface(1080, 1350)}
			export.DrawMarket(rec, m)
			drawn := strings.Join(rec.texts, " ")
			want := []string{m.Title, m.Date, m.Note}
			for _, c := range m.Comparison.Companies {
				want = append(want, c.Name, c.Value, c.ValueLabel, c.Initial)
			}
			for _, g := range m.Comparison.Groups {
				want = append(want, append(slices.Clone(g.Details), g.Title)...)
				for _, r := range g.Rows {
					want = append(want, r.Label)
					if r.Detail != "" {
						want = append(want, r.Detail)
					}
					for _, c := range r.Cells {
						want = append(want, c.Text)
					}
				}
			}
			for _, text := range want {
				if text == "" || !strings.Contains(drawn, text) {
					t.Errorf("%s %v: %q is not drawn whole", lang, symbols, text)
				}
				if trade.MatchString(text) {
					t.Errorf("%s: %q tells people to trade", lang, text)
				}
			}
			if !strings.HasSuffix(m.Note, disclaimer) {
				t.Errorf("%s: %q", lang, m.Note)
			}
		}
	}
}

func TestShortName(t *testing.T) {
	for name, want := range map[string]string{
		"NVIDIA Corp": "NVIDIA", "JPMorgan Chase & Co": "JPMorgan Chase", "Amazon.com, Inc.": "Amazon.com", "The Coca-Cola Co": "Coca-Cola", "The": "The", "Co": "Co", "Visa Inc": "Visa", "Anthropic, PBC": "Anthropic",
	} {
		if got := shortName(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// memCache is a cache for one goroutine.
type memCache map[string][]byte

func (c memCache) Get(_ context.Context, key string, v any) bool {
	b, ok := c[key]
	return ok && json.Unmarshal(b, v) == nil
}

func (c memCache) Set(_ context.Context, key string, v any, _ int) { c[key], _ = json.Marshal(v) }

func TestLogos(t *testing.T) {
	good := pngOf(64, 64)
	const address = "https://static2.finnhub.io/a.png"
	for name, c := range map[string]struct {
		address string
		answer  func(*http.Request) (*http.Response, error)
		ok      bool
		calls   int
	}{
		"a logo":        {address, func(*http.Request) (*http.Response, error) { return answer(200, good), nil }, true, 1},
		"none":          {"", nil, false, 0},
		"another host":  {"https://169.254.169.254/latest", nil, false, 0},
		"a look-alike":  {"https://static2.finnhub.io.example.com/a.png", nil, false, 0},
		"a port":        {"https://static2.finnhub.io:8443/a.png", nil, false, 0},
		"not encrypted": {"http://static2.finnhub.io/a.png", nil, false, 0},
		"missing":       {address, func(*http.Request) (*http.Response, error) { return answer(404, nil), nil }, false, 1},
		"not an image":  {address, func(*http.Request) (*http.Response, error) { return answer(200, []byte("<svg/>")), nil }, false, 1},
		"too many bytes": {address, func(*http.Request) (*http.Response, error) {
			return answer(200, append(slices.Clone(good), make([]byte, logoMaxBytes)...)), nil
		}, false, 1},
		"too many pixels": {address, func(*http.Request) (*http.Response, error) { return answer(200, pngOf(1025, 2)), nil }, false, 1},
		"network trouble": {address, func(*http.Request) (*http.Response, error) { return nil, errors.New("no route") }, false, 1},
		"sent on elsewhere": {address, func(*http.Request) (*http.Response, error) {
			r := answer(302, nil)
			r.Header.Set("Location", "https://example.com/a.png")
			return r, nil
		}, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			l := newLogos(transport(func(r *http.Request) (*http.Response, error) {
				if calls++; c.answer == nil {
					t.Fatalf("asked for %s", r.URL)
				}
				return c.answer(r)
			}), memCache{}, slog.New(slog.DiscardHandler))
			for range 2 {
				if got := l.get(t.Context(), c.address); (len(got) > 0) != c.ok {
					t.Errorf("%d bytes", len(got))
				}
			}
			if calls != c.calls {
				t.Errorf("asked %d times, want %d", calls, c.calls)
			}
		})
	}
}
