package marketmood

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/push"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"
	"norviq-api/internal/store/pushdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

const session = "2026-12-24"

// afterClose is session's evening in New York.
var afterClose = time.Date(2026, 12, 24, 17, 0, 0, 0, newYork)

// yahooStub answers the chart and spark endpoints from fixed closes.
type yahooStub struct {
	mu    sync.Mutex
	in    Inputs
	calls int
	fail  string // a path fragment that answers 500
}

func (y *yahooStub) set(f func(*yahooStub)) {
	y.mu.Lock()
	defer y.mu.Unlock()
	f(y)
}

func (y *yahooStub) count() int {
	y.mu.Lock()
	defer y.mu.Unlock()
	return y.calls
}

func bars(closes map[string]float64) (ts []int64, cs []float64) {
	for d, c := range closes {
		day, err := time.ParseInLocation(time.DateOnly, d, newYork)
		if err != nil {
			panic(err)
		}
		ts = append(ts, day.Add(9*time.Hour+30*time.Minute).Unix())
		cs = append(cs, c)
	}
	return ts, cs
}

func (y *yahooStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.calls++
	if y.fail != "" && strings.Contains(r.URL.Path, y.fail) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/spark") {
		out := map[string]any{}
		var n int
		for _, sym := range strings.Split(r.URL.Query().Get("symbols"), ",") {
			if _, err := fmt.Sscanf(sym, "CAP%d", &n); err != nil || n >= len(y.in.Caps) {
				continue
			}
			ts, cs := bars(y.in.Caps[n])
			out[sym] = map[string]any{"symbol": sym, "timestamp": ts, "close": cs}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	sym := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	closes, ok := map[string]map[string]float64{
		symbolSP500: y.in.SP500, symbolVIX: y.in.VIX, symbolTreasuries: y.in.Treasuries, symbolJunk: y.in.Junk,
	}[sym]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ts, cs := bars(closes)
	_ = json.NewEncoder(w).Encode(map[string]any{"chart": map[string]any{"result": []any{map[string]any{
		"meta":       map[string]any{"symbol": sym, "exchangeTimezoneName": "America/New_York", "dataGranularity": "1d"},
		"timestamp":  ts,
		"indicators": map[string]any{"quote": []any{map[string]any{"close": cs}}},
	}}}})
}

type recorder struct {
	mu   sync.Mutex
	sent []push.Notification
	to   []int
}

func (r *recorder) Send(_ context.Context, n push.Notification, devices []push.Device) push.Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, n)
	r.to = append(r.to, len(devices))
	return push.Summary{Delivered: len(devices)}
}

func (*recorder) Enabled() bool { return true }

type harness struct {
	*testutil.App
	t     *testing.T
	yahoo *yahooStub
	rec   *recorder
	alert *alerter
	tick  func(now time.Time)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv("MARKET_MOOD_ENABLED", "true")
	t.Setenv("MARKET_MOOD_ALERTS_ENABLED", "true")
	h := &harness{t: t, yahoo: &yahooStub{in: testInputs(weekdays(session, enough))}, rec: &recorder{}}
	h.App = testutil.NewApp(t, []server.Feature{Feature{Now: func() time.Time { return afterClose }}})
	srv := httptest.NewServer(h.yahoo)
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(func() { client.CloseIdleConnections(); srv.Close() })
	tk := &ticker{
		d:      h.Deps,
		source: yahoochart.New(srv.URL+"/v8/finance/chart/", client, h.Deps.Logger),
		alerts: alerter{
			db: h.Deps.DB, logger: h.Deps.Logger,
			push: &push.Service{Sender: h.rec, Devices: &push.Devices{Q: pushdb.New(h.Deps.DB)}},
		},
	}
	for i := range minCaps {
		tk.universe = append(tk.universe, largeCap(i))
	}
	h.alert = &tk.alerts
	h.tick = func(now time.Time) { tk.tick(context.Background(), now) }
	return h
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.Deps.DB.Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (h *harness) scalar(sql string, args ...any) string {
	h.t.Helper()
	var s string
	if err := h.Deps.DB.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		h.t.Fatalf("query %q: %v", sql, err)
	}
	return s
}

func (h *harness) optIn(enabled bool, language string) {
	user := h.CreateUser("mood-" + uuid.NewString()[:8] + "@example.com")
	h.exec(`INSERT INTO market_mood_notification_preferences (user_id, enabled, language) VALUES ($1, $2, $3)`, user, enabled, language)
	h.exec(`INSERT INTO push_devices (id, user_id, device_token, platform, apns_environment, authorization_status, is_active, last_seen_at, created_at)
		VALUES ($1, $2, $3, 'ios', 'development', 'authorized', true, now(), now())`, uuid.New(), user, uuid.NewString())
}

// store writes one reading per session, the newest on session.
func (h *harness) store(scores ...int) {
	h.t.Helper()
	var rs []Reading
	for i, d := range weekdays(session, len(scores)) {
		rs = append(rs, reading(d, scores[i]))
	}
	if err := storeReadings(context.Background(), h.Deps.DB, rs); err != nil {
		h.t.Fatal(err)
	}
}

func TestLastSession(t *testing.T) {
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, newYork)
	}
	tests := []struct {
		name string
		now  time.Time
		want string
	}{
		{"during the session", at(12, 23, 12, 0), "2026-12-22"},
		{"closed but not settled", at(12, 23, 16, 30), "2026-12-22"},
		{"settled", at(12, 23, 16, 45), "2026-12-23"},
		{"early close", at(12, 24, 17, 0), "2026-12-24"},
		{"holiday", at(12, 25, 20, 0), "2026-12-24"},
		{"weekend", at(12, 27, 12, 0), "2026-12-24"},
		{"Monday morning", at(12, 28, 9, 0), "2026-12-24"},
		{"past midnight in Lisbon", time.Date(2026, 12, 24, 0, 30, 0, 0, time.UTC), "2026-12-23"},
	}
	for _, tc := range tests {
		if got := LastSession(tc.now); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestTickStoresOncePerSession(t *testing.T) {
	h := newHarness(t)
	h.optIn(true, "en")
	h.tick(afterClose)
	if got := h.scalar(`SELECT max(session_date)::text FROM market_mood_daily`); got != session {
		t.Fatalf("newest reading = %s", got)
	}
	rs := Compute(h.yahoo.in, session)
	want := rs[len(rs)-1]
	if got := h.scalar(`SELECT score || ' ' || band FROM market_mood_daily WHERE session_date = $1`, session); got != fmt.Sprintf("%d %s", want.Score, want.Band) {
		t.Errorf("stored %s, want %d %s", got, want.Score, want.Band)
	}
	calls := h.yahoo.count()
	if calls != 4+6 { // four series, 120 caps in chunks of 20
		t.Errorf("calls = %d", calls)
	}
	h.tick(afterClose.Add(15 * time.Minute))
	h.tick(afterClose.Add(48 * time.Hour)) // the holiday and the weekend add no session
	if h.yahoo.count() != calls {
		t.Error("a session with a reading was fetched again")
	}
	if len(h.rec.sent) != 0 {
		t.Errorf("the first run sent %d alerts", len(h.rec.sent))
	}
}

func TestTickWaitsForEveryInput(t *testing.T) {
	for name, breakIt := range map[string]func(*yahooStub){
		"late bar":     func(y *yahooStub) { delete(y.in.Junk, session) },
		"chart down":   func(y *yahooStub) { y.fail = symbolVIX },
		"spark down":   func(y *yahooStub) { y.fail = "spark" },
		"too few caps": func(y *yahooStub) { y.in.Caps = y.in.Caps[1:] },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			good := testInputs(weekdays(session, enough))
			h.yahoo.set(breakIt)
			h.tick(afterClose)
			if n := h.scalar(`SELECT count(*)::text FROM market_mood_daily`); n != "0" {
				t.Fatalf("stored %s readings", n)
			}
			h.yahoo.set(func(y *yahooStub) { y.in, y.fail = good, "" })
			h.tick(afterClose.Add(15 * time.Minute))
			if got := h.scalar(`SELECT max(session_date)::text FROM market_mood_daily`); got != session {
				t.Errorf("not retried: %s", got)
			}
		})
	}
}

func TestTickGivesUpUntilTheNextSession(t *testing.T) {
	h := newHarness(t)
	h.yahoo.set(func(y *yahooStub) { y.fail = "chart" })
	for i := range maxAttempts + 3 {
		h.tick(afterClose.Add(time.Duration(i) * 15 * time.Minute))
	}
	if got := h.yahoo.count(); got != maxAttempts {
		t.Errorf("calls = %d, want %d", got, maxAttempts)
	}
	h.tick(time.Date(2026, 12, 28, 17, 0, 0, 0, newYork))
	if got := h.yahoo.count(); got != maxAttempts+1 {
		t.Errorf("the next session was not tried: %d calls", got)
	}
}

func TestPublishedReadingStays(t *testing.T) {
	h := newHarness(t)
	h.store(50)
	h.store(90)
	if got := h.scalar(`SELECT score::text FROM market_mood_daily WHERE session_date = $1`, session); got != "50" {
		t.Errorf("rewritten to %s", got)
	}
	h.exec(`UPDATE market_mood_daily SET rule_version = $1`, RuleVersion+1)
	h.store(90)
	h.tick(afterClose)
	if got := h.scalar(`SELECT score::text FROM market_mood_daily WHERE session_date = $1`, session); got != "50" || h.yahoo.count() != 0 {
		t.Errorf("an older rule version rewrote it to %s (%d calls)", got, h.yahoo.count())
	}
	h.exec(`UPDATE market_mood_daily SET rule_version = 0`)
	h.store(90)
	if got := h.scalar(`SELECT score::text FROM market_mood_daily WHERE session_date = $1`, session); got != "90" {
		t.Errorf("a new rule version left %s", got)
	}
}

func TestAlertGoesOnceToOptedInUsersInTheirLanguage(t *testing.T) {
	h := newHarness(t)
	h.optIn(true, "en")
	h.optIn(true, "en")
	h.optIn(true, "pt-PT")
	h.optIn(false, "en")
	h.exec(`INSERT INTO market_mood_alerts (source, session_date, band) VALUES ('norviq', '2026-12-01', 'extreme_fear')`)
	h.store(20, 21, 30, 50, 52, 60, 62) // a week before the 24th: 21
	h.tick(afterClose)
	h.tick(afterClose.Add(15 * time.Minute))
	if len(h.rec.sent) != 2 || h.rec.to[0] != 2 || h.rec.to[1] != 1 {
		t.Fatalf("sent %d to %v", len(h.rec.sent), h.rec.to)
	}
	en, pt := h.rec.sent[0], h.rec.sent[1]
	if en.Title != "Market mood: Greed" || en.Body != "It closed at 62 of 100, the second close in a row in Greed. A week ago it was 21." {
		t.Errorf("en: %q %q", en.Title, en.Body)
	}
	if pt.Title != "Sentimento do mercado: Ganância" || pt.Body != "Fechou em 62 de 100, o segundo fecho seguido em Ganância. Há uma semana estava em 21." {
		t.Errorf("pt: %q %q", pt.Title, pt.Body)
	}
	if en.Category != push.MarketMoodCategory || en.Payload["deepLink"] != "financeplan://market/mood" {
		t.Errorf("payload: %+v", en)
	}
	if n := h.scalar(`SELECT count(*)::text FROM market_mood_alerts WHERE pushed_at IS NOT NULL`); n != "1" {
		t.Errorf("pushed rows = %s", n)
	}
}

// Alerts turned on weeks after launch, or a pod that was down overnight, must
// not deliver old news.
func TestLateAlertIsRecordedNotSent(t *testing.T) {
	h := newHarness(t)
	h.optIn(true, "en")
	h.exec(`INSERT INTO market_mood_alerts (source, session_date, band) VALUES ('norviq', '2026-12-01', 'fear')`)
	h.store(60, 62)
	h.tick(time.Date(2026, 12, 26, 9, 0, 0, 0, newYork))
	if len(h.rec.sent) != 0 {
		t.Error("late alert sent")
	}
	if got := h.scalar(`SELECT band FROM market_mood_alerts ORDER BY session_date DESC LIMIT 1`); got != "greed" {
		t.Errorf("recorded %s", got)
	}
}

func TestSeedReplaysHistoryUnsent(t *testing.T) {
	h := newHarness(t)
	h.optIn(true, "en")
	h.store(30, 31, 50, 20, 21, 60, 61)
	h.tick(afterClose)
	if len(h.rec.sent) != 0 {
		t.Error("seeding sent alerts")
	}
	if got := h.scalar(`SELECT string_agg(band, ',' ORDER BY session_date) FROM market_mood_alerts`); got != "fear,extreme_fear,greed" {
		t.Errorf("seeded %s", got)
	}
}

// Sessions missed in an outage are stored together: an alert among them is
// recorded, and only one on the newest session is sent.
func TestBackfilledSessionsAreReplayed(t *testing.T) {
	for name, tc := range map[string]struct {
		scores []int
		bands  string
		sent   int
	}{
		"both sides":          {[]int{60, 61, 30, 31}, "extreme_fear,greed,fear", 1},
		"older alert only":    {[]int{60, 61, 62, 63}, "extreme_fear,greed", 0},
		"nothing worth a row": {[]int{50, 61, 50, 61}, "extreme_fear", 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.optIn(true, "en")
			h.exec(`INSERT INTO market_mood_alerts (source, session_date, band) VALUES ('norviq', '2026-12-01', 'extreme_fear')`)
			h.store(tc.scores...)
			h.tick(afterClose)
			h.tick(afterClose.Add(15 * time.Minute))
			if got := h.scalar(`SELECT string_agg(band, ',' ORDER BY session_date) FROM market_mood_alerts`); got != tc.bands {
				t.Errorf("recorded %s", got)
			}
			if len(h.rec.sent) != tc.sent {
				t.Errorf("sent %d", len(h.rec.sent))
			}
		})
	}
}

// While alerts are off the bands are recorded, so turning them on sends nothing old.
func TestTurningAlertsOnSendsNothingOld(t *testing.T) {
	h := newHarness(t)
	h.optIn(true, "en")
	h.exec(`INSERT INTO market_mood_alerts (source, session_date, band) VALUES ('norviq', '2026-12-01', 'fear')`)
	h.store(60, 62)
	on := h.alert.push
	h.alert.push = nil
	h.tick(afterClose)
	h.alert.push = on
	h.tick(afterClose.Add(15 * time.Minute))
	if len(h.rec.sent) != 0 {
		t.Error("an alert from before they were on was sent")
	}
	if got := h.scalar(`SELECT count(*)::text FROM market_mood_alerts WHERE band = 'greed' AND pushed_at IS NULL`); got != "1" {
		t.Errorf("recorded unsent: %s", got)
	}
}

func TestAlertWithNobodyToTellIsNotMarkedPushed(t *testing.T) {
	h := newHarness(t)
	h.exec(`INSERT INTO market_mood_alerts (source, session_date, band) VALUES ('norviq', '2026-12-01', 'fear')`)
	h.store(60, 62)
	h.tick(afterClose)
	if got := h.scalar(`SELECT count(*)::text FROM market_mood_alerts WHERE band = 'greed' AND pushed_at IS NULL`); got != "1" {
		t.Errorf("unsent greed rows: %s", got)
	}
}

// Another source's readings never mix with ours.
func TestOtherSourcesAreIgnored(t *testing.T) {
	h := newHarness(t)
	h.store(60, 62)
	h.exec(`INSERT INTO market_mood_daily (source, session_date, score, band, components, rule_version) VALUES ('other', '2026-12-28', 5, 'extreme_fear', '[]', 1)`)
	rs, err := loadReadings(context.Background(), marketmoodQueries(h), time.Time{})
	if err != nil || len(rs) != 2 || rs[1].Score != 62 {
		t.Errorf("%+v %v", rs, err)
	}
}

func TestJobStopsWithItsContext(t *testing.T) {
	h := newHarness(t)
	h.store(60, 62)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Job{Feature: Feature{Now: func() time.Time { return afterClose }}, Source: noPrices{}, InitialDelay: time.Millisecond, Interval: time.Millisecond}.Run(ctx, h.Deps)
	}()
	for h.scalar(`SELECT count(*)::text FROM market_mood_alerts`) == "0" {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}
