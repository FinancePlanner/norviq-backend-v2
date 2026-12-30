package ownership

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/platform/edgar/thirteenf"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The SEC's file for each quarter, and what its own filings report on.
const (
	fileQ3 = "01sep2026-30nov2026_form13f.zip"
	fileQ2 = "01jun2026-31aug2026_form13f.zip"
	fileQ1 = "01mar2026-31may2026_form13f.zip"
	q3     = "2026-09-30"
	q2     = "2026-06-30"
	q1     = "2026-03-31"

	aaa    = "000000018"
	aaaNew = "000000026" // AAA's code after a change
	bbb    = "000000034"

	oldCode = "57142B104" // of one issuer; OpenFIGI no longer knows it
	newCode = "57142B203"
	zipDir  = "/files/structureddata/data/form-13f-data-sets/"
)

// filed is one 13F filing. Its type is 13F-HR unless amendment is set.
type filed struct {
	cik, name, typ, amendment, period, on string
	accession                             string // the next free one if empty
	rows                                  []held
}

type held struct {
	code          string
	shares, value int64
	option        string
}

// own is a holding at $10 a share.
func own(code string, shares int64) held { return held{code: code, shares: shares, value: shares * 10} }

// hr is an original filing, 40 days after the period.
func hr(cik, period string, rows ...held) filed {
	return filed{cik: cik, period: period, on: day(period).AddDate(0, 0, 40).Format(time.DateOnly), rows: rows}
}

// crowd is n managers, numbered from 101, with the same holdings.
func crowd(n int, period string, rows ...held) []filed {
	out := make([]filed, n)
	for i := range out {
		out[i] = hr(strconv.Itoa(101+i), period, rows...)
	}
	return out
}

var accessions int

func zipOf(t *testing.T, filings []filed) string {
	t.Helper()
	tables := map[string]*strings.Builder{}
	for name, header := range map[string]string{
		"SUBMISSION.tsv": "ACCESSION_NUMBER\tFILING_DATE\tSUBMISSIONTYPE\tCIK\tPERIODOFREPORT\n",
		"COVERPAGE.tsv":  "ACCESSION_NUMBER\tAMENDMENTTYPE\tFILINGMANAGER_NAME\n",
		"INFOTABLE.tsv":  "ACCESSION_NUMBER\tNAMEOFISSUER\tCUSIP\tVALUE\tSSHPRNAMT\tSSHPRNAMTTYPE\tPUTCALL\n",
	} {
		tables[name] = &strings.Builder{}
		tables[name].WriteString(header)
	}
	for i := range filings {
		f := &filings[i]
		accessions++
		accession := cmp.Or(f.accession, fmt.Sprintf("0000000000-26-%06d", accessions))
		typ := f.typ
		if typ == "" {
			typ = "13F-HR"
			if f.amendment != "" {
				typ = "13F-HR/A"
			}
		}
		name := f.name
		if name == "" {
			name = "MANAGER " + f.cik
		}
		const secDate = "02-Jan-2006"
		fmt.Fprintf(tables["SUBMISSION.tsv"], "%s\t%s\t%s\t%010s\t%s\n",
			accession, day(f.on).Format(secDate), typ, f.cik, day(f.period).Format(secDate))
		fmt.Fprintf(tables["COVERPAGE.tsv"], "%s\t%s\t%s\n", accession, f.amendment, name)
		for _, r := range f.rows {
			fmt.Fprintf(tables["INFOTABLE.tsv"], "%s\tISSUER\t%s\t%d\t%d\tSH\t%s\n", accession, r.code, r.value, r.shares, r.option)
		}
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, table := range tables {
		e, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write([]byte(table.String())); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// toStub sends every request to the stub, as links always name the SEC's host.
type toStub struct {
	base *url.URL
	next http.RoundTripper
}

func (s toStub) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = s.base.Scheme, s.base.Host
	return s.next.RoundTrip(r)
}

// world is an importer with a stub SEC and a stub OpenFIGI, which know AAA
// (company 1, 1,000,000 shares) and BBB (company 2).
type world struct {
	t    *testing.T
	db   *pgxpool.Pool
	sec  *secStub
	figi *figiStub
	im   *Importer
	dir  string
	logs *bytes.Buffer
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return newWorldOn(t, testutil.DB(t))
}

func newWorldOn(t *testing.T, db *pgxpool.Pool) *world {
	t.Helper()
	w := &world{t: t, db: db, figi: newFigiStub(t), dir: t.TempDir(), logs: &bytes.Buffer{}}
	w.figi.answers[aaa] = match("AAA", "Common Stock")
	w.figi.answers[aaaNew] = match("AAA", "Common Stock")
	w.figi.answers[bbb] = match("BBB", "Common Stock")
	w.figi.tickers = `{"fields":["cik","ticker"],"data":[[1,"AAA"],[2,"BBB"]]}`
	w.sec = newSECStub(t, map[string]string{
		framesQ3: `{"data":[{"cik":1,"entityName":"A Inc","end":"2026-10-20","val":1000000}]}`,
	})
	base, err := url.Parse(w.sec.url)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(w.logs, nil))
	now := func() time.Time { return day("2026-12-20") }
	w.im = NewImporter(w.db, ImporterSettings{
		SEC: edgar.New(edgar.Settings{
			HTTP:   &http.Client{Transport: toStub{base: base, next: w.sec.http.Transport}},
			MinGap: time.Nanosecond, RetryWait: time.Nanosecond,
		}),
		PageURL:     w.sec.url + "/page",
		Securities:  w.figi.securities(w.db, SecuritiesSettings{Now: now, Log: log}),
		ShareCounts: w.sec.shareCounts(w.db, ShareCountsSettings{Now: now, Log: log}),
		Now:         now,
		Log:         log,
	})
	return w
}

// publish puts a file on the SEC's page.
func (w *world) publish(name string, filings ...[]filed) {
	w.t.Helper()
	w.sec.files[zipDir+name] = zipOf(w.t, slices.Concat(filings...))
	w.sec.files["/page"] += `<a href="` + zipDir + name + `">13F</a>`
}

func (w *world) run(opts ImportOptions) (Report, error) {
	if opts.Dir == "" {
		opts.Dir = w.dir
	}
	if opts.Quarters == 0 {
		opts.Quarters = 2
	}
	return w.im.Run(w.t.Context(), opts)
}

func (w *world) mustRun(opts ImportOptions) Report {
	w.t.Helper()
	r, err := w.run(opts)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// downloads counts the requests for the file of the third quarter.
func (w *world) downloads() int {
	n := 0
	for _, p := range w.sec.asked {
		if p == zipDir+fileQ3 {
			n++
		}
	}
	return n
}

// lines is the result of a query that returns one text column.
func (w *world) lines(query string) []string {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(), query)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s *string
		if err := rows.Scan(&s); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, deref(s))
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) want(what, query string, want ...string) {
	w.t.Helper()
	if got := w.lines(query); !slices.Equal(got, want) {
		w.t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// wantHistory checks a holder's shares of AAA, oldest period first.
func (w *world) wantHistory(manager, want string) {
	w.t.Helper()
	w.want("AAA held by "+manager,
		`SELECT shares::text FROM own_holders WHERE symbol = 'AAA' AND manager_id = '`+manager+`'`, want)
}

// wantChange checks AAA's change columns for a quarter: percent, added, reduced,
// opened, exited, did not report, split.
func (w *world) wantChange(period, want string) {
	w.t.Helper()
	w.want("AAA change to "+period, `SELECT concat_ws(' ', coalesce(round(change_percent::numeric, 2)::text, '-'),
		coalesce(added::text, '-'), coalesce(reduced::text, '-'), coalesce(opened::text, '-'),
		coalesce(exited::text, '-'), coalesce(did_not_report::text, '-'), split_factor)
		FROM own_stock_quarters WHERE symbol = 'AAA' AND period = '`+period+`'`, want)
}

func (w *world) dump() map[string][]string {
	w.t.Helper()
	out := map[string][]string{}
	for _, table := range []string{"own_securities", "own_companies", "own_stocks", "own_stock_quarters", "own_holders", "own_managers"} {
		out[table] = w.lines(`SELECT x::text FROM ` + table + ` x ORDER BY 1`)
	}
	return out
}

func TestImportTwiceIsTheSame(t *testing.T) {
	w := newWorld(t)
	q3Filings, q2Filings := crowd(60, q3, own(aaa, 100), own(bbb, 7), own("000000091", 3)), crowd(55, q2, own(aaa, 90), own(bbb, 7))
	for i := range q3Filings {
		// Many equal holdings: which 50 are kept must not depend on chance.
		q3Filings[i].rows = append(q3Filings[i].rows, held{code: "000000083", shares: int64(i + 1), value: int64(i*13 + 5)})
	}
	w.publish(fileQ3, q3Filings)
	w.publish(fileQ2, q2Filings)
	r := w.mustRun(ImportOptions{})
	if r.Skipped || r.Stocks != 2 || r.Holders < 100 || r.PeakBytes == 0 ||
		!slices.EqualFunc(r.Periods, []time.Time{day(q2), day(q3)}, time.Time.Equal) {
		t.Errorf("report = %+v", r)
	}
	first := w.dump()
	for range 3 {
		w.mustRun(ImportOptions{Force: true})
		if again := w.dump(); !reflect.DeepEqual(first, again) {
			t.Fatalf("a second run changed the rows:\n%v\n%v", first, again)
		}
	}
	w.want("imports", `SELECT concat_ws(' ', newest_file, periods, rule_version) FROM own_imports ORDER BY id LIMIT 1`,
		fileQ3+" {2026-06-30,2026-09-30} 6")
	w.want("stocks", `SELECT concat_ws(' ', symbol, name, kind, cik, shares_outstanding, shares_as_of) FROM own_stocks ORDER BY 1`,
		"AAA N AAA common 1 1000000 2026-10-20", "BBB N BBB common 2")
	if n := w.downloads(); n != 1 {
		t.Errorf("a finished zip was downloaded %d times", n)
	}
}

func TestImportSkipsWhenNothingNew(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	w.publish(fileQ1, crowd(5, q1, own(aaa, 80)))
	w.mustRun(ImportOptions{})

	empty := t.TempDir()
	w.sec.asked = nil
	if r := w.mustRun(ImportOptions{Dir: empty}); !r.Skipped {
		t.Errorf("report = %+v, want skipped", r)
	}
	if !slices.Equal(w.sec.asked, []string{"/page"}) {
		t.Errorf("asked the SEC for %q", w.sec.asked)
	}
	// Another number of periods is another result, and only the last run counts.
	for _, quarters := range []int{3, 2} {
		if r := w.mustRun(ImportOptions{Quarters: quarters}); r.Skipped || len(r.Periods) != quarters {
			t.Errorf("%d quarters: report = %+v", quarters, r)
		}
	}
	if _, err := w.db.Exec(t.Context(), `UPDATE own_imports SET rule_version = 0`); err != nil {
		t.Fatal(err)
	}
	if r := w.mustRun(ImportOptions{}); r.Skipped {
		t.Error("skipped although the rules changed")
	}
}

func TestImportFailureKeepsOldNumbers(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	w.publish(fileQ1, crowd(5, q1, own(aaa, 80)))
	w.mustRun(ImportOptions{})
	before := w.dump()

	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	whole := w.sec.files[zipDir+fileQ3]
	w.sec.files[zipDir+fileQ3] = busy
	var status *edgar.StatusError
	if _, err := w.run(ImportOptions{}); !errors.As(err, &status) || status.Code != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want the 503", err)
	}
	if n := w.downloads(); n != 4 {
		t.Errorf("tried %d times", n)
	}
	// Nor does a run that fails after matching the codes and before the write.
	w.sec.files[zipDir+fileQ3] = whole
	w.sec.files[framesQ3] = serverError
	if _, err := w.run(ImportOptions{}); err == nil {
		t.Fatal("no share counts, and no error")
	}
	after := w.dump()
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a failed run changed the rows:\n%v\n%v", before, after)
	}
	w.want("imports", `SELECT newest_file FROM own_imports`, fileQ2)

	// The next run finds the SEC well again and starts where this one stopped.
	delete(w.sec.files, framesQ3)
	if r := w.mustRun(ImportOptions{}); r.Skipped {
		t.Error("the run after a failed one was skipped")
	}
	w.want("newest", `SELECT newest_file FROM own_imports ORDER BY id DESC LIMIT 1`, fileQ3)
	w.want("shares", `SELECT shares::text FROM own_stock_quarters ORDER BY period`, "450", "500")
	if n := w.downloads(); n != 5 {
		t.Errorf("asked for the file %d times, want the 4 busy answers and one download", n)
	}
}

func TestFailureAtTheLastStatementKeepsOldNumbers(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	w.publish(fileQ1, crowd(5, q1, own(aaa, 80)))
	w.mustRun(ImportOptions{})
	before := w.dump()
	if _, err := w.db.Exec(t.Context(), `ALTER TABLE own_imports ADD CONSTRAINT refuse CHECK (newest_file <> '`+fileQ3+`')`); err != nil {
		t.Fatal(err)
	}
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	if _, err := w.run(ImportOptions{}); err == nil || !strings.Contains(err.Error(), "refuse") {
		t.Fatalf("err = %v, want the refused import row", err)
	}
	after := w.dump()
	for _, table := range []string{"own_securities", "own_companies"} { // not shown, and saved as they are read
		delete(before, table)
		delete(after, table)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the rows changed:\n%v\n%v", before, after)
	}
}

func TestLateFilingLandsInItsQuarter(t *testing.T) {
	w := newWorld(t)
	late := hr("900", q2, own(aaa, 1000))
	late.on = "2026-10-15"
	more := hr("101", q2, own(aaa, 5))
	more.amendment, more.on = "NEW HOLDINGS", "2026-10-15"
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), []filed{late, more})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	w.mustRun(ImportOptions{})
	w.want("quarters", `SELECT concat_ws(' ', period, shares, price, filers) FROM own_stock_quarters ORDER BY period`,
		"2026-06-30 1455 10 6", "2026-09-30 500 10 5")
	w.wantHistory("900", "{1000,NULL}")
	w.wantHistory("101", "{95,100}")
	w.wantChange(q3, "9.89 5 0 0 0 1 1")
	w.wantChange(q2, "- - - - - - 1")
}

func TestFilingInTwoFilesCountsOnce(t *testing.T) {
	w := newWorld(t)
	twice := hr("900", q2, own(aaa, 1000))
	twice.accession = "0000000900-26-000001"
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), []filed{twice})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)), []filed{twice})
	w.mustRun(ImportOptions{})
	w.wantHistory("900", "{1000,NULL}")
}

// An amendment in a file that is not read for its period must not replace the
// original.
func TestFilingInAnOlderFileIsIgnored(t *testing.T) {
	w := newWorld(t)
	stray := hr("101", q3, own(aaa, 7))
	stray.amendment, stray.on = "RESTATEMENT", "2026-12-01"
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)), []filed{stray})
	w.mustRun(ImportOptions{})
	w.wantHistory("101", "{90,100}")
}

func TestUnfinishedQuarterIsHidden(t *testing.T) {
	w := newWorld(t)
	early := crowd(5, "2026-12-31", own(aaa, 777))
	older := crowd(5, q1, own(aaa, 555))
	for i := range early {
		early[i].on, older[i].on = "2026-11-30", "2026-11-30"
	}
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), early, older)
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	r := w.mustRun(ImportOptions{})
	if len(r.Periods) != 2 {
		t.Errorf("periods = %v", r.Periods)
	}
	w.want("quarters", `SELECT concat_ws(' ', period, shares) FROM own_stock_quarters ORDER BY period`,
		"2026-06-30 450", "2026-09-30 500")
	w.wantHistory("101", "{90,100}")
}

func TestTopFiftyKeepsLeavers(t *testing.T) {
	w := newWorld(t)
	seller := hr("901", q3, own(bbb, 1))
	notice := hr("902", q3)
	notice.typ = "13F-NT"
	w.publish(fileQ3, crowd(60, q3, own(aaa, 100), own(bbb, 1)), []filed{seller, notice, hr("903", q3, own(aaa, 1))})
	w.publish(fileQ2, crowd(60, q2, own(aaa, 100)),
		[]filed{hr("901", q2, own(aaa, 5000)), hr("902", q2, own(aaa, 4000)), hr("903", q2, own(aaa, 1))})
	w.mustRun(ImportOptions{})
	w.wantHistory("901", "{5000,0}")
	w.wantHistory("902", "{4000,NULL}")
	w.want("leavers' books", `SELECT concat_ws(' ', manager_id, book_percent) FROM own_holders
		WHERE manager_id IN ('901', '902') ORDER BY 1`, "901 0", "902")
	// The 50 of now, and of the 50 before, those not among them.
	w.want("holders", `SELECT count(*)::text FROM own_holders WHERE symbol = 'AAA'`, "52")
	w.want("the smallest", `SELECT manager_id FROM own_holders WHERE manager_id = '903'`)
	w.want("unnamed holders", `SELECT manager_id FROM own_holders h
		WHERE NOT EXISTS (SELECT 1 FROM own_managers m WHERE m.id = h.manager_id)`)
	w.want("managers without holdings", `SELECT id FROM own_managers m
		WHERE NOT EXISTS (SELECT 1 FROM own_holders h WHERE m.id = h.manager_id)`)
}

func TestTwoCodesOneSymbol(t *testing.T) {
	w := newWorld(t)
	both := hr("900", q3, own(aaa, 30), own(aaaNew, 12))
	both.name = "CAF\xe9 CAPITAL" // Postgres takes only valid UTF-8
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), []filed{both},
		[]filed{hr("910", q3, own(aaaNew, 1)), hr("911", q3, own(aaaNew, 1)), hr("912", q3, own(aaaNew, 1)), hr("913", q3, own(aaaNew, 1))})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 100)))
	r := w.mustRun(ImportOptions{})
	if r.Stocks != 1 {
		t.Errorf("stocks = %d", r.Stocks)
	}
	w.want("newest", `SELECT concat_ws(' ', symbol, shares, filers) FROM own_stock_quarters WHERE period = '2026-09-30'`, "AAA 546 10")
	w.wantHistory("900", "{NULL,42}")
	w.want("book", `SELECT book_percent::text FROM own_holders WHERE manager_id = '900'`, "100")
	w.want("name", `SELECT name FROM own_managers WHERE id = '900'`, "CAF CAPITAL")
}

func TestCodeChangeIsNotAnExit(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(6, q3, own(aaaNew, 110)))
	w.publish(fileQ2, crowd(6, q2, own(aaa, 100)))
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "10.00 6 0 0 0 0 1")
	w.wantHistory("101", "{100,110}")
}

// A reverse split usually comes with a new code. Nobody bought or sold.
func TestCodeChangeWithAReverseSplit(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(12, q3, held{code: aaaNew, shares: 100, value: 4000}))
	w.publish(fileQ2, crowd(12, q2, own(aaa, 400)))
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "0.00 0 0 0 0 0 0.25")
	w.wantHistory("101", "{100,100}")
}

// at is a holding at a given price.
func at(code string, price, shares int64) held {
	return held{code: code, shares: shares, value: shares * price}
}

// After a reverse split OpenFIGI may not know the old code anymore. It is still
// the same stock.
func TestRetiredCodeJoinsItsStock(t *testing.T) {
	w := newWorld(t)
	w.figi.answers[newCode] = match("AAA", "Common Stock")
	// A tenth of the filers are early or late with the code.
	w.publish(fileQ3, crowd(20, q3, at(newCode, 40, 100)), []filed{hr("900", q3, at(newCode, 40, 150)), hr("901", q3, at(oldCode, 10, 400))})
	w.publish(fileQ2, crowd(20, q2, at(oldCode, 10, 400)), []filed{hr("900", q2, at(newCode, 40, 100)), hr("901", q2, at(oldCode, 10, 400))})
	w.publish(fileQ1, crowd(20, q1, at(oldCode, 10, 200)))
	w.mustRun(ImportOptions{Quarters: 3})
	w.want("change", `SELECT concat_ws(' ', period, split_factor, exited, opened, abs(change_percent) < 25)
		FROM own_stock_quarters WHERE symbol = 'AAA' AND period > '2026-03-31' ORDER BY 1`,
		"2026-06-30 1 0 0 f", "2026-09-30 0.25 0 0 t")
	w.wantHistory("101", "{50,100,100}")
	if got := w.logs.String(); strings.Contains(got, "57142B") || !strings.Contains(got, "joined_codes=1") {
		t.Errorf("logs = %s", got)
	}
}

// TestJoinRule has the filers of the codes of one issuer before and after, and
// what OpenFIGI says of each. AAA is the stock with the new code.
func TestJoinRule(t *testing.T) {
	const other, another = "57142B112", "57142B401"
	common, second := match("AAA", "Common Stock"), match("BBB", "Common Stock")
	warrant, refused, unknown := match("AAAW", "Equity WRT"), `{"error":"refused"}`, ""
	type code struct {
		code, answer string
		then, now    int
	}
	for name, c := range map[string]struct {
		codes []code
		join  bool
	}{
		"Marqeta":                    {[]code{{oldCode, unknown, 180, 10}, {newCode, common, 19, 199}}, true},
		"a refused old code":         {[]code{{oldCode, refused, 100, 0}, {newCode, common, 0, 90}}, true},
		"at the limits":              {[]code{{oldCode, unknown, 40, 10}, {newCode, common, 10, 40}}, true},
		"too many still on the old":  {[]code{{oldCode, unknown, 40, 11}, {newCode, common, 0, 40}}, false},
		"too many before on the new": {[]code{{oldCode, unknown, 40, 0}, {newCode, common, 11, 40}}, false},
		"four filers before":         {[]code{{oldCode, unknown, 4, 0}, {newCode, common, 0, 90}}, false},
		"four filers now":            {[]code{{oldCode, unknown, 90, 0}, {newCode, common, 0, 4}, {other, second, 9, 9}}, false},
		"the new was larger before":  {[]code{{oldCode, unknown, 10, 0}, {newCode, common, 10, 90}}, false},
		"the old is larger now":      {[]code{{oldCode, unknown, 90, 20}, {newCode, common, 5, 20}}, false},
		"the old is another stock":   {[]code{{oldCode, second, 90, 0}, {newCode, common, 0, 90}}, false},
		"the old is known":           {[]code{{oldCode, common, 90, 0}, {newCode, common, 0, 90}}, false},
		"the new is an ADR":          {[]code{{oldCode, unknown, 90, 0}, {newCode, match("AAA", "ADR"), 0, 90}}, false},
		"another issuer":             {[]code{{"57142C102", unknown, 90, 0}, {newCode, common, 0, 90}}, false},

		"unknown warrant, old common known":   {[]code{{oldCode, common, 100, 12}, {other, unknown, 50, 0}, {newCode, common, 0, 90}}, false},
		"unknown warrant, old common unknown": {[]code{{oldCode, unknown, 100, 12}, {other, unknown, 50, 0}, {newCode, common, 0, 90}}, false},
		"unknown warrant, old common stays":   {[]code{{oldCode, unknown, 100, 60}, {other, unknown, 50, 0}, {newCode, common, 0, 90}}, false},
		"known common stays":                  {[]code{{oldCode, common, 100, 60}, {other, unknown, 50, 0}, {newCode, common, 0, 90}}, false},
		"unknown code that stays":             {[]code{{oldCode, unknown, 100, 0}, {other, unknown, 5, 5}, {newCode, common, 0, 90}}, false},
		"refused code that stays":             {[]code{{oldCode, unknown, 100, 0}, {other, refused, 5, 5}, {newCode, common, 0, 90}}, false},
		"small unknown code":                  {[]code{{oldCode, unknown, 100, 0}, {other, unknown, 4, 4}, {newCode, common, 0, 90}}, true},
		"known warrant leaves":                {[]code{{oldCode, unknown, 100, 0}, {other, warrant, 50, 0}, {newCode, common, 0, 90}}, true},
		"known warrant stays":                 {[]code{{oldCode, unknown, 100, 0}, {other, warrant, 50, 50}, {newCode, common, 0, 90}}, true},
		"second share class stays":            {[]code{{oldCode, unknown, 100, 0}, {other, second, 50, 50}, {newCode, common, 0, 90}}, true},
		"second new common":                   {[]code{{oldCode, unknown, 100, 0}, {another, second, 0, 60}, {newCode, common, 0, 90}}, false},
		"unknown second new":                  {[]code{{oldCode, unknown, 100, 0}, {another, unknown, 1, 5}, {newCode, common, 0, 90}}, false},
		"refused second new":                  {[]code{{oldCode, unknown, 100, 0}, {another, refused, 0, 60}, {newCode, common, 0, 90}}, false},
		"known warrant is new":                {[]code{{oldCode, unknown, 100, 0}, {another, warrant, 0, 60}, {newCode, common, 0, 90}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			now, then := crowd(200, q3), crowd(200, q2)
			for _, x := range c.codes {
				w.figi.answers[x.code] = x.answer
				for i := range x.then {
					then[i].rows = append(then[i].rows, at(x.code, 10, 400))
				}
				for i := range x.now {
					now[i].rows = append(now[i].rows, at(x.code, 40, 100))
				}
			}
			w.publish(fileQ3, now)
			w.publish(fileQ2, then)
			w.mustRun(ImportOptions{})
			want := "joined_codes=0"
			if c.join {
				want = "joined_codes=1"
			}
			if got := w.logs.String(); !strings.Contains(got, want) {
				t.Errorf("no %s in the log: %s", want, got)
			}
		})
	}
}

func TestVanguardsMoveIsNotAnExit(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ2, crowd(5, q2, own(aaa, 100)), []filed{
		{cik: "2100119", name: "VANGUARD CAPITAL MGMT", period: q2, on: "2026-08-10", rows: []held{own(aaa, 700)}},
		{cik: "2100121", name: "VANGUARD PORTFOLIO MGMT", period: q2, on: "2026-08-10", rows: []held{own(aaa, 350)}},
	})
	w.publish(fileQ1, crowd(5, q1, own(aaa, 100)), []filed{
		{cik: "102909", name: "VANGUARD GROUP INC", period: q1, on: "2026-05-10", rows: []held{own(aaa, 1000)}},
	})
	w.mustRun(ImportOptions{})
	w.wantChange(q2, "3.33 1 0 0 0 0 1")
	w.wantHistory("vanguard", "{1000,1050}")
	w.want("name", `SELECT name FROM own_managers WHERE id = 'vanguard'`, "Vanguard")
	// The number of filers counts filings' managers, not groups.
	w.want("filers", `SELECT filers::text FROM own_stock_quarters ORDER BY period`, "6", "7")
	if strings.Contains(w.logs.String(), "level=WARN") {
		t.Errorf("logs = %s", w.logs)
	}
}

func TestJanusHendersonsMoveIsNotAnExit(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), []filed{hr("1274173", q3, own(aaa, 1050))})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 100)), []filed{hr("2146052", q2, own(aaa, 1000))})
	w.publish(fileQ1, crowd(5, q1, own(aaa, 100)), []filed{hr("1274173", q1, own(aaa, 900))})
	w.mustRun(ImportOptions{Quarters: 3})
	w.wantChange(q3, "3.33 1 0 0 0 0 1")
	w.wantChange(q2, "7.14 1 0 0 0 0 1")
	w.wantHistory("janus-henderson", "{900,1000,1050}")
	w.want("name", `SELECT name FROM own_managers WHERE id = 'janus-henderson'`, "Janus Henderson")
}

// 4:1 in the older quarter and 2:1 in the newest.
func TestSplitPutsHistoryInNewUnits(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(12, q3, at(aaa, 5, 800)), []filed{hr("901", q3, at(aaa, 5, 960))})
	w.publish(fileQ2, crowd(12, q2, at(aaa, 10, 400)), []filed{hr("900", q2, at(aaa, 10, 8000)), hr("901", q2, at(aaa, 10, 400))})
	w.publish(fileQ1, crowd(12, q1, at(aaa, 40, 100)), []filed{hr("900", q1, at(aaa, 40, 2000)), hr("901", q1, at(aaa, 40, 100))})
	w.mustRun(ImportOptions{Quarters: 3})
	w.wantHistory("101", "{800,800,800}")
	w.wantHistory("901", "{800,800,960}")
	w.wantHistory("900", "{16000,16000,NULL}")
	w.wantChange(q2, "0.00 0 0 0 0 0 4")
	w.wantChange(q3, "1.54 1 0 0 0 1 2")
	w.want("as reported", `SELECT concat_ws(' ', shares, price) FROM own_stock_quarters ORDER BY period`,
		"3300 40", "13200 10", "10560 5")
}

func TestSmallHoldingNeverBecomesZero(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(12, q3, at(aaa, 40, 100)))
	w.publish(fileQ2, crowd(12, q2, at(aaa, 10, 400)), []filed{hr("900", q2, at(aaa, 10, 1))})
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "0.00 0 0 0 0 1 0.25")
	w.wantHistory("900", "{1,NULL}")
}

func TestPriceNeedsFiveFilers(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(4, q2, own(aaa, 100)))
	w.mustRun(ImportOptions{})
	w.want("prices", `SELECT concat_ws(' ', period, filers, shares, coalesce(price::text, '-')) FROM own_stock_quarters ORDER BY 1`,
		"2026-06-30 4 400 -", "2026-09-30 5 500 10")
}

func TestShareCountInTheNewestUnits(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(12, q3, held{code: aaa, shares: 400, value: 4000}, own(bbb, 5)))
	w.publish(fileQ2, crowd(12, q2, held{code: aaa, shares: 100, value: 4000}, own(bbb, 5)))
	// Counted before the split of the newest quarter.
	w.sec.files[framesQ3] = `{"data":[{"cik":1,"entityName":"A Inc","end":"2026-06-20","val":1000000},
		{"cik":2,"entityName":"B Inc","end":"2026-10-20","val":2000000}]}`
	w.mustRun(ImportOptions{})
	w.want("shares outstanding", `SELECT concat_ws(' ', symbol, shares_outstanding) FROM own_stocks ORDER BY 1`,
		"AAA 4000000", "BBB 2000000")
}

// Lent shares are counted twice, but not by more than half. The company's own
// count is then wrong.
func TestImpossibleShareCountIsNotUsed(t *testing.T) {
	const fund = "000000117"
	for _, c := range []struct {
		aaa, bbb int64 // the shares of each of 10 managers
		cikOfBBB int
		out      string
		unusable int
	}{
		{149_000, 0, 2, "1000000 2026-10-20 t", 0},
		{150_000, 0, 2, "1000000 2026-10-20 t", 0},
		{151_000, 0, 2, "- - f", 1},
		// Two share classes are one company.
		{100_000, 51_000, 1, "- - f", 1},
		{100_000, 49_000, 1, "1000000 2026-10-20 t", 0},
		{100_000, 51_000, 2, "1000000 2026-10-20 t", 0},
	} {
		w := newWorld(t)
		w.figi.tickers = fmt.Sprintf(`{"fields":["cik","ticker"],"data":[[1,"AAA"],[%d,"BBB"],[1,"FUND"]]}`, c.cikOfBBB)
		w.figi.answers[fund] = match("FUND", "ETP") // its units are not the company's shares
		w.publish(fileQ3, crowd(10, q3, own(aaa, c.aaa), own(bbb, max(c.bbb, 1)), own(fund, 1_000_000)))
		w.publish(fileQ2, crowd(10, q2, own(aaa, 900_000), own(bbb, 1), own(fund, 1_000_000)))
		w.mustRun(ImportOptions{})
		w.want(fmt.Sprintf("count for %+v", c), `SELECT DISTINCT concat_ws(' ', coalesce(shares_outstanding::text, '-'),
			coalesce(shares_as_of::text, '-'), source_url IS NOT NULL) FROM own_stocks WHERE kind = 'common' AND cik = 1`, c.out)
		if want := fmt.Sprintf("unusable_counts=%d", c.unusable); !strings.Contains(w.logs.String(), want) {
			t.Errorf("%+v: no %q in the log: %s", c, want, w.logs)
		}
	}
}

func TestBookPercentIgnoresOptions(t *testing.T) {
	w := newWorld(t)
	const other, rare = "000000083", "000000091" // no stock, and held by one manager only
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100), held{code: other, shares: 10, value: 300}), []filed{hr("900", q3,
		// The value is in thousands by mistake; the median price is $10.
		held{code: aaa, shares: 100, value: 1},
		held{code: aaa, shares: 100_000, value: 1_000_000, option: "Call"},
		held{code: bbb, shares: 100_000, value: 1_000_000, option: "Put"},
		held{code: other, shares: 100, value: 3000},
		own(rare, 5000),
		own(bbb, 5000), // a stock with five filers last quarter only
	)})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 100), own(bbb, 1)))
	w.mustRun(ImportOptions{})
	w.want("book", `SELECT book_percent::text FROM own_holders WHERE manager_id = '900'`, "25")
	w.wantHistory("900", "{NULL,100}")
}

func TestOnlyCoveredKindsBecomeStocks(t *testing.T) {
	w := newWorld(t)
	kinds := map[string]string{
		"000000117": match("ADR", "ADR"), "000000125": match("ETF", "ETP"), "000000133": match("WAR", "Equity WRT"),
		// One symbol under two kinds is common.
		"000000141": match("MIX", "ADR"), "000000158": match("MIX", "Common Stock"),
		"000000166": `{"error":"refused"}`, "000000174": "",
	}
	w.figi.tickers = `{"fields":["cik","ticker"],"data":[[1,"AAA"],[2,"BBB"],[3,"MIX"],[1,"ADR"]]}`
	rows := []held{own(aaa, 100)}
	for code, answer := range kinds {
		w.figi.answers[code] = answer
		rows = append(rows, own(code, 10))
	}
	slices.SortFunc(rows, func(a, b held) int { return strings.Compare(a.code, b.code) })
	w.publish(fileQ3, crowd(5, q3, rows...), []filed{hr("900", q3, own(aaa, 1), own(bbb, 1))})
	w.publish(fileQ2, crowd(4, q2, rows...), crowd(5, q2, own(bbb, 1)))
	w.mustRun(ImportOptions{})
	// BBB had five filers last quarter and has one now.
	// An ADR has other units than its company's share count.
	w.want("stocks", `SELECT concat_ws(' ', symbol, kind, cik, shares_outstanding) FROM own_stocks ORDER BY 1`,
		"AAA common 1 1000000", "ADR adr 1", "ETF etf", "MIX common 3")
	w.want("quarters", `SELECT DISTINCT symbol FROM own_stock_quarters ORDER BY 1`, "AAA", "ADR", "ETF", "MIX")
	w.want("holders", `SELECT DISTINCT symbol FROM own_holders ORDER BY 1`, "AAA", "ADR", "ETF", "MIX")
	if sent := w.figi.sent(); sent[0] != aaa || !slices.Contains(sent, bbb) {
		t.Errorf("asked OpenFIGI for %q, want the most held first", sent)
	}
	if got := w.logs.String(); strings.Contains(got, "0000000") {
		t.Errorf("a security code in the log: %s", got)
	}
	if want := "companies_without_count=1"; !strings.Contains(w.logs.String(), want) {
		t.Errorf("no %s in the log: %s", want, w.logs)
	}
}

func TestQuarterWithoutHolders(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(5, q2, own(bbb, 100)))
	w.publish(fileQ1, crowd(5, q1, own(aaa, 50)))
	w.mustRun(ImportOptions{Quarters: 3})
	w.want("quarters", `SELECT period::text FROM own_stock_quarters ORDER BY 1`, q1, q3)
	w.wantChange(q3, "- - - - - - 1")
	w.wantHistory("101", "{50,0,100}")
}

// A stock with few filers before is new, as after a spin-off. What it had then
// says nothing about buying.
func TestNoChangeForANewStock(t *testing.T) {
	for before, want := range map[int]string{25: "- - - - - - 1", 26: "9900.00 26 0 0 0 0 1"} {
		w := newWorld(t)
		w.publish(fileQ3, crowd(100, q3, own(aaa, 100)))
		w.publish(fileQ2, crowd(before, q2, own(aaa, 1)))
		w.publish(fileQ1, crowd(before, q1, own(aaa, 1)))
		w.mustRun(ImportOptions{Quarters: 3})
		w.wantChange(q3, want)
		w.wantChange(q2, "0.00 0 0 0 0 0 1")
		w.wantHistory("101", "{1,1,100}")
	}
}

func TestBigChangesAreLogged(t *testing.T) {
	w := newWorld(t)
	const big = 6_000_000_000 // $60B
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)), []filed{
		{cik: "900", name: "ARRIVES LLC", period: q3, on: "2026-11-10", rows: []held{own(aaa, big)}},
		{cik: "902", name: "SMALL LLC", period: q3, on: "2026-11-10", rows: []held{own(aaa, 5)}},
		{cik: "2100119", period: q3, on: "2026-11-10", rows: []held{own(aaa, 700)}},
	})
	w.publish(fileQ2, crowd(5, q2, own(aaa, 100)), []filed{
		{cik: "901", name: "LEAVES LLC", period: q2, on: "2026-08-10", rows: []held{own(aaa, big)}},
		{cik: "2100119", period: q2, on: "2026-08-10", rows: []held{own(aaa, 700)}},
		{cik: "2100121", period: q2, on: "2026-08-10", rows: []held{own(aaa, 300)}},
	})
	w.mustRun(ImportOptions{})
	logs := w.logs.String()
	for _, want := range []string{"ARRIVES LLC", "LEAVES LLC", "manager=Vanguard"} {
		if !strings.Contains(logs, want) {
			t.Errorf("no %q in the log", want)
		}
	}
	if strings.Contains(logs, "SMALL LLC") {
		t.Errorf("a small manager was logged: %s", logs)
	}
}

func TestBrokenZipIsDownloadedAgain(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	if err := os.WriteFile(filepath.Join(w.dir, fileQ3), []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.mustRun(ImportOptions{})
	if n := w.downloads(); n != 1 {
		t.Errorf("downloaded %d times", n)
	}

	w.sec.files[zipDir+fileQ3], w.sec.asked = "still not a zip", nil
	if _, err := w.run(ImportOptions{Dir: filepath.Join(t.TempDir(), "new"), Force: true}); err == nil {
		t.Error("a file that never opens is no error")
	}
	if n := w.downloads(); n != 2 {
		t.Errorf("downloaded %d times, want 2", n)
	}
}

// A run with gaps is stored, and the next one fills them.
func TestIncompleteImportIsRunAgain(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100), own(bbb, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90), own(bbb, 90)))
	w.figi.answers[bbb] = `{"error":"refused"}`
	const imports = `SELECT complete::text FROM own_imports ORDER BY id`
	run := func(stocks int, gaps string, complete ...string) {
		t.Helper()
		w.logs.Reset()
		if r := w.mustRun(ImportOptions{}); r.Skipped || r.Stocks != stocks {
			t.Errorf("report = %+v, want %d stocks", r, stocks)
		}
		w.want("complete", imports, complete...)
		if !strings.Contains(w.logs.String(), gaps) {
			t.Errorf("no %q in the log: %s", gaps, w.logs)
		}
	}
	run(1, "complete=false refused_codes=1 failed_companies=0", "false")

	// Now the code is known, and its company's filings cannot be read.
	w.figi.answers[bbb] = match("BBB", "Common Stock")
	w.sec.files["/submissions/CIK0000000002.json"] = serverError
	run(2, "complete=false refused_codes=0 failed_companies=1", "false", "false")

	delete(w.sec.files, "/submissions/CIK0000000002.json") // 404: no count, and no failure
	run(2, "complete=true refused_codes=0 failed_companies=0", "false", "false", "true")
	if r := w.mustRun(ImportOptions{}); !r.Skipped {
		t.Errorf("report = %+v, want skipped", r)
	}
}

// A count worked out with another split is in other units. When it cannot be read
// again there is none.
func TestStaleShareCountIsNotUsed(t *testing.T) {
	a := newAPI(t)
	w := newWorldOn(t, a.Deps.DB)
	w.publish(fileQ3, crowd(12, q3, own(aaa, 100), at(bbb, 40, 100)))
	w.publish(fileQ2, crowd(12, q2, own(aaa, 100), at(bbb, 10, 400)))
	w.sec.files["/submissions/CIK0000000002.json"] = serverError
	for split, want := range map[string]string{"1": "none", "0.25": "0.6"} { // of 200,000 shares
		exec(t, w.db, `DELETE FROM own_companies`)
		exec(t, w.db, `INSERT INTO own_companies (cik, name, shares_outstanding, shares_as_of, period, split_in_quarter, checked_at)
			VALUES (2, 'B Inc', 200000, '2026-10-20', '2026-09-30', $1::text::double precision, '2026-12-19')`, split)
		r := w.mustRun(ImportOptions{Force: true})
		got := a.stock("BBB")
		if r.Complete == (want == "none") || got.Institutions == nil || show(got.Institutions.PercentOfCompany) != want {
			t.Errorf("read with split %s: complete %v, %+v %s, want %s%%", split, r.Complete, got.Institutions, got.Note, want)
		}
		if (got.Company == nil) != (want == "none") {
			t.Errorf("read with split %s: company %+v", split, got.Company)
		}
	}
}

// A company that stopped reporting keeps its last count for years.
func TestOldShareCountIsNotUsed(t *testing.T) {
	a := newAPI(t)
	w := newWorldOn(t, a.Deps.DB)
	w.publish(fileQ3, crowd(12, q3, own(aaa, 100), own(bbb, 100)))
	w.publish(fileQ2, crowd(12, q2, own(aaa, 100), own(bbb, 100)))
	for counted, want := range map[string]string{"2025-06-30": "0.6", "2025-06-29": "none"} { // of 200,000 shares
		exec(t, w.db, `DELETE FROM own_companies`)
		exec(t, w.db, `INSERT INTO own_companies (cik, name, shares_outstanding, shares_as_of, period, checked_at)
			VALUES (2, 'B Inc', 200000, $1::text::date, '2026-09-30', '2026-12-19')`, counted)
		r := w.mustRun(ImportOptions{Force: true})
		got := a.stock("BBB")
		if got.Institutions == nil || show(got.Institutions.PercentOfCompany) != want || (got.Company == nil) != (want == "none") {
			t.Errorf("counted %s: %+v, company %+v, want %s%%", counted, got.Institutions, got.Company, want)
		}
		if !r.Complete {
			t.Errorf("counted %s: the import is not complete", counted)
		}
	}
}

// The limit is a month end, whatever its number of days.
func TestCountTooOld(t *testing.T) {
	for period, last := range map[string]string{
		"2026-03-31": "2024-12-31", "2026-06-30": "2025-03-31", "2026-09-30": "2025-06-30", "2026-12-31": "2025-09-30",
	} {
		if countTooOld(day(last), day(period)) || !countTooOld(day(last).AddDate(0, 0, -1), day(period)) {
			t.Errorf("for %s the oldest count is not from %s", period, last)
		}
	}
}

func TestMalformedReportLeavesTheImportComplete(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100), own(bbb, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90), own(bbb, 90)))
	w.sec.files["/submissions/CIK0000000002.json"] = `{"name":"B Inc","filings":{"recent":{"form":["10-K"],` +
		`"accessionNumber":["0000000002-26-000001"],"primaryDocument":["b.htm"]}}}`
	w.sec.files["/archive/2/000000000226000001/b_htm.xml"] = malformed(t, testdata(t, "beta_htm.xml"))
	if r := w.mustRun(ImportOptions{}); !r.Complete || r.Stocks != 2 {
		t.Errorf("report = %+v, want two stocks and complete", r)
	}
	if want := "failed_companies=0 malformed_reports=1 companies_without_count=1"; !strings.Contains(w.logs.String(), want) {
		t.Errorf("no %q in the log: %s", want, w.logs)
	}
	if r := w.mustRun(ImportOptions{}); !r.Skipped {
		t.Errorf("report = %+v, want skipped", r)
	}
}

// A typing mistake in filings must not make every import incomplete.
func TestBadCodeLeavesTheImportComplete(t *testing.T) {
	const bad = "57142B204"
	w := newWorld(t)
	w.figi.answers[bad] = `{"error":"Invalid idValue format."}`
	w.figi.answers[newCode] = match("AAA", "Common Stock")
	// It neither joins the stock nor blocks the code that does.
	w.publish(fileQ3, crowd(12, q3, at(newCode, 40, 100)))
	w.publish(fileQ2, crowd(12, q2, at(oldCode, 10, 400), at(bad, 10, 5)))
	if r := w.mustRun(ImportOptions{}); !r.Complete || r.Stocks != 1 {
		t.Errorf("report = %+v, want one stock and complete", r)
	}
	w.wantChange(q3, "0.00 0 0 0 0 0 0.25")
	if r := w.mustRun(ImportOptions{}); !r.Skipped {
		t.Errorf("report = %+v, want skipped", r)
	}
	if got := w.logs.String(); !strings.Contains(got, "joined_codes=1") || strings.Contains(got, bad) {
		t.Errorf("logs = %s", got)
	}
}

func TestZipThatFailsWhileReadIsDeleted(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(5, q3, own(aaa, 100)))
	w.publish(fileQ2, crowd(5, q2, own(aaa, 90)))
	whole := w.sec.files[zipDir+fileQ3]
	for _, table := range []string{"INFOTABLE.tsv", "COVERPAGE.tsv"} {
		// The checksum in the zip's directory is 30 bytes before the name.
		broken := []byte(whole)
		broken[strings.LastIndex(whole, table)-30] ^= 0xff
		w.sec.files[zipDir+fileQ3] = string(broken)
		if _, err := w.run(ImportOptions{}); !errors.Is(err, zip.ErrChecksum) {
			t.Errorf("%s: err = %v, want a checksum error", table, err)
		}
		if _, err := os.Stat(filepath.Join(w.dir, fileQ3)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the broken file is still there: %v", table, err)
		}
		if _, err := os.Stat(filepath.Join(w.dir, fileQ2)); err != nil {
			t.Errorf("%s: the good file is gone: %v", table, err)
		}
	}
	w.sec.files[zipDir+fileQ3] = whole
	w.mustRun(ImportOptions{})
}

func TestImportRunsAlone(t *testing.T) {
	w := newWorld(t)
	var r Report
	var err error
	joblock.RunAsLeader(t.Context(), w.db, slog.New(slog.DiscardHandler), "ownership_import", func(context.Context) {
		r, err = w.run(ImportOptions{})
	})
	if err != nil || !r.Skipped || len(w.sec.asked) != 0 {
		t.Errorf("report = %+v, %v after asking for %q", r, err, w.sec.asked)
	}
	if !strings.Contains(w.logs.String(), "another run") {
		t.Errorf("logs = %s", w.logs)
	}

	// The pool works, and the lock's own connection finds no server.
	cfg := w.db.Config()
	host, port := cfg.ConnConfig.Host, cfg.ConnConfig.Port
	cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Fallbacks = "127.0.0.1", 1, nil
	cfg.BeforeConnect = func(_ context.Context, c *pgx.ConnConfig) error {
		c.Host, c.Port = host, port
		return nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := NewImporter(pool, w.im.s).Run(t.Context(), ImportOptions{Quarters: 2, Dir: w.dir}); err == nil || r.Skipped {
		t.Errorf("lock not checked: %+v, %v", r, err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if r, err := w.im.Run(canceled, ImportOptions{Quarters: 2, Dir: w.dir}); !errors.Is(err, context.Canceled) || r.Skipped {
		t.Errorf("canceled: %+v, %v", r, err)
	}
}

func TestChooseFiles(t *testing.T) {
	links := func(names ...string) (out []thirteenf.Link) {
		for _, n := range names {
			out = append(out, thirteenf.Link{Name: n})
		}
		return out
	}
	files, periods, err := chooseFiles(links(fileQ3, fileQ2, fileQ1), 2)
	if err != nil || !slices.Equal(files, links(fileQ3, fileQ2)) ||
		!slices.EqualFunc(periods, []time.Time{day(q3), day(q2)}, time.Time.Equal) {
		t.Errorf("chooseFiles = %v %v %v", files, periods, err)
	}
	const q4 = "01dec2025-28feb2026_form13f.zip"
	if _, periods, err := chooseFiles(links(fileQ1, q4), 2); err != nil || !periods[1].Equal(day("2025-12-31")) {
		t.Errorf("over the new year: %v %v", periods, err)
	}
	for name, l := range map[string][]thirteenf.Link{
		"too few files": links(fileQ3),
		"a gap":         links(fileQ3, fileQ1),
	} {
		if _, _, err := chooseFiles(l, 2); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestImportOptions(t *testing.T) {
	for _, o := range []ImportOptions{{Quarters: 1, Dir: "x"}, {Quarters: 9, Dir: "x"}, {Quarters: 8}} {
		if o.Validate() == nil {
			t.Errorf("%+v accepted", o)
		}
	}
	for _, quarters := range []int{2, 8} {
		if err := (ImportOptions{Quarters: quarters, Dir: "x"}).Validate(); err != nil {
			t.Error(err)
		}
	}
}
