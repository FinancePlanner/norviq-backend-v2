package insights

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"norviq-api/internal/server"
	"norviq-api/internal/testutil"
)

func TestSentimentXIngestSetting(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "nope": false, "true": true, "1": true} {
		t.Setenv("SENTIMENT_X_INGEST_ENABLED", value)
		if got := LoadSettings().SentimentXIngest; got != want {
			t.Errorf("SENTIMENT_X_INGEST_ENABLED=%q: %v, want %v", value, got, want)
		}
	}
}

// aggregateOne runs the daily aggregation for one user holding AAPL.
func aggregateOne(t *testing.T, provider Provider, xIngest bool) SentimentSyncSummary {
	t.Helper()
	s := testSettings()
	s.SentimentXIngest = xIngest
	app := testutil.NewApp(t, []server.Feature{Feature{Options: &Options{Settings: s, Provider: provider, Quotes: stubQuotes{}, NoThemes: true}}})
	holdStock(t, app, app.CreateUser("x-ingest@example.com"), "AAPL", 1, 10)
	b, err := bundleFor(app.Deps)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := b.aggregator.RunDailyAggregation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// Off, the daily run asks nobody for x: not Hermes, and not DeepAPI, which
// charges for every call. News still arrives.
func TestAggregationXIngestFlag(t *testing.T) {
	for _, c := range []struct {
		name string
		on   bool
	}{{"off", false}, {"on", true}} {
		t.Run(c.name, func(t *testing.T) {
			var hermesCalls, deepCalls atomic.Int32
			hermes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hermesCalls.Add(1)
				_, _ = io.WriteString(w, `{"symbol":"AAPL","count":0,"posts":[]}`)
			}))
			defer hermes.Close()
			deep := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				deepCalls.Add(1)
				_, _ = io.WriteString(w, `{"requestId":"r1","status":"succeeded","output":{"results":[]}}`)
			}))
			defer deep.Close()
			log := slog.New(slog.DiscardHandler)
			news := &finnhubStub{}
			chain := mergeChain(
				HermesProvider{BaseURL: hermes.URL, HTTP: hermes.Client()},
				DeepAPIProvider{APIKey: "stub", BaseURL: deep.URL, MaxCostUSD: "0.05", HTTP: deep.Client(), Logger: log, Now: time.Now},
				DirectProvider{News: newFinnhub(t, news), Logger: log},
			)

			sum := aggregateOne(t, chain, c.on)
			if sum.PostsFetched != 1 || sum.SymbolsIngested != 1 || sum.SymbolsFailed != 0 || news.calls() != "AAPL" {
				t.Fatalf("summary %+v news calls %s", sum, news.calls())
			}
			if (hermesCalls.Load() > 0) != c.on || (deepCalls.Load() > 0) != c.on {
				t.Fatalf("hermes %d deepapi %d", hermesCalls.Load(), deepCalls.Load())
			}
		})
	}
}

// With x off, a chain that serves only x has nothing to do. That is not a
// failure, whether the provider is bare, in a chain, or in credit cooldown.
func TestAggregationXOffWithOnlyXProviders(t *testing.T) {
	var calls int
	hermes := xOnly{calls: &calls}
	cooling := mergeChain(hermes)
	cooling.Cooldowns.BeginCooldown(hermes.Label())
	for name, p := range map[string]Provider{"bare": hermes, "chain": mergeChain(hermes), "cooling chain": cooling} {
		t.Run(name, func(t *testing.T) {
			sum := aggregateOne(t, p, false)
			if calls != 0 || sum.SymbolsConsidered != 1 || sum.SymbolsFailed != 0 || sum.PostsFetched != 0 {
				t.Fatalf("calls %d summary %+v", calls, sum)
			}
		})
	}
	if strings.Join(tierSources(TierUser), ",") != strings.Join(allSources, ",") {
		t.Fatal("the run changed the shared source list")
	}
}
