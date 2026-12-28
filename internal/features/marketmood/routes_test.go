package marketmood

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"
	"norviq-api/internal/store/marketmooddb"
	"norviq-api/internal/testutil"
)

func largeCap(i int) marketdata.LargeCap { return marketdata.LargeCap{Symbol: "CAP" + strconv.Itoa(i)} }

func marketmoodQueries(h *harness) *marketmooddb.Queries { return marketmooddb.New(h.Deps.DB) }

// noPrices fails every request.
type noPrices struct{}

func (noPrices) DailyHistory(context.Context, string, time.Time, time.Time) (*yahoochart.Series, error) {
	return nil, errors.New("no prices")
}

func (noPrices) Spark(context.Context, []string, string) (map[string]yahoochart.SparkSeries, error) {
	return nil, errors.New("no prices")
}

const (
	moodPath  = "/v1/market/mood"
	prefsPath = moodPath + "/notifications"
)

func TestRoutesAreOffByDefault(t *testing.T) {
	t.Setenv("MARKET_MOOD_ENABLED", "")
	app := testutil.NewApp(t, []server.Feature{Feature{}})
	token := app.Token(app.CreateUser("off@example.com"))
	for _, p := range []string{moodPath, prefsPath} {
		if r := app.Do(http.MethodGet, p, token, nil); r.Status != http.StatusNotFound {
			t.Errorf("%s: %d", p, r.Status)
		}
	}
}

// The reading can be on before alerts are; then there is no switch to offer.
func TestNoOptInWhileAlertsAreOff(t *testing.T) {
	t.Setenv("MARKET_MOOD_ENABLED", "true")
	t.Setenv("MARKET_MOOD_ALERTS_ENABLED", "")
	app := testutil.NewApp(t, []server.Feature{Feature{}})
	token := app.Token(app.CreateUser("noalerts@example.com"))
	if r := app.Do(http.MethodGet, moodPath, token, nil); r.Status != http.StatusOK {
		t.Errorf("reading: %d", r.Status)
	}
	if r := app.Do(http.MethodGet, prefsPath, token, nil); r.Status != http.StatusNotFound {
		t.Errorf("opt-in: %d", r.Status)
	}
}

func TestShow(t *testing.T) {
	h := newHarness(t)
	token := h.Token(h.CreateUser("mood@example.com"))
	if r := h.Do(http.MethodGet, moodPath, "", nil); r.Status != http.StatusUnauthorized {
		t.Errorf("signed out: %d", r.Status)
	}
	if r := h.Do(http.MethodGet, moodPath, token, nil); r.Status != 200 || string(r.Body) != `{"status":"pending"}` {
		t.Errorf("pending: %d %s", r.Status, r.Body)
	}

	h.tick(afterClose)
	r := h.Do(http.MethodGet, moodPath, token, nil)
	var got moodDTO
	if err := json.Unmarshal(r.Body, &got); err != nil || r.Status != 200 {
		t.Fatalf("%d %s %v", r.Status, r.Body, err)
	}
	if got.Status != "ready" || got.Score == nil || got.Band != BandFor(*got.Score) || got.Source != "norviq" || got.AsOf != session {
		t.Errorf("%+v", got)
	}
	if len(got.Inputs) != 5 || len(got.Comparisons) != 4 {
		t.Errorf("inputs %d, comparisons %d", len(got.Inputs), len(got.Comparisons))
	}
	if n := len(got.History); n < 250 || got.History[0].Date < "2025-12-24" || got.History[n-1].Date != session {
		t.Errorf("history: %d points", n)
	}
}

// A score of 0 is a real reading and must reach the client.
func TestShowZeroAndShortHistory(t *testing.T) {
	h := newHarness(t)
	h.store(3, 0)
	r := h.Do(http.MethodGet, moodPath, h.Token(h.CreateUser("zero@example.com")), nil)
	var got map[string]any
	if err := json.Unmarshal(r.Body, &got); err != nil {
		t.Fatal(err)
	}
	if s, ok := got["score"]; !ok || s != 0.0 {
		t.Errorf("score = %v", got["score"])
	}
	if c, _ := got["comparisons"].([]any); len(c) != 1 {
		t.Errorf("comparisons = %v", got["comparisons"])
	}
}

func TestPreferences(t *testing.T) {
	h := newHarness(t)
	token := h.Token(h.CreateUser("prefs@example.com"))
	want := func(step string, r *testutil.Response, body string) {
		t.Helper()
		if r.Status != 200 || string(r.Body) != body {
			t.Errorf("%s: %d %s", step, r.Status, r.Body)
		}
	}
	want("default", h.Do(http.MethodGet, prefsPath, token, nil), `{"enabled":false,"language":"en"}`)
	want("on", h.Do(http.MethodPut, prefsPath, token, map[string]any{"enabled": true, "language": "pt-BR"}), `{"enabled":true,"language":"pt-PT"}`)
	want("read back", h.Do(http.MethodGet, prefsPath, token, nil), `{"enabled":true,"language":"pt-PT"}`)
	want("off", h.Do(http.MethodPut, prefsPath, token, map[string]any{"enabled": false, "language": "en"}), `{"enabled":false,"language":"en"}`)
	if r := h.Do(http.MethodPut, prefsPath, token, map[string]any{"language": "en"}); r.Status != http.StatusBadRequest {
		t.Errorf("missing enabled: %d %s", r.Status, r.Body)
	}
}
