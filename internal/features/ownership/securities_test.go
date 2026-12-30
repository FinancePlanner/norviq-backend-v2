package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5/pgxpool"
)

const figiKey = "test-figi-key"

type figiRequest struct {
	key  string
	jobs []figiJob
}

const (
	noAnswer    = -1
	cutAnswer   = -2
	shortAnswer = -3
	textAnswer  = -4
)

// figiStub answers like OpenFIGI and like the SEC's ticker file.
type figiStub struct {
	mu       sync.Mutex
	answers  map[string]string // code to answer element; unlisted codes are not found
	requests []figiRequest
	// status is the answer to the nth mapping request, from 1; nil or 0 is 200,
	// noAnswer closes the connection and cutAnswer does so half way. shortAnswer
	// and textAnswer are a 200 with one answer too few, or with no JSON.
	status  func(n int) int
	tickers string
	url     string
	client  *http.Client
}

func newFigiStub(t *testing.T) *figiStub {
	t.Helper()
	s := &figiStub{answers: map[string]string{}, tickers: `{"fields":["cik","name","ticker","exchange"],"data":[` +
		`[1045810,"NVIDIA CORP","NVDA","Nasdaq"],[1067983,"BERKSHIRE HATHAWAY INC","BRK-B","NYSE"]]}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.URL.Path == "/tickers-gone" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/tickers" {
			_, _ = io.WriteString(w, s.tickers)
			return
		}
		var jobs []figiJob
		if err := json.NewDecoder(r.Body).Decode(&jobs); err != nil {
			t.Errorf("decode jobs: %v", err)
		}
		s.requests = append(s.requests, figiRequest{key: r.Header.Get("X-OPENFIGI-APIKEY"), jobs: jobs})
		if s.status != nil {
			switch code := s.status(len(s.requests)); code {
			case 0:
			case noAnswer:
				panic(http.ErrAbortHandler)
			case cutAnswer:
				w.Header().Set("Content-Length", "1000")
				_, _ = io.WriteString(w, "no: "+jobs[0].IDValue)
				_ = http.NewResponseController(w).Flush()
				panic(http.ErrAbortHandler)
			case shortAnswer:
				_, _ = io.WriteString(w, "["+strings.TrimPrefix(strings.Repeat(`,{"error":"no"}`, len(jobs)-1), ",")+"]")
				return
			case textAnswer:
				_, _ = io.WriteString(w, "no: "+jobs[0].IDValue)
				return
			default:
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "no: "+jobs[0].IDValue)
				return
			}
		}
		parts := make([]string, len(jobs))
		for i, j := range jobs {
			if parts[i] = s.answers[j.IDValue]; parts[i] == "" {
				parts[i] = `{"warning":"No identifier found."}`
			}
		}
		_, _ = io.WriteString(w, "["+strings.Join(parts, ",")+"]")
	}))
	t.Cleanup(srv.Close)
	s.url, s.client = srv.URL, srv.Client()
	return s
}

// answer forgets the requests so far and sets the answers from now on. A
// handler may still be closing a cut connection, so it takes the lock.
func (s *figiStub) answer(status func(n int) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests, s.status = nil, status
}

func (s *figiStub) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.requests {
		for _, j := range r.jobs {
			out = append(out, j.IDValue)
		}
	}
	return out
}

func (s *figiStub) securities(db *pgxpool.Pool, set SecuritiesSettings) *Securities {
	set.FigiURL, set.TickersURL, set.HTTP = s.url+"/v3/mapping", s.url+"/tickers", s.client
	set.SEC = edgar.New(edgar.Settings{HTTP: s.client, MinGap: time.Nanosecond, RetryWait: time.Nanosecond})
	if set.Gap == 0 {
		set.Gap = time.Nanosecond
	}
	if set.RetryWait == 0 {
		set.RetryWait = time.Nanosecond
	}
	return NewSecurities(db, set)
}

func match(ticker, securityType string) string {
	return `{"data":[{"ticker":"` + ticker + `","name":"N ` + ticker + `","securityType":"` + securityType + `"}]}`
}

func codes(n int) []string {
	out := make([]string, n)
	for i := range out {
		eight := strconv.Itoa(10000000 + i)
		digit, _ := checkDigit(eight)
		out[i] = eight + string(digit)
	}
	return out
}

func TestResolveKinds(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	want := map[string]Security{}
	for code, c := range map[string]struct {
		answer, symbol, kind string
		cik                  int64
	}{
		"000000018": {match("NVDA", "Common Stock"), "NVDA", "common", 1045810},
		"000000026": {match("BRK/B", "Common Stock"), "BRK.B", "common", 1067983},
		"000000034": {match("o", "REIT"), "O", "common", 0},
		"000000042": {match("ET", "MLP"), "ET", "common", 0},
		"000000059": {match("ASML", "NY Reg Shrs"), "ASML", "common", 0},
		"000000067": {match("TSM", "ADR"), "TSM", "adr", 0},
		"000000075": {match("SPY", "ETP"), "SPY", "etf", 0},
		"000000083": {match("BAC-PL", "PUBLIC"), "BAC.PL", "other", 0},
		"000000091": {match("XYZ/WS", "Equity WRT"), "XYZ.WS", "other", 0},
		// The first match with a ticker wins.
		"000000109": {`{"data":[{"name":"none","securityType":"ETP"},` +
			`{"ticker":"NVDA","name":"N NVDA","securityType":"Common Stock"}]}`, "NVDA", "common", 1045810},
		"000000117": {"", "", "unknown", 0},
	} {
		stub.answers[code] = c.answer
		s := Security{CUSIP: code, Symbol: c.symbol, Kind: c.kind, CIK: c.cik}
		if c.symbol != "" {
			s.Name = "N " + c.symbol
		}
		want[code] = s
	}
	stub.answers["000000026"] = `{"data":[{"ticker":"BRK/B","name":"N BRK.B","securityType":"Common Stock"}]}`
	stub.answers["000000034"] = `{"data":[{"ticker":"o","name":"N O","securityType":"REIT"}]}`
	stub.answers["000000083"] = `{"data":[{"ticker":"BAC-PL","name":"N BAC.PL","securityType":"PUBLIC"}]}`
	stub.answers["000000091"] = `{"data":[{"ticker":"XYZ/WS","name":"N XYZ.WS","securityType":"Equity WRT"}]}`
	asked := []string{}
	for code := range want {
		asked = append(asked, code)
	}
	sec := stub.securities(db, SecuritiesSettings{APIKey: figiKey})
	got, _, err := sec.Resolve(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := sec.Resolve(context.Background(), asked) // from the table
	if err != nil {
		t.Fatal(err)
	}
	for code, w := range want {
		if got[code] != w {
			t.Errorf("answered %s = %+v, want %+v", code, got[code], w)
		}
		if stored[code] != w {
			t.Errorf("stored %s = %+v, want %+v", code, stored[code], w)
		}
	}
	var nulls int
	if err := db.QueryRow(context.Background(),
		`SELECT count(*) FROM own_securities WHERE kind = 'unknown' AND symbol IS NULL AND cik IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Errorf("unknown rows without symbol and cik = %d, %v", nulls, err)
	}
	if stub.requests[0].key != figiKey {
		t.Errorf("X-OPENFIGI-APIKEY = %q", stub.requests[0].key)
	}
}

func TestResolveForeignCode(t *testing.T) {
	stub := newFigiStub(t)
	_, _, err := stub.securities(testutil.DB(t), SecuritiesSettings{}).
		Resolve(context.Background(), []string{"G0084W101", "67066G104", "G0084W101"})
	if err != nil {
		t.Fatal(err)
	}
	want := []figiJob{{"ID_CINS", "G0084W101", "US"}, {"ID_CUSIP", "67066G104", "US"}}
	if len(stub.requests) != 1 || !slices.Equal(stub.requests[0].jobs, want) || stub.requests[0].key != "" {
		t.Errorf("requests = %+v, want one without a key with %+v", stub.requests, want)
	}
}

func TestResolveBatchSize(t *testing.T) {
	for key, want := range map[string]struct {
		requests int
		gap      time.Duration
	}{"": {11, 2500 * time.Millisecond}, figiKey: {2, 300 * time.Millisecond}} {
		if got := NewSecurities(nil, SecuritiesSettings{APIKey: key}).s.Gap; got != want.gap {
			t.Errorf("key %q: gap = %v, want %v", key, got, want.gap)
		}
		stub := newFigiStub(t)
		if _, _, err := stub.securities(testutil.DB(t), SecuritiesSettings{APIKey: key}).
			Resolve(context.Background(), codes(101)); err != nil {
			t.Fatal(err)
		}
		if len(stub.requests) != want.requests || !slices.Equal(stub.sent(), codes(101)) {
			t.Errorf("key %q: %d requests, want %d in the order given", key, len(stub.requests), want.requests)
		}
	}
}

func TestResolveRetriesMisses(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sec := stub.securities(db, SecuritiesSettings{Now: func() time.Time { return now }})
	for _, step := range []struct {
		after time.Duration
		asked int
	}{{0, 1}, {24 * time.Hour, 1}, {31 * 24 * time.Hour, 2}} {
		now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).Add(step.after)
		got, _, err := sec.Resolve(context.Background(), []string{"000000018"})
		if err != nil {
			t.Fatal(err)
		}
		if got["000000018"].Kind != "unknown" || len(stub.sent()) != step.asked {
			t.Errorf("after %v: %+v, asked %d times, want %d", step.after, got["000000018"], len(stub.sent()), step.asked)
		}
	}
}

func TestResolveAsksAgainAboutOldMatches(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := start
	sec := stub.securities(db, SecuritiesSettings{
		Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
	})
	asked := []string{"000000018", "000000026", "000000034"}
	stub.answers["000000018"] = match("OLD", "Common Stock")
	stub.answers["000000026"] = match("GONE", "ADR")
	stub.answers["000000034"] = match("ODD", "ETP")
	resolve := func(after time.Duration) map[string]Security {
		t.Helper()
		now = start.Add(after)
		got, _, err := sec.Resolve(context.Background(), asked)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	resolve(0)
	resolve(179 * 24 * time.Hour)
	if len(stub.sent()) != 3 {
		t.Fatalf("asked %d times within 180 days, want 3", len(stub.sent()))
	}

	stub.answers["000000018"] = match("NVDA", "Common Stock") // renamed
	delete(stub.answers, "000000026")                         // not known any more
	stub.answers["000000034"] = `{"error":"try later"}`
	stub.tickers = `{"fields":["cik","ticker"],"data":[[1045810,"NVDA"],[88,"ODD"]]}`
	got := resolve(181 * 24 * time.Hour)
	for code, want := range map[string]Security{
		"000000018": {CUSIP: "000000018", Symbol: "NVDA", Name: "N NVDA", Kind: "common", CIK: 1045810},
		"000000026": {CUSIP: "000000026", Symbol: "GONE", Name: "N GONE", Kind: "adr"},
		"000000034": {CUSIP: "000000034", Symbol: "ODD", Name: "N ODD", Kind: "etf", CIK: 88},
	} {
		if got[code] != want {
			t.Errorf("%s = %+v, want %+v", code, got[code], want)
		}
	}
	// The code OpenFIGI no longer knows is not asked again for 180 days; the
	// refused one is asked next time.
	stub.requests = nil
	resolve(182 * 24 * time.Hour)
	if !slices.Equal(stub.sent(), []string{"000000034"}) {
		t.Errorf("next day asked %v", stub.sent())
	}
}

func TestResolveFillsMissingCIK(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	stub.answers["000000018"] = match("NEW", "Common Stock")
	sec := stub.securities(db, SecuritiesSettings{})
	for _, want := range []int64{0, 77} {
		got, _, err := sec.Resolve(context.Background(), []string{"000000018"})
		if err != nil || got["000000018"].CIK != want {
			t.Fatalf("CIK = %d, %v, want %d", got["000000018"].CIK, err, want)
		}
		stub.tickers = `{"fields":["cik","ticker"],"data":[[77,"NEW"]]}` // now listed
	}
	var cik int64
	if err := db.QueryRow(context.Background(), `SELECT cik FROM own_securities`).Scan(&cik); err != nil || cik != 77 {
		t.Errorf("stored cik = %d, %v", cik, err)
	}
	if len(stub.sent()) != 1 {
		t.Errorf("OpenFIGI asked %d times, want once", len(stub.sent()))
	}
}

func TestResolveResumes(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	stub.status = func(n int) int {
		if n >= 3 {
			return http.StatusInternalServerError
		}
		return 0
	}
	var logged bytes.Buffer
	sec := stub.securities(db, SecuritiesSettings{APIKey: "", Log: slog.New(slog.NewTextHandler(&logged, nil))})
	_, _, err := sec.Resolve(context.Background(), codes(25))
	if err == nil {
		t.Fatal("no error")
	}
	for _, code := range codes(25) {
		if strings.Contains(err.Error()+logged.String(), code) {
			t.Fatalf("a security code is in the error or the log: %v", err)
		}
	}
	var stored int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_securities`).Scan(&stored); err != nil || stored != 20 {
		t.Fatalf("stored = %d, %v, want 20", stored, err)
	}
	stub.requests, stub.status = nil, nil
	got, _, err := sec.Resolve(context.Background(), codes(25))
	if err != nil || len(got) != 25 {
		t.Fatalf("second run: %d, %v", len(got), err)
	}
	if !slices.Equal(stub.sent(), codes(25)[20:]) {
		t.Errorf("second run asked for %v", stub.sent())
	}
}

func TestResolveBusy(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	stub.status = func(n int) int {
		if n < 3 {
			return http.StatusTooManyRequests
		}
		return 0
	}
	var logged bytes.Buffer
	sec := stub.securities(db, SecuritiesSettings{APIKey: figiKey, Log: slog.New(slog.NewTextHandler(&logged, nil))})
	if _, _, err := sec.Resolve(context.Background(), []string{"000000018"}); err != nil || len(stub.requests) != 3 {
		t.Fatalf("third try: %v after %d requests", err, len(stub.requests))
	}
	stub.requests, stub.status = nil, func(int) int { return http.StatusTooManyRequests }
	_, _, err := sec.Resolve(context.Background(), []string{"000000026"})
	if err == nil || len(stub.requests) != 6 {
		t.Fatalf("err = %v after %d requests, want an error after 6", err, len(stub.requests))
	}
	for _, secret := range []string{figiKey, "000000026"} {
		if strings.Contains(err.Error()+logged.String(), secret) {
			t.Errorf("%q is in the error or the log", secret)
		}
	}
}

// A match OpenFIGI no longer knows, or names the same, keeps its company
// whatever the ticker file says now.
func TestResolveKeepsStoredCIK(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sec := stub.securities(db, SecuritiesSettings{Now: func() time.Time { return now }})
	asked := []string{"000000018", "000000026", "000000034", "000000042"}
	stub.answers["000000018"] = match("NVDA", "Common Stock") // same symbol, gone from the file
	stub.answers["000000026"] = match("BRK/B", "Common Stock")
	stub.answers["000000034"] = match("NVDA", "Common Stock") // no longer known
	stub.answers["000000042"] = match("NVDA", "Common Stock") // renamed
	if _, _, err := sec.Resolve(context.Background(), asked); err != nil {
		t.Fatal(err)
	}
	delete(stub.answers, "000000034")
	stub.answers["000000042"] = match("NEW", "Common Stock")
	stub.tickers = `{"fields":["cik","ticker"],"data":[[99,"BRK-B"]]}`
	now = now.Add(181 * 24 * time.Hour)
	got, _, err := sec.Resolve(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]int64{"000000018": 1045810, "000000026": 1067983, "000000034": 1045810, "000000042": 0} {
		if got[code].CIK != want {
			t.Errorf("%s: CIK = %d, want %d", code, got[code].CIK, want)
		}
	}
}

func TestResolveRetriesFailedAnswers(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	var logged bytes.Buffer
	sec := stub.securities(db, SecuritiesSettings{Log: slog.New(slog.NewTextHandler(&logged, nil))})
	n := 0
	for name, status := range map[string]int{
		"502": http.StatusBadGateway, "no answer": noAnswer, "a cut answer": cutAnswer,
		"a short answer": shortAnswer, "an answer that is not JSON": textAnswer,
	} {
		n++
		healed, never := codes(2 * n)[2*n-2], codes(2 * n)[2*n-1]
		stub.answer(func(n int) int {
			if n <= 5 {
				return status
			}
			return 0
		})
		got, _, err := sec.Resolve(context.Background(), []string{healed})
		if err != nil || len(got) != 1 || len(stub.sent()) != 6 {
			t.Errorf("%s five times: %v, %v after %d requests", name, got, err, len(stub.sent()))
		}

		stub.answer(func(int) int { return status })
		_, _, err = sec.Resolve(context.Background(), []string{never})
		if err == nil || len(stub.sent()) != 6 {
			t.Fatalf("%s for ever: %v after %d requests, want an error after 6", name, err, len(stub.sent()))
		}
		if strings.Contains(err.Error()+logged.String(), never) {
			t.Errorf("%s: a security code is in the error or the log: %v", name, err)
		}
	}

	stub.answer(func(int) int { return http.StatusBadRequest })
	if _, _, err := sec.Resolve(context.Background(), []string{"000000091"}); err == nil || len(stub.sent()) != 1 {
		t.Errorf("400: %v after %d requests, want an error after 1", err, len(stub.sent()))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The live waits, on a fake clock.
func TestOpenFIGIWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		sec := NewSecurities(nil, SecuritiesSettings{HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			at = append(at, time.Since(start))
			return nil, errors.New("connection reset")
		})}})
		if _, err := sec.ask(t.Context(), []string{"000000018"}); err == nil {
			t.Error("no error")
		}
		// 20, 40, 80 and 160 seconds, and then not 320 but the 5 minutes allowed.
		want := []time.Duration{0, 20 * time.Second, 60 * time.Second, 140 * time.Second, 300 * time.Second, 600 * time.Second}
		if !slices.Equal(at, want) {
			t.Errorf("asked at %v, want %v", at, want)
		}

		at, start = nil, time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if _, err := sec.ask(ctx, []string{"000000018"}); !errors.Is(err, context.DeadlineExceeded) || len(at) != 2 || time.Since(start) != 30*time.Second {
			t.Errorf("canceled: %v after %d requests and %v", err, len(at), time.Since(start))
		}
	})
}

func TestCheckDigit(t *testing.T) {
	for _, code := range []string{"086921103", "67066G104", "57142B203", "G4R20B107", "G0084W101"} {
		if !validCode(code) {
			t.Errorf("%s: a real code is refused", code)
		}
		for i := range code {
			if code[i] > '9' {
				continue
			}
			wrong := []byte(code)
			wrong[i] = '0' + (code[i]-'0'+1)%10
			if validCode(string(wrong)) {
				t.Errorf("%s: accepted with digit %d changed", code, i+1)
			}
		}
	}
	// The three signs count 36, 37 and 38.
	for _, code := range []string{"*00000001", "0@0000009", "00#000009"} {
		if !validCode(code) {
			t.Errorf("%s is refused", code)
		}
	}
	for _, code := range []string{"", "08692110", "0869211030", "08692110A", "67066g104", "0869 1103", "08692\xc3\xa903"} {
		if validCode(code) {
			t.Errorf("%q is accepted", code)
		}
	}
}

func TestResolveNeverAsksAboutABadCode(t *testing.T) {
	db := testutil.DB(t)
	stub := newFigiStub(t)
	var logged bytes.Buffer
	sec := stub.securities(db, SecuritiesSettings{Log: slog.New(slog.NewTextHandler(&logged, nil))})
	const good, bad = "67066G104", "67066G105"
	got, refused, err := sec.Resolve(context.Background(), []string{bad, good, bad})
	if err != nil || refused != 0 || got[bad] != (Security{CUSIP: bad, Kind: KindOther}) || len(got) != 2 {
		t.Errorf("got %+v, %d refused, %v", got, refused, err)
	}
	if !slices.Equal(stub.sent(), []string{good}) {
		t.Errorf("asked for %q", stub.sent())
	}
	var stored int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_securities`).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("stored = %d, %v, want 1", stored, err)
	}
	if log := logged.String(); !strings.Contains(log, "count=1") || strings.Contains(log, bad) {
		t.Errorf("log = %s", log)
	}
}

func TestResolveTickerFileFails(t *testing.T) {
	stub := newFigiStub(t)
	sec := stub.securities(testutil.DB(t), SecuritiesSettings{})
	sec.s.TickersURL = stub.url + "/tickers-gone"
	if _, _, err := sec.Resolve(context.Background(), []string{"000000018"}); err == nil {
		t.Error("no error")
	}
}

func TestResolveShortAnswer(t *testing.T) {
	db := testutil.DB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tickers" {
			_, _ = io.WriteString(w, `{"fields":["cik","ticker"],"data":[[1,"A"]]}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	stub := &figiStub{url: srv.URL, client: srv.Client()}
	if _, _, err := stub.securities(db, SecuritiesSettings{}).Resolve(context.Background(), []string{"000000018"}); err == nil {
		t.Fatal("no error")
	}
	var stored int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_securities`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("stored = %d, %v, want nothing", stored, err)
	}
}
