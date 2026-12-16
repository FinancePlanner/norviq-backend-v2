package insights

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/server"
	"norviq-api/internal/testutil"
)

const finnhubTestKey = "finnhub-secret"

// finnhubStub answers /company-news. codes lists the statuses a symbol gets,
// in order; once they run out (or for a symbol without any) it gets 200 and
// one article.
type finnhubStub struct {
	mu         sync.Mutex
	codes      map[string][]int
	retryAfter string
	body       map[string]string // symbol -> 200 body replacing the article
	asked      []string
	onAsk      func(symbol string)
}

func (s *finnhubStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	symbol := r.URL.Query().Get("symbol")
	s.mu.Lock()
	s.asked = append(s.asked, symbol)
	code := http.StatusOK
	if left := s.codes[symbol]; len(left) > 0 {
		code, s.codes[symbol] = left[0], left[1:]
	}
	body, custom := s.body[symbol]
	onAsk := s.onAsk
	s.mu.Unlock()
	if onAsk != nil {
		onAsk(symbol)
	}
	if code != http.StatusOK {
		if s.retryAfter != "" {
			w.Header().Set("Retry-After", s.retryAfter)
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, "token "+r.Header.Get("X-Finnhub-Token")+" refused")
		return
	}
	if !custom {
		body = `[{"datetime":1790000000,"headline":"News on ` + symbol + `","url":"https://n.test/` + symbol + `"}]`
	}
	_, _ = io.WriteString(w, body)
}

func (s *finnhubStub) calls() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.asked, ",")
}

func newFinnhub(t *testing.T, s *finnhubStub) *FinnhubNews {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return &FinnhubNews{BaseURL: srv.URL, APIKey: finnhubTestKey, HTTP: srv.Client()}
}

func symbolsOf(items []newsItem) string {
	out := make([]string, 0, len(items))
	for i := range items {
		out = append(out, items[i].Symbol)
	}
	return strings.Join(out, ",")
}

func TestFinnhubFetchKeepsWhatItGot(t *testing.T) {
	for _, c := range []struct {
		name    string
		codes   map[string][]int
		body    map[string]string
		symbols []string
		items   string
		failed  string
		calls   string
		status  string // what the first failure names
		stops   bool
	}{
		{name: "429 then 200 keeps every symbol", codes: map[string][]int{"BBB": {429}}, items: "AAA,BBB,CCC", calls: "AAA,BBB,BBB,CCC"},
		{name: "each symbol gets its own retry", codes: map[string][]int{"AAA": {429}, "CCC": {429}}, items: "AAA,BBB,CCC", calls: "AAA,AAA,BBB,CCC,CCC"},
		{name: "429 twice keeps earlier symbols and stops", codes: map[string][]int{"BBB": {429, 429}}, items: "AAA", failed: "BBB,CCC", calls: "AAA,BBB,BBB", status: "429"},
		{name: "retry refused for another reason goes on", codes: map[string][]int{"BBB": {429, 403}}, items: "AAA,CCC", failed: "BBB", calls: "AAA,BBB,BBB,CCC", status: "403"},
		{name: "403 skips only that symbol", codes: map[string][]int{"BBB": {403}}, items: "AAA,CCC", failed: "BBB", calls: "AAA,BBB,CCC", status: "403"},
		{name: "404 skips only that symbol", codes: map[string][]int{"AAA": {404}}, items: "BBB,CCC", failed: "AAA", calls: "AAA,BBB,CCC", status: "404"},
		{name: "500 skips only that symbol", codes: map[string][]int{"CCC": {500}}, items: "AAA,BBB", failed: "CCC", calls: "AAA,BBB,CCC", status: "500"},
		{name: "undecodable body skips only that symbol", body: map[string]string{"BBB": "<html>"}, items: "AAA,CCC", failed: "BBB", calls: "AAA,BBB,CCC", status: "decode"},
		{name: "every symbol failed", codes: map[string][]int{"AAA": {403}, "BBB": {500}, "CCC": {500}}, failed: "AAA,BBB,CCC", calls: "AAA,BBB,CCC", status: "403"},
		{name: "401 stops", codes: map[string][]int{"BBB": {401}}, items: "AAA", failed: "BBB,CCC", calls: "AAA,BBB", status: "Check FINNHUB_API_KEY", stops: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			stub := &finnhubStub{codes: c.codes, body: c.body}
			got, err := newFinnhub(t, stub).Fetch(context.Background(), []string{"ccc", "AAA", " bbb ", "AAA"})
			if (err != nil) != c.stops {
				t.Fatalf("err = %v", err)
			}
			if symbolsOf(got.Items) != c.items || strings.Join(got.Failed, ",") != c.failed || stub.calls() != c.calls {
				t.Fatalf("items %q failed %v calls %s", symbolsOf(got.Items), got.Failed, stub.calls())
			}
			if (got.FirstErr != nil) != (c.failed != "") {
				t.Fatalf("first error = %v", got.FirstErr)
			}
			if got.FirstErr != nil && (!strings.Contains(got.FirstErr.Error(), c.status) || strings.Contains(got.FirstErr.Error(), finnhubTestKey)) {
				t.Fatalf("first error = %v", got.FirstErr)
			}
		})
	}
}

// A transport failure is one symbol's, and so is a client timeout, which
// wraps context.DeadlineExceeded while the caller's context is still live.
func TestFinnhubTransportErrorSkipsOnlyThatSymbol(t *testing.T) {
	stub := &finnhubStub{}
	f := newFinnhub(t, stub)
	next := f.HTTP.Transport
	f.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("symbol") == "BBB" {
			return nil, fmt.Errorf("client timeout: %w", context.DeadlineExceeded)
		}
		return next.RoundTrip(r)
	})}
	got, err := f.Fetch(context.Background(), []string{"AAA", "BBB", "CCC"})
	if err != nil || symbolsOf(got.Items) != "AAA,CCC" || strings.Join(got.Failed, ",") != "BBB" || got.FirstErr == nil {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestFinnhubStalledSymbolFailsOnlyThatSymbol(t *testing.T) {
	release := make(chan struct{})
	stub := &finnhubStub{onAsk: func(symbol string) {
		if symbol == "BBB" {
			<-release
		}
	}}
	f := newFinnhub(t, stub)
	// Cleanups run last-in first-out: the stalled handler is let go before
	// the server waits for it to close.
	t.Cleanup(func() { close(release) })
	f.RequestTimeout = 50 * time.Millisecond

	start := time.Now()
	got, err := f.Fetch(context.Background(), []string{"AAA", "BBB", "CCC"})
	if err != nil || symbolsOf(got.Items) != "AAA,CCC" || strings.Join(got.Failed, ",") != "BBB" {
		t.Fatalf("%+v %v", got, err)
	}
	if !errors.Is(got.FirstErr, context.DeadlineExceeded) {
		t.Fatalf("FirstErr = %v, want a deadline", got.FirstErr)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("fetch took %v; the stalled symbol held it", elapsed)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFinnhubMissingKeyStops(t *testing.T) {
	stub := &finnhubStub{}
	f := newFinnhub(t, stub)
	f.APIKey = " "
	got, err := f.Fetch(context.Background(), []string{"AAA", "BBB"})
	if err == nil || strings.Join(got.Failed, ",") != "AAA,BBB" || stub.calls() != "" {
		t.Fatalf("%+v %v calls %s", got, err, stub.calls())
	}
}

// One symbol is the on-demand path: a 429 is an answer, not a wait.
func TestFinnhubSingleSymbol429DoesNotWait(t *testing.T) {
	stub := &finnhubStub{codes: map[string][]int{"AAA": {429}}, retryAfter: "30"}
	f := newFinnhub(t, stub)
	f.RetryWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := f.Fetch(ctx, []string{"aaa"})
	if err != nil || strings.Join(got.Failed, ",") != "AAA" || stub.calls() != "AAA" {
		t.Fatalf("%+v %v calls %s", got, err, stub.calls())
	}
}

func TestFinnhubRetryWait(t *testing.T) {
	for _, c := range []struct {
		header   string
		fallback time.Duration
		want     time.Duration
	}{
		{"", 30 * time.Second, 30 * time.Second},
		{"7", 30 * time.Second, 7 * time.Second},
		{" 7 ", 30 * time.Second, 7 * time.Second},
		{"0", 30 * time.Second, 30 * time.Second},
		{"-5", 30 * time.Second, 30 * time.Second},
		{"soon", 30 * time.Second, 30 * time.Second},
		{"Sun, 13 Dec 2026 05:35:00 GMT", 30 * time.Second, 30 * time.Second},
		{"3600", 30 * time.Second, 60 * time.Second},
		{"9000000000000", 30 * time.Second, 60 * time.Second},
		{"", time.Hour, 60 * time.Second},
		{"", 0, 0},
	} {
		if got := finnhubRetryWait(c.header, c.fallback); got != c.want {
			t.Errorf("finnhubRetryWait(%q, %s) = %s, want %s", c.header, c.fallback, got, c.want)
		}
	}
}

// The job calls Fetch once per chunk, so the spacing belongs to the client.
// The pinned Now must not drive it.
func TestFinnhubPacingHoldsAcrossFetches(t *testing.T) {
	const interval = 40 * time.Millisecond
	stub := &finnhubStub{codes: map[string][]int{"BBB": {429}}}
	f := newFinnhub(t, stub)
	f.MinInterval = interval
	f.Now = func() time.Time { return time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC) }

	start := time.Now()
	for _, chunk := range [][]string{{"AAA", "BBB"}, {"CCC", "DDD"}} {
		if _, err := f.Fetch(context.Background(), chunk); err != nil {
			t.Fatal(err)
		}
	}
	if stub.calls() != "AAA,BBB,BBB,CCC,DDD" {
		t.Fatalf("calls %s", stub.calls())
	}
	if took := time.Since(start); took < 4*interval {
		t.Fatalf("5 requests started within %s", took)
	}

	start = time.Now()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() { _, _ = f.Fetch(context.Background(), []string{fmt.Sprintf("S%d", i)}) })
	}
	wg.Wait()
	if took := time.Since(start); took < 3*interval {
		t.Fatalf("4 concurrent requests started within %s", took)
	}
}

func TestFinnhubCancelDuringPacingWait(t *testing.T) {
	stub := &finnhubStub{}
	f := newFinnhub(t, stub)
	f.MinInterval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub.onAsk = func(string) { time.AfterFunc(200*time.Millisecond, cancel) }

	// Another caller waits for the same slot; its wait must not hold this one.
	otherCtx, stopOther := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stopOther()

	start := time.Now()
	wg.Go(func() {
		for stub.calls() == "" && otherCtx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		_, _ = f.Fetch(otherCtx, []string{"ZZZ"})
	})
	got, err := f.Fetch(ctx, []string{"AAA", "BBB", "CCC"})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
	if symbolsOf(got.Items) != "AAA" || strings.Join(got.Failed, ",") != "BBB,CCC" || stub.calls() != "AAA" {
		t.Fatalf("%+v calls %s", got, stub.calls())
	}
}

func TestFinnhubCancelDuring429Wait(t *testing.T) {
	stub := &finnhubStub{codes: map[string][]int{"AAA": {429}}, retryAfter: "60"}
	f := newFinnhub(t, stub)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub.onAsk = func(string) { time.AfterFunc(100*time.Millisecond, cancel) }
	start := time.Now()
	got, err := f.Fetch(ctx, []string{"AAA", "BBB"})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
	if strings.Join(got.Failed, ",") != "AAA,BBB" || stub.calls() != "AAA" {
		t.Fatalf("%+v calls %s", got, stub.calls())
	}
}

func TestMakeProviderPacesFinnhub(t *testing.T) {
	key := finnhubTestKey
	p := MakeProvider(&server.Deps{Logger: slog.New(slog.DiscardHandler)}, Settings{FinnhubAPIKey: &key}, nil, NewCooldownRegistry(time.Hour), time.Now)
	d, ok := p.(DirectProvider)
	if !ok || d.News == nil {
		t.Fatalf("provider %T", p)
	}
	if d.News.MinInterval != 1200*time.Millisecond || d.News.RetryWait != 30*time.Second {
		t.Fatalf("interval %s retry wait %s", d.News.MinInterval, d.News.RetryWait)
	}
}

// logBuffer is a slog destination tests can read while a run writes to it.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// lines returns the logged lines that contain s.
func (l *logBuffer) lines(s string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

func TestDirectMarksFailedNewsAndLogsOnce(t *testing.T) {
	logs := &logBuffer{}
	stub := &finnhubStub{codes: map[string][]int{"AAA": {403}, "CCC": {500}}}
	d := DirectProvider{News: newFinnhub(t, stub), Logger: slog.New(slog.NewTextHandler(logs, nil))}

	got := d.fetchSymbolPosts(context.Background(), []string{"AAA", "BBB", "CCC"}, []string{SourceNews}, 100)
	if len(got) != 3 || !got[0].NewsFailed || got[1].NewsFailed || !got[2].NewsFailed || len(got[1].Posts) != 1 {
		t.Fatalf("%+v", got)
	}
	warned := logs.lines("news failed")
	if len(warned) != 1 || !strings.Contains(warned[0], "failed=2 of=3") || !strings.Contains(warned[0], "403") {
		t.Fatalf("log %v", warned)
	}
	if len(logs.lines(finnhubTestKey)) != 0 {
		t.Fatal("the API key reached the log")
	}

	// Nothing failed because nothing was asked.
	if got = d.fetchSymbolPosts(context.Background(), []string{"AAA"}, []string{SourceX}, 100); len(got) != 0 {
		t.Fatalf("%+v", got)
	}

	// A rejected key fails every symbol and says why.
	stub.codes = map[string][]int{"AAA": {401}}
	got = d.fetchSymbolPosts(context.Background(), []string{"AAA", "BBB"}, []string{SourceNews}, 100)
	if len(got) != 2 || !got[0].NewsFailed || !got[1].NewsFailed || len(logs.lines("Check FINNHUB_API_KEY")) != 1 {
		t.Fatalf("%+v %v", got, logs.lines("news failed"))
	}
}

// The merge rebuilds the batches, so it has to carry the failure, and drop it
// when another provider served news for the symbol.
func TestFallbackSymbolPostsCarriesNewsFailure(t *testing.T) {
	stub := &finnhubStub{codes: map[string][]int{"AAA": {403}, "BBB": {403}}}
	direct := DirectProvider{News: newFinnhub(t, stub), Logger: slog.New(slog.DiscardHandler)}
	backup := srcStub{label: "Backup", sources: []string{SourceNews}, have: map[string]map[string]int{"BBB": {SourceNews: 1}}}
	chain := mergeChain(direct, backup)

	got, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA", "BBB", "CCC"}, []string{SourceNews}, 7, 100, time.Now)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if !got[0].NewsFailed || got[1].NewsFailed || got[2].NewsFailed {
		t.Fatalf("news failed: %v %v %v", got[0].NewsFailed, got[1].NewsFailed, got[2].NewsFailed)
	}
}

func TestAggregationLogsNewsFailures(t *testing.T) {
	logs := &logBuffer{}
	stub := &finnhubStub{}
	direct := DirectProvider{News: newFinnhub(t, stub), Logger: slog.New(slog.DiscardHandler)}
	chain := mergeChain(xOnly{calls: new(int)}, direct)
	app := testutil.NewApp(t, []server.Feature{Feature{Options: &Options{Settings: testSettings(), Provider: chain, Quotes: stubQuotes{}, NoThemes: true}}},
		func(d *server.Deps) { d.Logger = slog.New(slog.NewTextHandler(logs, nil)) })
	holder := app.CreateUser("news-failed@example.com")
	for _, s := range []string{"AAPL", "MSFT", "NVDA"} {
		holdStock(t, app, holder, s, 1, 10)
	}
	b, err := bundleFor(app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	run := func(codes map[string][]int) (line string, completed bool) {
		t.Helper()
		stub.mu.Lock()
		stub.codes = codes
		stub.mu.Unlock()
		before := len(logs.lines("sentiment_aggregation ok"))
		SentimentAggregationOnce(context.Background(), app.Deps, b.aggregator, func(string) { completed = true })
		lines := logs.lines("sentiment_aggregation ok")
		if len(lines) != before+1 {
			t.Fatalf("summary lines %v", lines)
		}
		return lines[before], completed
	}

	line, done := run(nil)
	if !done || !strings.Contains(line, "level=INFO") || !strings.Contains(line, "posts_fetched=3 ") || !strings.Contains(line, "themes_skipped=0 news_failed=0\"") {
		t.Fatalf("healthy run: %s", line)
	}
	// The day still counts as complete.
	line, done = run(map[string][]int{"MSFT": {403}})
	if !done || !strings.Contains(line, "level=WARN") || !strings.Contains(line, "posts_fetched=2 ") || !strings.Contains(line, "news_failed=1\"") {
		t.Fatalf("one failure: %s", line)
	}
	line, _ = run(map[string][]int{"AAPL": {429, 429}})
	if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "news_failed=3 — no provider produced a single post") {
		t.Fatalf("all failed: %s", line)
	}
}
