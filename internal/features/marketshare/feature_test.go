package marketshare

import (
	"bytes"
	"context"
	"errors"
	"image/color"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/features/marketmood"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

type fakePrices struct {
	snap  marketdata.LargeCapSnapshot
	err   error
	calls int
}

func (f *fakePrices) LargeCaps(context.Context) (marketdata.LargeCapSnapshot, error) {
	f.calls++
	return f.snap, f.err
}

func ny(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04", s, newYork())
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// snapshot is n large caps of one session; the i-th moves by move(i) percent.
func snapshot(t *testing.T, n int, day, fetched string, move func(int) float64) marketdata.LargeCapSnapshot {
	s := marketdata.LargeCapSnapshot{FetchedAt: ny(t, fetched).Unix()}
	for i := range n {
		s.Rows = append(s.Rows, marketdata.LargeCapMover{
			Symbol: "S" + strconv.Itoa(i), Name: "Company " + strconv.Itoa(i), Price: 10, ChangePct: move(i),
			MarketCap: float64(1000 - i), Timestamp: ny(t, day+" 09:30").Unix(),
		})
	}
	return s
}

func spread(i int) float64 { return float64(i-70) / 10 }

func newest(t *testing.T, snap marketdata.LargeCapSnapshot) session {
	t.Helper()
	s, ok := newestSession(snap)
	if !ok {
		t.Fatalf("session refused: %s, %d rows", s.day, len(s.rows))
	}
	return s
}

func TestDateLine(t *testing.T) {
	for _, c := range []struct{ day, fetched, en, pt string }{
		{"2026-12-28", "2026-12-28 14:05", "28 December 2026, 14:05 New York, market open", "28 de dezembro de 2026, 14:05 em Nova Iorque, mercado aberto"},
		{"2026-12-28", "2026-12-28 16:05", "28 December 2026, 16:05 New York", "28 de dezembro de 2026, 16:05 em Nova Iorque"},
		{"2026-12-28", "2026-12-28 16:20", "Close of 28 December 2026", "Fecho de 28 de dezembro de 2026"},
		// The exchange closed at 13:00.
		{"2026-12-24", "2026-12-24 14:05", "Close of 24 December 2026", "Fecho de 24 de dezembro de 2026"},
		// A weekend still shows Friday's prices, as Friday's.
		{"2026-12-18", "2026-12-20 11:00", "Close of 18 December 2026", "Fecho de 18 de dezembro de 2026"},
	} {
		s := newest(t, snapshot(t, 150, c.day, c.fetched, spread))
		if got := s.dateLine(wordsEN); got != c.en {
			t.Errorf("%s: %q, want %q", c.fetched, got, c.en)
		}
		if got := s.dateLine(wordsPT); got != c.pt {
			t.Errorf("%s: %q, want %q", c.fetched, got, c.pt)
		}
	}
}

// A name whose last bar is a day old is left out, not shown as today's move.
func TestNewestSessionDropsOlderDays(t *testing.T) {
	snap := snapshot(t, 145, "2026-12-28", "2026-12-28 12:00", spread)
	snap.Rows[0].Timestamp = ny(t, "2026-12-24 09:30").Unix()
	s := newest(t, snap)
	if s.day != "2026-12-28" || len(s.rows) != 144 || s.rows[0].Symbol != "S1" {
		t.Errorf("%s, %d rows, first %s", s.day, len(s.rows), s.rows[0].Symbol)
	}
	if _, ok := newestSession(snapshot(t, minRows-1, "2026-12-28", "2026-12-28 12:00", spread)); ok {
		t.Error("too few names pass for the 150 largest")
	}
	// One failed group may be the twenty largest companies.
	snap = snapshot(t, 140, "2026-12-28", "2026-12-28 12:00", spread)
	snap.FailedChunks = 1
	if _, ok := newestSession(snap); ok {
		t.Error("a snapshot with a group missing passes")
	}
	if _, ok := newestSession(marketdata.LargeCapSnapshot{}); ok {
		t.Error("no names pass")
	}
}

func symbols(l export.MoverList) (out string) {
	for _, r := range l.Rows {
		out += r.Symbol + " " + r.Change + ";"
	}
	return out
}

func TestBuildMovers(t *testing.T) {
	at := func(move func(int) float64) *export.MoversBody {
		return buildMovers(newest(t, snapshot(t, 150, "2026-12-28", "2026-12-28 17:00", move)), "en").Movers
	}
	m := at(spread)
	if got := symbols(m.Up); got != "S149 +7.90%;S148 +7.80%;S147 +7.70%;S146 +7.60%;S145 +7.50%;" {
		t.Errorf("gainers %s", got)
	}
	if got := symbols(m.Down); got != "S0 −7.00%;S1 −6.90%;S2 −6.80%;S3 −6.70%;S4 −6.60%;" {
		t.Errorf("losers %s", got)
	}
	// Of equal moves the larger company comes first, on both sides.
	if m = at(func(i int) float64 { return float64(i%2)*2 - 1 }); symbols(m.Up)[:3] != "S1 " || symbols(m.Down)[:3] != "S0 " {
		t.Errorf("ties: %s / %s", symbols(m.Up), symbols(m.Down))
	}
	// Everything fell: the least bad is not a gainer.
	if m = at(func(i int) float64 { return -1 - float64(i) }); len(m.Up.Rows) != 0 || len(m.Down.Rows) != 5 {
		t.Errorf("all down: %d up, %d down", len(m.Up.Rows), len(m.Down.Rows))
	}
	// A move that prints as 0.00% is on neither side.
	if m = at(func(int) float64 { return 0.004 }); len(m.Up.Rows)+len(m.Down.Rows) != 0 {
		t.Errorf("flat: %+v", m)
	}
}

func TestBuildHeatmapOrdersBySize(t *testing.T) {
	snap := snapshot(t, 150, "2026-12-28", "2026-12-28 17:00", spread)
	snap.Rows[149].MarketCap = 1e6
	h := buildHeatmap(newest(t, snap), "pt-PT").Heatmap
	if h.Tiles[0].Symbol != "S149" || h.Tiles[0].Change != "+7,9%" || h.Low != "−3%" {
		t.Errorf("%+v %s", h.Tiles[0], h.Low)
	}
}

func TestPercent(t *testing.T) {
	for v, want := range map[float64]string{0: "0.0%", 0.04: "0.0%", -0.04: "0.0%", 0.05: "+0.1%", -12.34: "−12.3%", 10: "+10.0%"} {
		if got := wordsEN.percent(v, 1); got != want {
			t.Errorf("%v: %s, want %s", v, got, want)
		}
	}
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func get(t *testing.T, app *testutil.App, path, token, etag string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, app.Server.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := app.Server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{res.StatusCode, res.Header, body}
}

func newApp(t *testing.T, p LargeCapSource, moodOn bool) *testutil.App {
	t.Helper()
	t.Setenv("MARKET_MOOD_ENABLED", strconv.FormatBool(moodOn))
	now := func() time.Time { return ny(t, "2026-12-28 18:00") }
	return testutil.NewApp(t, []server.Feature{Feature{Prices: p, Mood: marketmood.Feature{Now: now}}})
}

var pngMagic = []byte("\x89PNG\r\n")

func TestPriceImages(t *testing.T) {
	prices := &fakePrices{snap: snapshot(t, 150, "2026-12-28", "2026-12-28 17:00", spread)}
	app := newApp(t, prices, false)
	token := app.Token(app.CreateUser("share@example.com"))
	seen := map[string]bool{}
	for _, card := range []string{cardHeatmap, cardMovers} {
		for _, lang := range []string{"en", "pt-PT"} {
			path := "/v1/market/share/" + card + "?lang=" + lang
			r := get(t, app, path, token, "")
			if r.status != http.StatusOK || r.header.Get("Content-Type") != "image/png" || !bytes.HasPrefix(r.body, pngMagic) {
				t.Fatalf("%s: %d %s", path, r.status, r.header)
			}
			if got := r.header.Get("Content-Disposition"); got != `inline; filename="norviq-`+card+`-2026-12-28.png"` {
				t.Errorf("%s: %s", path, got)
			}
			if got := r.header.Get("Cache-Control"); got != "private, max-age=300" {
				t.Errorf("%s: Cache-Control %q", path, got)
			}
			etag := r.header.Get("ETag")
			if etag == "" || seen[etag] {
				t.Errorf("%s: ETag %q is missing or shared", path, etag)
			}
			seen[etag] = true
			if again := get(t, app, path, token, etag); again.status != http.StatusNotModified || len(again.body) != 0 {
				t.Errorf("%s again: %d, %d bytes", path, again.status, len(again.body))
			}
		}
	}

	// A new price is a new image.
	old := get(t, app, "/v1/market/share/movers", token, "").header.Get("ETag")
	prices.snap.Rows[149].ChangePct = 40
	if r := get(t, app, "/v1/market/share/movers", token, old); r.status != http.StatusOK || r.header.Get("ETag") == old {
		t.Errorf("after a price change: %d %s", r.status, r.header.Get("ETag"))
	}
}

func TestRefusals(t *testing.T) {
	prices := &fakePrices{err: errors.New("yahoo is down")}
	app := newApp(t, prices, false)
	token := app.Token(app.CreateUser("refused@example.com"))
	for path, want := range map[string]int{
		"/v1/market/share/heatmap": http.StatusBadGateway,
		"/v1/market/share/movers":  http.StatusBadGateway,
		"/v1/market/share/mood":    http.StatusNotFound,
		"/v1/market/share/cadence": http.StatusNotFound,
	} {
		r := get(t, app, path, token, "")
		if r.status != want || r.header.Get("Cache-Control") == "private, max-age=300" || r.header.Get("ETag") != "" {
			t.Errorf("%s: %d %s, want %d and nothing to cache", path, r.status, r.header, want)
		}
	}
	if r := get(t, app, "/v1/market/share/heatmap", "", ""); r.status != http.StatusUnauthorized {
		t.Errorf("signed out: %d", r.status)
	}
	pat := auth.PATPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := app.Deps.DB.Exec(context.Background(),
		`INSERT INTO personal_access_tokens (id, user_id, name, token_hash, scopes, expires_at, created_at)
		 VALUES ($1, $2, 'test', $3, $4, now() + interval '1 day', now())`,
		uuid.New(), app.CreateUser("pat@example.com"), auth.SHA256Hex(pat), []string{"portfolio:read"}); err != nil {
		t.Fatal(err)
	}
	if r := get(t, app, "/v1/market/share/heatmap", pat, ""); r.status != http.StatusForbidden {
		t.Errorf("token without market:read: %d", r.status)
	}
	// Too few of the 150 names is not the market.
	prices.err, prices.snap = nil, snapshot(t, 40, "2026-12-28", "2026-12-28 17:00", spread)
	if r := get(t, app, "/v1/market/share/movers", token, ""); r.status != http.StatusBadGateway {
		t.Errorf("40 names: %d", r.status)
	}
}

func TestMoodImage(t *testing.T) {
	app := newApp(t, &fakePrices{}, true)
	token := app.Token(app.CreateUser("mood@example.com"))
	const path = "/v1/market/share/mood?lang=pt-PT"
	if r := get(t, app, path, token, ""); r.status != http.StatusNotFound {
		t.Errorf("no reading yet: %d", r.status)
	}
	store := func(day string, score int) {
		t.Helper()
		if _, err := app.Deps.DB.Exec(context.Background(),
			`INSERT INTO market_mood_daily (source, session_date, score, band, components, rule_version) VALUES ('norviq', $1::date, $2, $3, '[]', 1)`,
			day, score, string(marketmood.BandFor(score))); err != nil {
			t.Fatal(err)
		}
	}
	store("2026-12-23", 54)
	first := get(t, app, path, token, "")
	if first.status != http.StatusOK || !bytes.HasPrefix(first.body, pngMagic) {
		t.Fatalf("%d %s", first.status, first.body[:min(len(first.body), 200)])
	}
	store("2026-12-24", 0)
	second := get(t, app, path, token, first.header.Get("ETag"))
	if second.status != http.StatusOK || second.header.Get("Content-Disposition") != `inline; filename="norviq-mood-2026-12-24.png"` {
		t.Errorf("next session: %d %s", second.status, second.header)
	}
}

func TestBuildMood(t *testing.T) {
	past := []marketmood.Comparison{{Period: marketmood.PeriodPreviousClose, Reading: marketmood.Reading{Score: 54, Band: marketmood.BandNeutral}}}
	m := buildMood(marketmood.Reading{Date: "2026-12-24", Score: 0, Band: marketmood.BandExtremeFear}, past, "pt-PT")
	if m.Date != "Fecho de 24 de dezembro de 2026" || m.Mood.Band != "Medo extremo" || m.Mood.Score != 0 {
		t.Errorf("%+v %+v", m, m.Mood)
	}
	if want := (export.MoodPoint{Label: "Fecho anterior", Score: 54, Band: "Neutro"}); m.Mood.Past[0] != want {
		t.Errorf("%+v", m.Mood.Past[0])
	}
}

// Every band and period has its words, and none of the texts is a gap or an
// order to trade.
func TestWordsAreComplete(t *testing.T) {
	trade := regexp.MustCompile(`(?i)\b(buy|sell|compr\w+|vend\w+)\b`)
	for _, w := range []words{wordsEN, wordsPT} {
		for _, b := range []marketmood.Band{marketmood.BandExtremeFear, marketmood.BandFear, marketmood.BandNeutral, marketmood.BandGreed, marketmood.BandExtremeGreed} {
			if w.bands[b] == "" {
				t.Errorf("%s: no word for %s", w.lang, b)
			}
		}
		for _, p := range []string{marketmood.PeriodPreviousClose, marketmood.PeriodWeek, marketmood.PeriodMonth, marketmood.PeriodYear} {
			if w.periods[p] == "" {
				t.Errorf("%s: no word for %s", w.lang, p)
			}
		}
		for _, s := range []string{w.moodNote, w.heatmapNote, w.moversNote} {
			if !strings.HasSuffix(s, "Not financial advice.") && !strings.HasSuffix(s, "Não é aconselhamento financeiro.") {
				t.Errorf("%s: %q does not end with the disclaimer", w.lang, s)
			}
		}
		for _, s := range []string{
			w.edition, w.moodTitle, w.heatmapTitle, w.moversTitle, w.moodNote, w.heatmapNote, w.moversNote,
			w.gainers, w.losers, w.noGainers, w.noLosers, w.closePrefix, w.newYork, w.marketOpen,
		} {
			if s == "" {
				t.Errorf("%s: an empty text", w.lang)
			}
			if trade.MatchString(s) {
				t.Errorf("%s: %q tells people to trade", w.lang, s)
			}
		}
	}
}

// textSpy keeps the texts drawn on an image.
type textSpy struct {
	*export.PNGSurface
	texts []string
}

func (s *textSpy) Text(x, baseline float64, f export.Font, size float64, c color.RGBA, text string, a export.Align) {
	s.texts = append(s.texts, text)
	s.PNGSurface.Text(x, baseline, f, size, c, text, a)
}

// The real texts fit: a note cut short would lose the disclaimer at its end.
func TestNotesAreDrawnWhole(t *testing.T) {
	s := newest(t, snapshot(t, 150, "2026-12-28", "2026-12-28 14:05", spread))
	for _, lang := range []string{"en", "pt-PT"} {
		for _, m := range []export.MarketImage{
			buildMood(marketmood.Reading{Date: "2026-12-24", Score: 100, Band: marketmood.BandExtremeGreed}, nil, lang), buildHeatmap(s, lang), buildMovers(s, lang),
		} {
			rec := &textSpy{PNGSurface: export.NewPNGSurface(1080, 1350)}
			export.DrawMarket(rec, m)
			for _, want := range []string{m.Note, m.Date, m.Title} {
				if !strings.Contains(strings.Join(rec.texts, " "), want) {
					t.Errorf("%s: %q is not drawn whole", lang, want)
				}
			}
		}
	}
}
