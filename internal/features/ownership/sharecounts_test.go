package ownership

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5/pgxpool"
)

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func fact(shares int64, asOf string) CountFact { return CountFact{Shares: shares, AsOf: day(asOf)} }

func TestPickCountNearestToPeriod(t *testing.T) {
	got, asOf, after, ok := PickCount([]CountFact{fact(100, "2026-07-30"), fact(110, "2026-10-30")}, day("2026-09-30"), 1)
	if !ok || got != 110 || after != 1 || !asOf.Equal(day("2026-10-30")) {
		t.Errorf("PickCount = %d %v %v %v, want the 30 Oct count", got, asOf, after, ok)
	}
}

func TestPickCountFindsLaterSplit(t *testing.T) {
	const m = 1_000_000
	for name, c := range map[string]struct {
		facts []CountFact
		split float64
		want  int64
		after float64
	}{
		"split after the period":     {[]CountFact{fact(100*m, "2026-07-30"), fact(400*m, "2026-10-30")}, 1, 400 * m, 4},
		"split in the quarter":       {[]CountFact{fact(100*m, "2026-07-30"), fact(400*m, "2026-10-30")}, 4, 400 * m, 1},
		"reverse split after":        {[]CountFact{fact(400*m, "2026-07-30"), fact(100*m, "2026-10-30")}, 1, 100 * m, 0.25},
		"newest earlier count rules": {[]CountFact{fact(400*m, "2026-07-30"), fact(100*m, "2026-04-30"), fact(401*m, "2026-10-30")}, 1, 401 * m, 1},
		"not a split ratio":          {[]CountFact{fact(100*m, "2026-07-30"), fact(130*m, "2026-10-30")}, 1, 130 * m, 1},
		"half more is an issue":      {[]CountFact{fact(100*m, "2026-07-30"), fact(150*m, "2026-10-30")}, 1, 150 * m, 1},
		"a third fewer is a buyback": {[]CountFact{fact(150*m, "2026-07-30"), fact(100*m, "2026-10-30")}, 1, 100 * m, 1},
		"nothing to compare with":    {[]CountFact{fact(400*m, "2026-10-30")}, 1, 400 * m, 1},
		"a tie goes to the earlier":  {[]CountFact{fact(7, "2026-10-10"), fact(5, "2026-09-20")}, 1, 5, 1},
		"first fact of a date wins":  {[]CountFact{fact(5, "2026-10-10"), fact(7, "2026-10-10")}, 1, 5, 1},
	} {
		got, _, after, ok := PickCount(c.facts, day("2026-09-30"), c.split)
		if !ok || got != c.want || after != c.after {
			t.Errorf("%s: PickCount = %d %v %v, want %d %v", name, got, after, ok, c.want, c.after)
		}
	}
	if _, _, _, ok := PickCount([]CountFact{fact(0, "2026-10-10")}, day("2026-09-30"), 1); ok {
		t.Error("a zero count was picked")
	}
}

// With a split inside the quarter, the count's own date and its neighbors say
// which units it is in.
func TestPickCountSplitInQuarter(t *testing.T) {
	const m = 1_000_000
	feb, may := fact(2500*m, "2026-02-16"), fact(2460*m, "2026-05-24")
	for name, c := range map[string]struct {
		facts []CountFact
		split float64
		want  int64
		after float64
		ok    bool
	}{
		"before the split":           {[]CountFact{feb, may}, 10, 2460 * m, 0.1, true},
		"a later count shows it":     {[]CountFact{feb, may, fact(24_530*m, "2026-08-23")}, 10, 2460 * m, 0.1, true},
		"already split":              {[]CountFact{feb, fact(24_600*m, "2026-06-20")}, 10, 24_600 * m, 1, true},
		"from before the quarter":    {[]CountFact{fact(2500*m, "2026-03-20")}, 10, 2500 * m, 0.1, true},
		"after the period":           {[]CountFact{fact(24_600*m, "2026-07-20")}, 10, 24_600 * m, 1, true},
		"nothing to compare with":    {[]CountFact{may}, 10, 0, 0, false},
		"reverse split, done":        {[]CountFact{fact(24_600*m, "2026-02-16"), fact(2460*m, "2026-06-20")}, 0.1, 2460 * m, 1, true},
		"0.35, before the quarter":   {[]CountFact{feb}, 0.35, 2500 * m, 1 / 0.35, true},
		"0.8, already done":          {[]CountFact{feb, fact(1960*m, "2026-06-20")}, 0.8, 1960 * m, 1, true},
		"1.25, still to do":          {[]CountFact{feb, may}, 1.25, 2460 * m, 0.8, true},
		"reverse split, still to do": {[]CountFact{fact(24_600*m, "2026-02-16"), fact(24_500*m, "2026-05-24")}, 0.1, 24_500 * m, 10, true},
		"later count, split already": {[]CountFact{fact(24_600*m, "2026-06-20"), fact(24_700*m, "2026-08-23"), feb}, 10, 24_600 * m, 1, true},
	} {
		got, _, after, ok := PickCount(c.facts, day("2026-06-30"), c.split)
		if ok != c.ok || (ok && (got != c.want || after != c.after)) {
			t.Errorf("%s: PickCount = %d %v %v, want %d %v %v", name, got, after, ok, c.want, c.after, c.ok)
		}
	}
}

// The stored row is the other count, and a rerun that has only its own count
// keeps what was found before.
func TestShareCountsSplitInQuarter(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files[framesQ2] = `{"data":[{"cik":7,"end":"2026-05-24","val":2460000000},{"cik":8,"end":"2026-05-24","val":2460000000}]}`
	delete(files, framesQ3)
	stub := newSECStub(t, files)
	now := day("2026-08-01")
	var logged bytes.Buffer
	sc := stub.shareCounts(db, ShareCountsSettings{
		Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	if _, err := db.Exec(context.Background(), `INSERT INTO own_companies
		(cik, shares_outstanding, shares_as_of, period, checked_at)
		VALUES (7, 2500000000, '2026-02-16', '2026-03-31', '2026-05-01')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := sc.Refresh(context.Background(), []int64{7, 8}, day("2026-06-30"), map[int64]float64{7: 10, 8: 10}); err != nil {
			t.Fatal(err)
		}
		var after float64
		if err := db.QueryRow(context.Background(), `SELECT split_after FROM own_companies WHERE cik = 7`).Scan(&after); err != nil || after != 0.1 {
			t.Errorf("split_after = %v, %v, want 0.1", after, err)
		}
		if got := company(t, db, 7).Shares; got != 2_460_000_000 {
			t.Errorf("shares = %d", got)
		}
		if got := company(t, db, 8).Shares; got != 0 {
			t.Errorf("undecidable count stored as %d", got)
		}
		now = now.AddDate(0, 0, 8)
	}
	if !strings.Contains(logged.String(), "cik=8") || strings.Contains(logged.String(), "cik=7") {
		t.Errorf("log = %q", logged.String())
	}
}

func TestFilingCountOneClassless(t *testing.T) {
	doc := `<xbrl xmlns="http://www.xbrl.org/2003/instance" xmlns:dei="http://xbrl.sec.gov/dei/2025" xmlns:d="http://xbrl.org/2006/xbrldi">
<context id="p"><entity><identifier>0000000007</identifier></entity><period><instant>2026-10-30</instant></period></context>
<context id="a"><entity><identifier>0000000007</identifier><segment><d:explicitMember dimension="us-gaap:StatementClassOfStockAxis">us-gaap:CommonClassAMember</d:explicitMember></segment></entity><period><instant>2026-10-30</instant></period></context>
<dei:EntityCommonStockSharesOutstanding contextRef="a">40</dei:EntityCommonStockSharesOutstanding>
<dei:EntityCommonStockSharesOutstanding contextRef="p">100</dei:EntityCommonStockSharesOutstanding></xbrl>`
	got, ok, err := filingCount([]byte(doc), 7)
	if err != nil || !ok || got.Shares != 100 || !got.AsOf.Equal(day("2026-10-30")) {
		t.Errorf("filingCount = %+v %v %v, want the fact without a class", got, ok, err)
	}
}

// serverError, busy and forbidden as a file's body make the stub answer 500, 503
// and 403, and cutShort makes it break off half way.
const (
	serverError = "500"
	busy        = "503"
	forbidden   = "403"
	cutShort    = "cut"
)

// secStub answers like data.sec.gov and the EDGAR archive.
type secStub struct {
	mu    sync.Mutex
	files map[string]string // path to body; others answer 404
	asked []string
	onAsk func(path string)
	url   string
	http  *http.Client
}

func newSECStub(t *testing.T, files map[string]string) *secStub {
	t.Helper()
	s := &secStub{files: files}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.asked = append(s.asked, r.URL.Path)
		if body := s.files[r.URL.Path]; body == serverError || body == busy || body == forbidden {
			code, _ := strconv.Atoi(body)
			w.WriteHeader(code)
			return
		}
		if s.onAsk != nil {
			s.onAsk(r.URL.Path)
		}
		body, ok := s.files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if body == cutShort {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, `<?xml version="1.0"?><xbrl><context id="a">`)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	s.url, s.http = srv.URL, srv.Client()
	return s
}

func (s *secStub) shareCounts(db *pgxpool.Pool, set ShareCountsSettings) *ShareCounts {
	set.SEC = edgar.New(edgar.Settings{HTTP: s.http, MinGap: time.Nanosecond, RetryWait: time.Nanosecond})
	set.FramesURL, set.SubmissionsURL, set.ArchivesURL = s.url+"/frames", s.url+"/submissions", s.url+"/archive"
	return NewShareCounts(db, set)
}

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	framesQ3 = "/frames/CY2026Q3I.json"
	framesQ2 = "/frames/CY2026Q2I.json"
	betaDoc  = "/archive/1784570/000162828026069152/bta-20260930_htm.xml"
)

// secFiles has NVIDIA in the bulk answers, and BETA and Alphabet only in their
// filings.
func secFiles(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		framesQ3: `{"data":[{"accn":"a","cik":1045810,"entityName":"NVIDIA CORP","end":"2026-08-21","val":24100000000}]}`,
		framesQ2: `{"data":[{"accn":"b","cik":1045810,"entityName":"NVIDIA CORP","end":"2026-05-22","val":24200000000}]}`,

		"/submissions/CIK0001784570.json": testdata(t, "beta_submissions.json"),
		betaDoc:                           testdata(t, "beta_htm.xml"),
		"/submissions/CIK0001652044.json": `{"name":"Alphabet Inc.","filings":{"recent":{"form":["10-Q"],` +
			`"accessionNumber":["0001652044-26-000071"],"primaryDocument":["goog-20260630.htm"],"filingDate":["2026-07-23"]}}}`,
		"/archive/1652044/000165204426000071/goog-20260630_htm.xml": testdata(t, "goog_htm.xml"),
	}
}

type companyRow struct {
	Name, Source string
	Shares       int64
	AsOf         string
}

func company(t *testing.T, db *pgxpool.Pool, cik int64) companyRow {
	t.Helper()
	var r companyRow
	if err := db.QueryRow(context.Background(), `SELECT coalesce(name,''), coalesce(source_url,''),
		coalesce(shares_outstanding,0), coalesce(shares_as_of::text,'') FROM own_companies WHERE cik = $1`, cik).
		Scan(&r.Name, &r.Source, &r.Shares, &r.AsOf); err != nil {
		t.Fatalf("company %d: %v", cik, err)
	}
	return r
}

func TestShareCountsAddClasses(t *testing.T) {
	db := testutil.DB(t)
	stub := newSECStub(t, secFiles(t))
	if _, err := stub.shareCounts(db, ShareCountsSettings{}).
		Refresh(context.Background(), []int64{1652044, 1784570}, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	want := companyRow{"Alphabet Inc.", "https://www.sec.gov/Archives/edgar/data/1652044/000165204426000071/goog-20260630.htm", 12_230_000_000, "2026-07-15"}
	if got := company(t, db, 1652044); got != want {
		t.Errorf("GOOGL = %+v, want %+v", got, want)
	}
	// The 10-Q, not the newer 10-Q/A.
	want = companyRow{"BETA TECHNOLOGIES, INC.", "https://www.sec.gov/Archives/edgar/data/1784570/000162828026069152/bta-20260930.htm", 234_963_092, "2026-10-30"}
	if got := company(t, db, 1784570); got != want {
		t.Errorf("BETA = %+v, want %+v", got, want)
	}
}

func TestShareCountsUseBulkFirst(t *testing.T) {
	db := testutil.DB(t)
	stub := newSECStub(t, secFiles(t))
	sc := stub.shareCounts(db, ShareCountsSettings{})
	if _, err := sc.Refresh(context.Background(), []int64{1045810, 1045810}, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{framesQ3, framesQ2}; !slices.Equal(stub.asked, want) {
		t.Errorf("asked %v, want only %v", stub.asked, want)
	}
	want := companyRow{"NVIDIA CORP", "https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany&CIK=0001045810&type=10-Q", 24_100_000_000, "2026-08-21"}
	if got := company(t, db, 1045810); got != want {
		t.Errorf("NVDA = %+v, want %+v", got, want)
	}
	stub.asked = nil // under 7 days old: nothing to do
	if _, err := sc.Refresh(context.Background(), []int64{1045810}, day("2026-09-30"), nil); err != nil || len(stub.asked) != 0 {
		t.Errorf("second run: %v, asked %v", err, stub.asked)
	}
}

func TestShareCountsQuarterNotOutYet(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	delete(files, framesQ3)
	stub := newSECStub(t, files)
	if _, err := stub.shareCounts(db, ShareCountsSettings{}).
		Refresh(context.Background(), []int64{1045810}, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	if got := company(t, db, 1045810).Shares; got != 24_200_000_000 {
		t.Errorf("shares = %d", got)
	}
}

// A count read for one quarter says nothing about the next one.
func TestShareCountsSkipOnlySamePeriod(t *testing.T) {
	db := testutil.DB(t)
	stub := newSECStub(t, secFiles(t))
	sc := stub.shareCounts(db, ShareCountsSettings{})
	for _, period := range []string{"2026-09-30", "2026-12-31"} {
		stub.asked = nil
		if _, err := sc.Refresh(context.Background(), []int64{1784570}, day(period), nil); err != nil {
			t.Fatal(err)
		}
		if len(stub.asked) == 0 {
			t.Errorf("%s: nothing was asked for", period)
		}
	}
}

func TestShareCountsTooManyFailures(t *testing.T) {
	db := testutil.DB(t)
	for name, c := range map[string]struct {
		failing, fine int
		wantError     bool
	}{
		"19 of 19":   {19, 0, false},
		"10 of 20":   {10, 10, false},
		"11 of 20":   {11, 9, true},
		"bulk aside": {20, 0, true},
	} {
		files := secFiles(t)
		var ciks []int64
		for i := range c.failing + c.fine {
			cik := int64(100 + i)
			ciks = append(ciks, cik)
			files[fmt.Sprintf("/submissions/CIK%010d.json", cik)] = serverError
			if i >= c.failing { // a company with no report is read without failing
				files[fmt.Sprintf("/submissions/CIK%010d.json", cik)] = `{"name":"N","filings":{"recent":{}}}`
			}
		}
		if name == "bulk aside" { // companies answered in bulk are not filings tried
			var rows []string
			for i := range 30 {
				rows = append(rows, fmt.Sprintf(`{"cik":%d,"end":"2026-08-21","val":5}`, 500+i))
				ciks = append(ciks, int64(500+i))
			}
			files[framesQ3] = `{"data":[` + strings.Join(rows, ",") + `]}`
		}
		if _, err := db.Exec(context.Background(), `DELETE FROM own_companies`); err != nil {
			t.Fatal(err)
		}
		stub := newSECStub(t, files)
		sc := stub.shareCounts(db, ShareCountsSettings{Log: slog.New(slog.DiscardHandler)})
		_, err := sc.Refresh(context.Background(), ciks, day("2026-09-30"), nil)
		if (err != nil) != c.wantError {
			t.Errorf("%s: err = %v, want error %v", name, err, c.wantError)
		}
		var stored int
		if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_companies`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if want := len(ciks) - c.failing; stored != want {
			t.Errorf("%s: %d companies stored, want %d", name, stored, want)
		}
	}
}

// A missing submissions file or filing is a company without a count, not a
// failure.
func TestShareCountsNotFoundIsNoCount(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	delete(files, betaDoc)
	stub := newSECStub(t, files)
	ciks := []int64{1784570}
	for i := range 20 {
		ciks = append(ciks, int64(100+i))
	}
	if _, err := stub.shareCounts(db, ShareCountsSettings{}).
		Refresh(context.Background(), ciks, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	var empty int
	if err := db.QueryRow(context.Background(),
		`SELECT count(*) FROM own_companies WHERE shares_outstanding IS NULL`).Scan(&empty); err != nil || empty != 21 {
		t.Errorf("rows without a count = %d, %v, want 21", empty, err)
	}
	if got := company(t, db, 1784570).Name; got != "BETA TECHNOLOGIES, INC." {
		t.Errorf("name = %q", got)
	}
}

func TestShareCountsBulkFails(t *testing.T) {
	files := secFiles(t)
	files[framesQ3] = serverError
	_, err := newSECStub(t, files).shareCounts(testutil.DB(t), ShareCountsSettings{}).
		Refresh(context.Background(), []int64{1045810}, day("2026-09-30"), nil)
	var status *edgar.StatusError
	if !errors.As(err, &status) || status.Code != http.StatusInternalServerError {
		t.Errorf("err = %v, want the 500", err)
	}
}

// Partnership units come with decimals, and one odd row must not lose the rest.
func TestShareCountsOddBulkRows(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files[framesQ3] = `{"data":[{"cik":7,"entityName":"Fund LP","end":"2026-09-30","val":52104.271},` +
		`{"cik":8,"entityName":"Typo Inc","end":"2026-09-30","val":1e30},` +
		`{"cik":1045810,"entityName":"NVIDIA CORP","end":"2026-08-21","val":24100000000}]}`
	stub := newSECStub(t, files)
	if _, err := stub.shareCounts(db, ShareCountsSettings{}).
		Refresh(context.Background(), []int64{7, 8, 1045810}, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	for cik, want := range map[int64]int64{7: 52104, 1045810: 24_100_000_000} {
		if got := company(t, db, cik).Shares; got != want {
			t.Errorf("company %d = %d, want %d", cik, got, want)
		}
	}
}

// The count is stored as reported, beside the factor that turns it into the
// period's share units, and a rerun finds the same factor.
func TestShareCountsSplitAfterPeriod(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	filing := func(shares, instant string) string {
		return `<xbrl xmlns="http://www.xbrl.org/2003/instance" xmlns:dei="http://xbrl.sec.gov/dei/2026">` +
			`<context id="c"><entity><identifier>0001784570</identifier></entity><period><instant>` + instant +
			`</instant></period></context><dei:EntityCommonStockSharesOutstanding contextRef="c">` + shares +
			`</dei:EntityCommonStockSharesOutstanding></xbrl>`
	}
	files[betaDoc] = filing("400000000", "2026-10-30")
	stub := newSECStub(t, files)
	now := day("2026-11-15")
	sc := stub.shareCounts(db, ShareCountsSettings{Now: func() time.Time { return now }})
	if _, err := db.Exec(context.Background(), `INSERT INTO own_companies
		(cik, shares_outstanding, shares_as_of, period, checked_at)
		VALUES (1784570, 100000000, '2026-07-30', '2026-06-30', '2026-08-15')`); err != nil {
		t.Fatal(err)
	}
	run := func(period string, shares int64, asOf string, splitAfter float64) {
		t.Helper()
		if _, err := sc.Refresh(context.Background(), []int64{1784570}, day(period), nil); err != nil {
			t.Fatal(err)
		}
		var gotShares int64
		var gotAsOf, gotPeriod string
		var gotAfter float64
		if err := db.QueryRow(context.Background(), `SELECT shares_outstanding, shares_as_of::text, period::text, split_after
			FROM own_companies WHERE cik = 1784570`).Scan(&gotShares, &gotAsOf, &gotPeriod, &gotAfter); err != nil {
			t.Fatal(err)
		}
		if gotShares != shares || gotAsOf != asOf || gotPeriod != period || gotAfter != splitAfter {
			t.Errorf("%s: stored %d of %s for %s after %v", period, gotShares, gotAsOf, gotPeriod, gotAfter)
		}
		now = now.AddDate(0, 0, 8)
	}
	run("2026-09-30", 400_000_000, "2026-10-30", 4)
	run("2026-09-30", 400_000_000, "2026-10-30", 4)
	stub.mu.Lock()
	files[betaDoc] = filing("400000000", "2027-02-01")
	stub.mu.Unlock()
	run("2026-12-31", 400_000_000, "2027-02-01", 1)
}

func TestShareCountsSkipFailingCompany(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files["/submissions/CIK0000000005.json"] = `{"name":"No reports","filings":{"recent":{"form":["4"],` +
		`"accessionNumber":["x"],"primaryDocument":["x.xml"],"filingDate":["2026-01-01"]}}}`
	files["/submissions/CIK0000000004.json"] = serverError
	stub := newSECStub(t, files)
	var logged bytes.Buffer
	sc := stub.shareCounts(db, ShareCountsSettings{Log: slog.New(slog.NewTextHandler(&logged, nil))})
	if _, err := sc.Refresh(context.Background(), []int64{4, 5, 1784570}, day("2026-09-30"), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "cik=4") {
		t.Errorf("log = %q", logged.String())
	}
	if got := company(t, db, 1784570).Shares; got != 234_963_092 {
		t.Errorf("BETA = %d", got)
	}
	if got := company(t, db, 5).Shares; got != 0 {
		t.Errorf("company without reports = %d", got)
	}
	stub.asked = nil // a company without a count is left alone too
	if _, err := sc.Refresh(context.Background(), []int64{5}, day("2026-09-30"), nil); err != nil || len(stub.asked) != 0 {
		t.Errorf("second run: %v, asked %v", err, stub.asked)
	}
}

// malformed is a filing's data as the SEC sometimes serves it: near the end a
// closing tag lacks its ">".
func malformed(t *testing.T, instance string) string {
	t.Helper()
	whole, ok := strings.CutSuffix(strings.TrimSpace(instance), "</xbrl>")
	if !ok {
		t.Fatal("not an instance")
	}
	const tag = "cyd:CybersecurityRiskManagementProcessesTextBlock"
	return whole + "<" + tag + ">Text</" + tag + "\n<other/></xbrl>"
}

// A file that is broken at the SEC never gets better, so it is a report without
// a count. What came before the error is not used: classes may be missing.
func TestShareCountsMalformedReportHasNoCount(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files[betaDoc] = malformed(t, files[betaDoc])
	stub := newSECStub(t, files)
	var logged bytes.Buffer
	sc := stub.shareCounts(db, ShareCountsSettings{Log: slog.New(slog.NewTextHandler(&logged, nil))})
	unread, err := sc.Refresh(context.Background(), []int64{1784570, 1045810}, day("2026-09-30"), nil)
	if err != nil || unread != (Unread{Malformed: 1}) {
		t.Errorf("%+v, %v, want one malformed", unread, err)
	}
	if got := company(t, db, 1784570); got != (companyRow{Name: "BETA TECHNOLOGIES, INC."}) {
		t.Errorf("company = %+v, want only its name", got)
	}
	if got := company(t, db, 1045810).Shares; got != 24_100_000_000 {
		t.Errorf("NVDA = %d", got)
	}
	if n := strings.Count(logged.String(), "cik=1784570"); n != 1 {
		t.Errorf("logged %d times: %s", n, &logged)
	}
}

// When most reports are malformed, the reading of them is broken. They are then
// not stored as companies without a count, so the next run reads them again.
func TestShareCountsMostlyMalformed(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	var ciks []int64
	add := func(n int, document string) {
		for range n {
			cik := int64(100 + len(ciks))
			ciks = append(ciks, cik)
			files[fmt.Sprintf("/submissions/CIK%010d.json", cik)] = `{"name":"N","filings":{"recent":{"form":["10-Q"],` +
				`"accessionNumber":["1"],"primaryDocument":["a.htm"]}}}`
			files[fmt.Sprintf("/archive/%d/1/a_htm.xml", cik)] = document
		}
	}
	add(8, "<xbrl><broken</xbrl>")
	add(3, serverError)
	add(9, "<xbrl></xbrl>")
	sc := newSECStub(t, files).shareCounts(db, ShareCountsSettings{Log: slog.New(slog.DiscardHandler)})
	unread, err := sc.Refresh(context.Background(), ciks, day("2026-09-30"), nil)
	if err == nil || unread != (Unread{Failed: 3, Malformed: 8}) {
		t.Errorf("%+v, %v, want an error", unread, err)
	}
	var stored int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_companies`).Scan(&stored); err != nil || stored != 9 {
		t.Errorf("stored = %d, %v, want 9", stored, err)
	}
	// 10 of 20 are not most.
	if unread, err := sc.Refresh(context.Background(), append(ciks[1:11:11], ciks[11:]...), day("2026-12-31"), nil); err != nil {
		t.Errorf("%+v, %v", unread, err)
	}
}

// A count is worked out with the quarter's split, so it is read again when that
// is another one.
func TestShareCountsReadAgainForAnotherSplit(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files[framesQ2] = `{"data":[{"cik":7,"end":"2026-06-24","val":2000000},{"cik":9,"end":"2026-06-24","val":2000000}]}`
	files[framesQ3] = `{"data":[{"cik":8,"end":"2026-08-20","val":2000000},{"cik":9,"end":"2026-10-20","val":100000}]}`
	stub := newSECStub(t, files)
	sc := stub.shareCounts(db, ShareCountsSettings{
		Now: func() time.Time { return day("2026-12-20") }, Log: slog.New(slog.DiscardHandler),
	})
	ciks := []int64{7, 8, 9} // counted before the quarter, in it, and after it
	for i, c := range []struct {
		split float64
		read  bool
		want  []string
	}{
		{1, true, []string{"2000000 1", "2000000 1", "100000 0.05"}},
		{1, false, []string{"2000000 1", "2000000 1", "100000 0.05"}},
		{1.0 / 20, true, []string{"2000000 20", "- 1", "100000 1"}}, // nothing says which side of it 8's count is on
		{1.0 / 20, false, []string{"2000000 20", "- 1", "100000 1"}},
		{1, true, []string{"2000000 1", "2000000 1", "100000 0.05"}},
	} {
		stub.asked = nil
		if _, err := sc.Refresh(context.Background(), ciks, day("2026-09-30"),
			map[int64]float64{7: c.split, 8: c.split, 9: c.split}); err != nil {
			t.Fatal(err)
		}
		if read := len(stub.asked) > 0; read != c.read {
			t.Errorf("run %d: asked %v", i, stub.asked)
		}
		for j, cik := range ciks {
			var got string
			if err := db.QueryRow(context.Background(), `SELECT concat_ws(' ', coalesce(shares_outstanding::text, '-'), split_after)
				FROM own_companies WHERE cik = $1`, cik).Scan(&got); err != nil || got != c.want[j] {
				t.Errorf("run %d, company %d: %s, %v, want %s", i, cik, got, err, c.want[j])
			}
		}
	}
}

func TestShareCountsCutDownloadFails(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	files[betaDoc] = cutShort
	sc := newSECStub(t, files).shareCounts(db, ShareCountsSettings{Log: slog.New(slog.DiscardHandler)})
	unread, err := sc.Refresh(context.Background(), []int64{1784570}, day("2026-09-30"), nil)
	if err != nil || unread != (Unread{Failed: 1}) {
		t.Errorf("%+v, %v, want one failed", unread, err)
	}
	var stored int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM own_companies`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("stored = %d, %v, want 0", stored, err)
	}
}

func TestShareCountsStop(t *testing.T) {
	db := testutil.DB(t)
	files := secFiles(t)
	stub := newSECStub(t, files)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Canceled while the first company is being read.
	stub.onAsk = func(path string) {
		if strings.HasPrefix(path, "/submissions/") {
			cancel()
		}
	}
	sc := stub.shareCounts(db, ShareCountsSettings{})
	if _, err := sc.Refresh(ctx, []int64{1784570, 1652044}, day("2026-09-30"), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want canceled", err)
	}

	stub.mu.Lock()
	if len(stub.asked) != 3 { // two bulk answers and one company
		t.Errorf("asked %v after the cancel", stub.asked)
	}
	stub.mu.Unlock()
	// The canceled request may still be in the handler.
	stub.mu.Lock()
	stub.onAsk = nil
	delete(files, framesQ3)
	files[framesQ2] = "not json"
	stub.mu.Unlock()
	if _, err := stub.shareCounts(db, ShareCountsSettings{}).
		Refresh(context.Background(), []int64{1045810}, day("2026-09-30"), nil); err == nil {
		t.Error("a broken bulk answer gave no error")
	}
}
