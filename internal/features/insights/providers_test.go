package insights

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/httpx"
)

// stocktwitsRedditStub serves one StockTwits stream, the Reddit token and a
// Reddit search, with the providers' own snake_case keys.
func stocktwitsRedditStub(t *testing.T) (*httptest.Server, func() map[string]int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/st/streams/symbol/"):
			if r.URL.Query().Get("limit") != "30" {
				t.Errorf("stocktwits limit %q", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"messages":[
				{"id":11,"body":"bullish into earnings","created_at":"2020-01-01T00:00:00Z","user":{"name":"T","username":"trader"},"entities":{"sentiment":{"basic":"Bullish"}}},
				{"id":12,"body":"   "}]}`)
		case r.URL.Path == "/reddit/token":
			_, _ = io.WriteString(w, `{"access_token":"tok","token_type":"bearer"}`)
		case strings.HasPrefix(r.URL.Path, "/reddit/r/") && strings.HasSuffix(r.URL.Path, "/search"):
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("reddit auth %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"data":{"children":[
				{"data":{"id":"abc","title":"TSLA to the moon","selftext":"rally","author":"u1","subreddit":"stocks","permalink":"/r/stocks/abc","created_utc":1577836800}}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range hits {
			out[k] = v
		}
		return out
	}
}

func directFor(srv *httptest.Server, now time.Time) DirectProvider {
	id, secret := "id", "secret"
	return DirectProvider{
		StocktwitsBaseURL: srv.URL + "/st", RedditAuthURL: srv.URL + "/reddit/token", RedditSearchBase: srv.URL + "/reddit",
		RedditClientID: &id, RedditClientSecret: &secret, RedditUserAgent: "test",
		HTTP: srv.Client(), Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
		StocktwitsEnabled: true,
	}
}

// withNews gives d a Finnhub news client against a stub that answers every
// company-news call with one article.
func withNews(t *testing.T, d DirectProvider, now time.Time) DirectProvider {
	t.Helper()
	news := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/company-news" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `[{"datetime":1790000000,"headline":"Tesla headline","source":"Wire","summary":"sum","url":"https://n.test/`+r.URL.Query().Get("symbol")+`"}]`)
	}))
	t.Cleanup(news.Close)
	d.News = &FinnhubNews{BaseURL: news.URL, APIKey: "k", HTTP: news.Client(), Now: func() time.Time { return now }}
	return d
}

// StockTwits and Reddit are decoded with their own key spellings. Vapor's
// backendAPI decoder rewrote snake_case keys, so StockTwits created_at never
// decoded (postedAt was now) and the Reddit token never decoded (Reddit was
// skipped after the auth POST).
func TestDirectProviderDecodesProviderKeys(t *testing.T) {
	fixed := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	srv, hits := stocktwitsRedditStub(t)
	d := directFor(srv, fixed)
	if !d.Enabled() {
		t.Fatal("direct must always be enabled")
	}
	resp, err := d.FetchTickerPosts(context.Background(), "TSLA", 7, 100)
	if err != nil {
		t.Fatal(err)
	}
	posts := resp.posts()
	if len(posts) != 2 {
		t.Fatalf("posts %+v", posts)
	}
	st, rd := posts[0], posts[1]
	if *st.EventID != "direct:stocktwits:TSLA:11" || *st.PostedAt != "2020-01-01T00:00:00Z" || *st.Sentiment != positiveLabel ||
		*st.URL != "https://stocktwits.com/trader/message/11" {
		t.Fatalf("stocktwits %+v posted=%s", st, *st.PostedAt)
	}
	if *rd.EventID != "direct:reddit:TSLA:abc" || *rd.PostedAt != "2020-01-01T00:00:00Z" || *rd.URL != "https://www.reddit.com/r/stocks/abc" ||
		*rd.AuthorHandle != "r/stocks" {
		t.Fatalf("reddit %+v posted=%s", rd, *rd.PostedAt)
	}
	h := hits()
	if h["/reddit/token"] != 1 || h["/reddit/r/"+strings.Join(equitySubreddits, "+")+"/search"] != 1 {
		t.Fatalf("hits %v", h)
	}

	// The other Hermes endpoints are 501 on Direct.
	_, err = d.FetchEvents(context.Background(), 7, 10)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != http.StatusNotImplemented {
		t.Fatalf("events %v", err)
	}
}

// xOnly is a Hermes-like provider: the default x-only symbol posts.
type xOnly struct {
	DisabledProvider
	posts []hermesTickerPost
	calls *int
}

func (xOnly) Enabled() bool { return true }
func (xOnly) Label() string { return "HermesInsightsProvider" }
func (p xOnly) FetchTickerPosts(_ context.Context, symbol string, _, _ int) (hermesTickerPostsResponse, error) {
	*p.calls++
	posts := append([]hermesTickerPost(nil), p.posts...)
	return hermesTickerPostsResponse{Symbol: &symbol, Posts: &posts}, nil
}

// The aggregation reaches each provider's own fetchSymbolPosts. In Vapor it
// always ran the protocol default (source x only), so the sp500 and
// trending tiers, whose sources leave out x, fetched nothing, and Direct's
// StockTwits/Reddit/news never fed the roll-up.
func TestFallbackSymbolPostsDispatch(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	srv, hits := stocktwitsRedditStub(t)
	log := slog.New(slog.DiscardHandler)
	var hermesCalls int
	id, text, label, at := "h1", "breakout", "positive", "2026-10-29T10:00:00Z"
	hermes := xOnly{posts: []hermesTickerPost{{EventID: &id, Text: &text, Sentiment: &label, PostedAt: &at}}, calls: &hermesCalls}
	chain := FallbackProvider{Providers: []Provider{hermes, directFor(srv, now)}, Logger: log, Cooldowns: NewCooldownRegistry(time.Hour)}
	clock := func() time.Time { return now }

	if got := strings.Join(sentimentSources(chain), ","); got != "x,stocktwits,reddit" {
		t.Fatalf("sources %s", got)
	}

	// sp500 tier: Hermes serves none of the cheap sources, Direct answers.
	batches, err := fetchSymbolPosts(context.Background(), chain, log, []string{"TSLA"}, tierSources(TierSP500), 7, 100, clock)
	if err != nil || len(batches) != 1 || len(batches[0].Posts) != 2 {
		t.Fatalf("sp500 %+v %v", batches, err)
	}
	if batches[0].Posts[0].Source != SourceStocktwits || batches[0].Posts[1].Source != SourceReddit || hermesCalls != 0 {
		t.Fatalf("sp500 sources %+v hermes=%d", batches[0].Posts, hermesCalls)
	}

	// user tier: Hermes serves x, and Direct is still asked for the sources
	// Hermes does not serve (the old first-wins rule let Hermes's stale x
	// posts starve Direct). Each source comes from one provider only.
	before := hits()["/st/streams/symbol/TSLA.json"]
	batches, err = fetchSymbolPosts(context.Background(), chain, log, []string{"TSLA"}, tierSources(TierUser), 7, 100, clock)
	if err != nil || len(batches) != 1 || len(batches[0].Posts) != 3 || hermesCalls != 1 {
		t.Fatalf("user %+v %v hermes=%d", batches, err, hermesCalls)
	}
	if got := []string{batches[0].Posts[0].Source, batches[0].Posts[1].Source, batches[0].Posts[2].Source}; strings.Join(got, ",") != "x,stocktwits,reddit" {
		t.Fatalf("user sources %v", got)
	}
	if hits()["/st/streams/symbol/TSLA.json"] != before+1 {
		t.Fatal("direct must be asked once for the sources Hermes does not serve")
	}

	// A Hermes that answers with nothing falls through to Direct.
	quiet := xOnly{calls: &hermesCalls}
	chain.Providers[0] = quiet
	batches, err = fetchSymbolPosts(context.Background(), chain, log, []string{"TSLA"}, tierSources(TierUser), 7, 100, clock)
	if err != nil || len(batches) != 1 || len(batches[0].Posts) != 2 || batches[0].Posts[0].Source != SourceStocktwits {
		t.Fatalf("quiet hermes %+v %v", batches, err)
	}

	// Every provider cooling: an error, counted as failed by the caller.
	cooling := FallbackProvider{Providers: []Provider{quiet}, Logger: log, Cooldowns: NewCooldownRegistry(time.Hour)}
	cooling.Cooldowns.BeginCooldown("HermesInsightsProvider")
	if _, err := fetchSymbolPosts(context.Background(), cooling, log, []string{"TSLA"}, tierSources(TierUser), 7, 100, clock); err == nil {
		t.Fatal("all cooling must fail")
	}
}

// A 501 from the Direct provider (last in the chain) no longer replaces a
// real upstream failure as the error the chain reports.
func TestFallbackNotImplementedDoesNotHideRealError(t *testing.T) {
	srv, _ := stocktwitsRedditStub(t)
	down := fixedProvider{label: "A", err: errors.New("hermes down"), calls: new(int)}
	chain := FallbackProvider{Providers: []Provider{down, directFor(srv, time.Now())}, Logger: slog.New(slog.DiscardHandler), Cooldowns: NewCooldownRegistry(time.Hour)}
	if _, err := chain.FetchSummary(context.Background(), 7); err == nil || err.Error() != "hermes down" {
		t.Fatalf("summary %v", err)
	}
	// Only Direct ran: its 501 is the answer.
	only := FallbackProvider{Providers: []Provider{directFor(srv, time.Now())}, Logger: chain.Logger, Cooldowns: NewCooldownRegistry(time.Hour)}
	if _, err := only.FetchSummary(context.Background(), 7); !errNotImplemented(err) {
		t.Fatalf("direct only %v", err)
	}
}

func TestDeepAPIPollingAndCredits(t *testing.T) {
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/search/web":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"maxResults":10`) {
				t.Errorf("body %s", body)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"requestId":"r1","status":"running","next":{"method":"GET","path":"/v1/requests/r1","afterSecs":0}}`)
		case r.URL.Path == "/v1/requests/r1":
			_, _ = io.WriteString(w, `{"requestId":"r1","status":"succeeded","output":{"results":[
				{"title":"Stocks rally on strong earnings beat","url":"https://n.test/1","snippet":"bullish surge"},
				{"title":"Quiet day","url":"https://n.test/2","snippet":"nothing"}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	var slept []time.Duration
	d := DeepAPIProvider{
		APIKey: "test-key", BaseURL: srv.URL, MaxCostUSD: "0.05", HTTP: srv.Client(), Logger: slog.New(slog.DiscardHandler),
		Now:   func() time.Time { return time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC) },
		Sleep: func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil },
	}
	resp, err := d.FetchEvents(context.Background(), 7, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(*resp.Events) != 1 || *(*resp.Events)[0].Topic != "earnings" || len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("events %+v slept %v", resp, slept)
	}
	if len(auth) != 2 || !strings.HasSuffix(auth[1], "Bearer test-key") {
		t.Fatalf("calls %v", auth)
	}

	credits := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"status":"failed","error":{"code":"INSUFFICIENT_CREDITS","message":"balance is zero"}}`)
	}))
	defer credits.Close()
	d.BaseURL, d.HTTP = credits.URL, credits.Client()
	_, err = d.FetchEvents(context.Background(), 7, 10)
	var ce *creditsExhaustedError
	if !errors.As(err, &ce) || ce.err.Status != http.StatusBadGateway {
		t.Fatalf("credits %v", err)
	}
}

// srcStub is a provider with its own sources and canned symbol posts, so the
// merge can be observed per (symbol, source).
type srcStub struct {
	DisabledProvider
	label   string
	sources []string
	// have maps symbol -> source -> number of posts returned.
	have  map[string]map[string]int
	err   error
	asked *[][]string
}

func (srcStub) Enabled() bool                { return true }
func (p srcStub) Label() string              { return p.label }
func (p srcStub) sentimentSources() []string { return p.sources }
func (p srcStub) symbolPosts(_ context.Context, _ *slog.Logger, symbols, sources []string, _, _ int, _ func() time.Time) ([]symbolPostBatch, error) {
	if p.asked != nil {
		*p.asked = append(*p.asked, append([]string(nil), symbols...))
	}
	if p.err != nil {
		return nil, p.err
	}
	out := []symbolPostBatch{}
	for _, sym := range symbols {
		b := symbolPostBatch{Symbol: sym}
		// Deliberately also emit sources that were not asked for.
		for _, src := range p.sources {
			for i := 0; i < p.have[sym][src]; i++ {
				b.Posts = append(b.Posts, ingestedPost{Symbol: sym, Source: src, DedupeKey: p.label + ":" + sym + ":" + src + ":" + string(rune('a'+i))})
			}
		}
		out = append(out, b)
	}
	_ = sources
	return out, nil
}

func mergeChain(ps ...Provider) FallbackProvider {
	return FallbackProvider{Providers: ps, Logger: slog.New(slog.DiscardHandler), Cooldowns: NewCooldownRegistry(time.Hour)}
}

func keysOf(posts []ingestedPost) string {
	out := make([]string, 0, len(posts))
	for i := range posts {
		p := &posts[i]
		out = append(out, p.DedupeKey)
	}
	return strings.Join(out, ",")
}

// Stale Hermes x posts used to win the first-wins chain, so Direct was never
// asked and Finnhub news was skipped for the user tier.
func TestFallbackSymbolPostsMergesStaleHermesWithNews(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	srv, _ := stocktwitsRedditStub(t)
	var hermesCalls int
	id, text, label, at := "h1", "old", "positive", "2026-12-09T10:00:00Z"
	hermes := xOnly{posts: []hermesTickerPost{{EventID: &id, Text: &text, Sentiment: &label, PostedAt: &at}}, calls: &hermesCalls}
	direct := withNews(t, directFor(srv, now), now)
	direct.StocktwitsEnabled = false
	chain := mergeChain(hermes, direct)

	batches, err := fetchSymbolPosts(context.Background(), chain, chain.Logger, []string{"TSLA"}, []string{SourceX, SourceNews}, 7, 100, func() time.Time { return now })
	if err != nil || len(batches) != 1 {
		t.Fatalf("%+v %v", batches, err)
	}
	posts := batches[0].Posts
	if len(posts) != 2 || posts[0].Source != SourceX || posts[1].Source != SourceNews || hermesCalls != 1 {
		t.Fatalf("posts %+v hermes=%d", posts, hermesCalls)
	}
}

func TestFallbackSymbolPostsTierWithoutXUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	srv, _ := stocktwitsRedditStub(t)
	var hermesCalls int
	id, text := "h1", "old"
	hermes := xOnly{posts: []hermesTickerPost{{EventID: &id, Text: &text}}, calls: &hermesCalls}
	direct := directFor(srv, now)
	chain := mergeChain(hermes, direct)

	got, err := fetchSymbolPosts(context.Background(), chain, chain.Logger, []string{"TSLA"}, tierSources(TierSP500), 7, 100, func() time.Time { return now })
	if err != nil || hermesCalls != 0 || len(got) != 1 {
		t.Fatalf("%+v %v hermes=%d", got, err, hermesCalls)
	}
	want := direct.fetchSymbolPosts(context.Background(), []string{"TSLA"}, tierSources(TierSP500), 100)
	if keysOf(got[0].Posts) != keysOf(want[0].Posts) || len(got[0].Posts) != 2 {
		t.Fatalf("got %s want %s", keysOf(got[0].Posts), keysOf(want[0].Posts))
	}
}

func TestFallbackSymbolPostsSkipsCoolingProvider(t *testing.T) {
	var aAsked, bAsked [][]string
	a := srcStub{label: "A", sources: []string{SourceNews}, have: map[string]map[string]int{"AAA": {SourceNews: 1}}, asked: &aAsked}
	b := srcStub{label: "B", sources: []string{SourceNews}, have: map[string]map[string]int{"AAA": {SourceNews: 1}}, asked: &bAsked}
	chain := mergeChain(a, b)
	chain.Cooldowns.BeginCooldown("A")
	clock := time.Now

	got, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews}, 7, 100, clock)
	if err != nil || len(aAsked) != 0 || len(bAsked) != 1 || keysOf(got[0].Posts) != "B:AAA:news:a" {
		t.Fatalf("%+v %v a=%v b=%v", got, err, aAsked, bAsked)
	}

	chain.Cooldowns.BeginCooldown("B")
	_, err = chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews}, 7, 100, clock)
	var he *httpx.Error
	if !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable || he.Reason != "Every insights provider is in credit cooldown." {
		t.Fatalf("all cooling %v", err)
	}
	empty := mergeChain()
	if _, err := empty.symbolPosts(context.Background(), empty.Logger, []string{"AAA"}, []string{SourceNews}, 7, 100, clock); !errors.As(err, &he) || he.Reason != "No insights provider configured." {
		t.Fatalf("no providers %v", err)
	}
}

func TestFallbackSymbolPostsErrorKeepsOtherPosts(t *testing.T) {
	clock := time.Now
	have := map[string]map[string]int{"AAA": {SourceNews: 1}}
	good := srcStub{label: "Good", sources: []string{SourceNews}, have: have}

	for name, order := range map[string]func(bad Provider) []Provider{
		"error first": func(bad Provider) []Provider { return []Provider{bad, good} },
		"error last":  func(bad Provider) []Provider { return []Provider{good, bad} },
	} {
		bad := srcStub{label: "Bad", sources: []string{SourceNews, SourceReddit}, err: errors.New("boom")}
		chain := mergeChain(order(bad)...)
		got, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews, SourceReddit}, 7, 100, clock)
		if err != nil || len(got) != 1 || keysOf(got[0].Posts) != "Good:AAA:news:a" {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}

	credits := srcStub{label: "Credits", sources: []string{SourceNews}, err: newCreditsExhausted("Credits", "empty")}
	chain := mergeChain(credits, good)
	if _, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews}, 7, 100, clock); err != nil {
		t.Fatal(err)
	}
	if !chain.Cooldowns.IsCoolingDown("Credits") {
		t.Fatal("credit exhaustion must start the cooldown")
	}
}

func TestFallbackSymbolPostsPerSymbolGranularity(t *testing.T) {
	var bAsked [][]string
	a := srcStub{label: "A", sources: []string{SourceNews}, have: map[string]map[string]int{"AAA": {SourceNews: 1}}}
	b := srcStub{label: "B", sources: []string{SourceNews}, have: map[string]map[string]int{"AAA": {SourceNews: 1}, "BBB": {SourceNews: 1}}, asked: &bAsked}
	chain := mergeChain(a, b)

	got, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA", "BBB"}, []string{SourceNews}, 7, 100, time.Now)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if len(bAsked) != 1 || strings.Join(bAsked[0], ",") != "BBB" {
		t.Fatalf("B asked %v", bAsked)
	}
	if got[0].Symbol != "AAA" || keysOf(got[0].Posts) != "A:AAA:news:a" || got[1].Symbol != "BBB" || keysOf(got[1].Posts) != "B:BBB:news:a" {
		t.Fatalf("%+v", got)
	}
}

func TestFallbackSymbolPostsNoOverrideOfServedSource(t *testing.T) {
	a := srcStub{label: "A", sources: []string{SourceNews}, have: map[string]map[string]int{"AAA": {SourceNews: 2}}}
	// B also serves reddit but is only asked for news here; its news must be
	// dropped even though it answers with extra posts.
	b := srcStub{label: "B", sources: []string{SourceNews, SourceReddit}, have: map[string]map[string]int{"AAA": {SourceNews: 3, SourceReddit: 1}}}
	chain := mergeChain(a, b)

	got, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews, SourceReddit}, 7, 100, time.Now)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if keysOf(got[0].Posts) != "A:AAA:news:a,A:AAA:news:b,B:AAA:reddit:a" {
		t.Fatalf("%s", keysOf(got[0].Posts))
	}
}

func TestDirectStocktwitsOffByDefault(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	srv, hits := stocktwitsRedditStub(t)
	d := directFor(srv, now)
	d.StocktwitsEnabled = false
	if got := strings.Join(d.sentimentSources(), ","); got != "reddit" {
		t.Fatalf("off sources %s", got)
	}
	if _, err := fetchSymbolPosts(context.Background(), d, d.Logger, []string{"TSLA"}, tierSources(TierTrending), 7, 100, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if n := hits()["/st/streams/symbol/TSLA.json"]; n != 0 {
		t.Fatalf("stocktwits hit %d times while off", n)
	}
	if (DirectProvider{}).Enabled() {
		t.Fatal("a Direct with nothing configured must be disabled")
	}

	d.StocktwitsEnabled = true
	if got := strings.Join(d.sentimentSources(), ","); got != "stocktwits,reddit" {
		t.Fatalf("on sources %s", got)
	}
	if _, err := fetchSymbolPosts(context.Background(), d, d.Logger, []string{"TSLA"}, tierSources(TierTrending), 7, 100, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if n := hits()["/st/streams/symbol/TSLA.json"]; n != 1 {
		t.Fatalf("stocktwits hit %d times while on", n)
	}
}

func TestFallbackSymbolPostsAllFailedReturnsRealError(t *testing.T) {
	real := srcStub{label: "Real", sources: []string{SourceNews}, err: errors.New("hermes down")}
	notImpl := srcStub{label: "NotImpl", sources: []string{SourceNews}, err: httpx.Abort(http.StatusNotImplemented, "nope")}
	chain := mergeChain(real, notImpl)
	_, err := chain.symbolPosts(context.Background(), chain.Logger, []string{"AAA"}, []string{SourceNews}, 7, 100, time.Now)
	if err == nil || err.Error() != "hermes down" {
		t.Fatalf("got %v", err)
	}
}
