package ownership

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
	"norviq-api/internal/platform/edgar/insiders"
	"norviq-api/internal/testutil"

	"github.com/jackc/pgx/v5"
)

const (
	insiderQ3 = "2026q3_form345.zip"
	insiderQ2 = "2026q2_form345.zip"
	zipFolder = "/files/structureddata/data/insider-transactions-data-sets/"

	qtr3 = "/edgar/daily-index/2026/QTR3/"
	qtr4 = "/edgar/daily-index/2026/QTR4/"

	// The mark after a backfill that ends with 2026q3.
	backfilled = "2026-09-26"
)

// insiderWorld is an Insiders with a stub SEC. It is 1 October 2026: the file of
// the third quarter is out, and the fourth has no index yet. Company 1 is AAA at
// $10 and company 2 is BBB.
type insiderWorld struct {
	*world
	in   *Insiders
	now  time.Time
	days []string // that index.json lists
}

func newInsiderWorld(t *testing.T) *insiderWorld {
	t.Helper()
	w := &insiderWorld{world: &world{t: t, db: testutil.DB(t), dir: t.TempDir(), logs: &bytes.Buffer{}}, now: day("2026-10-01").Add(15 * time.Hour)}
	w.sec = newSECStub(t, map[string]string{qtr4 + "index.json": forbidden})
	base, err := url.Parse(w.sec.url)
	if err != nil {
		t.Fatal(err)
	}
	w.in = NewInsiders(w.db, InsidersSettings{
		SEC: edgar.New(edgar.Settings{
			HTTP:   &http.Client{Transport: toStub{base: base, next: w.sec.http.Transport}},
			MinGap: time.Nanosecond, RetryWait: time.Nanosecond,
		}),
		PageURL: w.sec.url + "/page", IndexURL: w.sec.url,
		Log: slog.New(slog.NewTextHandler(w.logs, nil)), Now: func() time.Time { return w.now },
	})
	w.exec(`INSERT INTO own_imports (newest_file, periods, rule_version, complete, finished_at) VALUES ('x', '{2026-06-30}', 1, true, now())`)
	w.price("AAA", 1, "2026-06-30", 10)
	w.price("BBB", 2, "2026-06-30", 10)
	return w
}

func (w *insiderWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *insiderWorld) price(symbol string, cik int64, period string, price any) {
	w.t.Helper()
	w.exec(`INSERT INTO own_stocks (symbol, kind, cik) VALUES ($1, 'common', $2) ON CONFLICT DO NOTHING`, symbol, cik)
	w.exec(`INSERT INTO own_stock_quarters (symbol, period, price) VALUES ($1, $2, $3)`, symbol, day(period), price)
}

// loadedThrough skips the backfill.
func (w *insiderWorld) loadedThrough(on string) {
	w.t.Helper()
	w.exec(`INSERT INTO own_insider_state (loaded_from, loaded_through, updated_at) VALUES ('2026-07-01', $1, now())`, day(on))
}

// about makes a filing one of company cik.
func about(cik int64, f insiders.Filing) insiders.Filing {
	f.IssuerCIK = cik
	return f
}

func issuerOf(f insiders.Filing) int64 { return cmp.Or(f.IssuerCIK, 1) }

// publish puts a quarterly file on the SEC's page.
func (w *insiderWorld) publish(name string, filings ...insiders.Filing) {
	w.t.Helper()
	w.sec.files[zipFolder+name] = insiderZip(w.t, filings)
	w.sec.files["/page"] += `<a href="` + zipFolder + name + `">ZIP</a>`
}

func insiderZip(t *testing.T, filings []insiders.Filing) string {
	t.Helper()
	const layout = "02-Jan-2006"
	amount := func(p *float64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatFloat(*p, 'f', -1, 64)
	}
	mark := func(yes bool, a, b string) string {
		if yes {
			return a
		}
		return b
	}
	sub := &strings.Builder{}
	owners := &strings.Builder{}
	trades := &strings.Builder{}
	sub.WriteString("ACCESSION_NUMBER\tFILING_DATE\tDATE_OF_ORIG_SUB\tDOCUMENT_TYPE\tISSUERCIK\tISSUERTRADINGSYMBOL\tAFF10B5ONE\n")
	owners.WriteString("ACCESSION_NUMBER\tRPTOWNERCIK\tRPTOWNERNAME\tRPTOWNER_RELATIONSHIP\tRPTOWNER_TITLE\n")
	trades.WriteString("ACCESSION_NUMBER\tNONDERIV_TRANS_SK\tSECURITY_TITLE\tTRANS_DATE\tTRANS_CODE\tTRANS_SHARES\t" +
		"TRANS_PRICEPERSHARE\tTRANS_ACQUIRED_DISP_CD\tSHRS_OWND_FOLWNG_TRANS\tDIRECT_INDIRECT_OWNERSHIP\n")
	key := 0
	for i := range filings {
		f := &filings[i]
		original, plan := "", ""
		if f.OriginalFiledOn != nil {
			original = f.OriginalFiledOn.Format(layout)
		}
		if f.Plan10b51 != nil {
			plan = mark(*f.Plan10b51, "1", "0")
		}
		fmt.Fprintf(sub, "%s\t%s\t%s\t%s\t%d\tSECRETTICKER\t%s\n", f.Accession, f.FiledOn.Format(layout), original, f.Form, issuerOf(*f), plan)
		for _, o := range f.Owners {
			var roles []string
			for role, has := range map[string]bool{"Officer": o.Officer, "Director": o.Director, "TenPercentOwner": o.TenPercent} {
				if has {
					roles = append(roles, role)
				}
			}
			fmt.Fprintf(owners, "%s\t%d\t%s\t%s\t%s\n", f.Accession, o.CIK, o.Name, strings.Join(roles, ","), o.Title)
		}
		for _, r := range f.Trades {
			key++
			fmt.Fprintf(trades, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Accession, key, r.Security, r.On.Format(layout), r.Code,
				amount(&r.Shares), amount(r.Price), mark(r.Acquired, "A", "D"), amount(r.After), mark(r.Direct, "D", "I"))
		}
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, table := range map[string]*strings.Builder{"SUBMISSION.tsv": sub, "REPORTINGOWNER.tsv": owners, "NONDERIV_TRANS.tsv": trades} {
		e, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write([]byte(table.String())); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// filingText is a filing as the SEC's archive has it.
func filingText(f insiders.Filing) string {
	escaped := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s)) // a Builder does not fail
		return b.String()
	}
	amount := func(name string, p *float64) string {
		if p == nil {
			return "<" + name + "/>"
		}
		return "<" + name + "><value>" + strconv.FormatFloat(*p, 'f', -1, 64) + "</value></" + name + ">"
	}
	mark := func(name string, yes bool, a, b string) string {
		if !yes {
			a = b
		}
		return "<" + name + "><value>" + a + "</value></" + name + ">"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<SEC-HEADER>\nFILED AS OF DATE:\t\t%s\n</SEC-HEADER>\n<DOCUMENT>\n<TYPE>%s\n<TEXT>\n<XML>\n<?xml version=\"1.0\"?>\n",
		f.FiledOn.Format("20060102"), f.Form)
	fmt.Fprintf(&b, "<ownershipDocument><documentType>%s</documentType><issuer><issuerCik>%d</issuerCik>"+
		"<issuerTradingSymbol>SECRETTICKER</issuerTradingSymbol></issuer>", f.Form, issuerOf(f))
	if f.OriginalFiledOn != nil {
		fmt.Fprintf(&b, "<dateOfOriginalSubmission>%s</dateOfOriginalSubmission>", f.OriginalFiledOn.Format(time.DateOnly))
	}
	if f.Plan10b51 != nil {
		fmt.Fprintf(&b, "<aff10b5One>%v</aff10b5One>", *f.Plan10b51)
	}
	for _, o := range f.Owners {
		fmt.Fprintf(&b, "<reportingOwner><reportingOwnerId><rptOwnerCik>%d</rptOwnerCik><rptOwnerName>%s</rptOwnerName></reportingOwnerId>"+
			"<reportingOwnerAddress><rptOwnerStreet1>1 SECRET STREET</rptOwnerStreet1></reportingOwnerAddress>"+
			"<reportingOwnerRelationship><isDirector>%v</isDirector><isOfficer>%v</isOfficer><isTenPercentOwner>%v</isTenPercentOwner>"+
			"<officerTitle>%s</officerTitle></reportingOwnerRelationship></reportingOwner>",
			o.CIK, escaped(o.Name), o.Director, o.Officer, o.TenPercent, escaped(o.Title))
	}
	b.WriteString("<nonDerivativeTable>")
	for _, r := range f.Trades {
		fmt.Fprintf(&b, "<nonDerivativeTransaction><securityTitle><value>%s</value></securityTitle><transactionDate><value>%s</value></transactionDate>"+
			"<transactionCoding><transactionCode>%s</transactionCode></transactionCoding><transactionAmounts>%s%s%s</transactionAmounts>"+
			"<postTransactionAmounts>%s</postTransactionAmounts><ownershipNature>%s</ownershipNature></nonDerivativeTransaction>",
			escaped(r.Security), r.On.Format(time.DateOnly), r.Code,
			amount("transactionShares", &r.Shares), amount("transactionPricePerShare", r.Price),
			mark("transactionAcquiredDisposedCode", r.Acquired, "A", "D"),
			amount("sharesOwnedFollowingTransaction", r.After), mark("directOrIndirectOwnership", r.Direct, "D", "I"))
	}
	b.WriteString("</nonDerivativeTable></ownershipDocument>\n</XML>\n</TEXT>\n</DOCUMENT>\n")
	return b.String()
}

// textOf is where the index says a filing is: with its first owner.
func textOf(f insiders.Filing) string {
	return fmt.Sprintf("/edgar/data/%d/%s.txt", f.Owners[0].CIK, f.Accession)
}

// day puts the index of a day in the archive, and its filings.
func (w *insiderWorld) day(on string, filings ...insiders.Filing) {
	w.t.Helper()
	folder := fmt.Sprintf("/edgar/daily-index/%d/QTR%d/", day(on).Year(), (int(day(on).Month())+2)/3)
	var b strings.Builder
	b.WriteString("Form Type   Company Name   CIK   Date Filed  File Name\n-----------------------------------\n")
	for i := range filings {
		f := &filings[i]
		for _, cik := range []int64{f.Owners[0].CIK, issuerOf(*f)} {
			fmt.Fprintf(&b, "%s  SOME NAME  %d  %s  edgar/data/%d/%s.txt\n", f.Form, cik, day(on).Format("20060102"), cik, f.Accession)
		}
		w.sec.files[textOf(*f)] = filingText(*f)
	}
	name := "form." + day(on).Format("20060102") + ".idx"
	w.sec.files[folder+name] = b.String()
	if !slices.Contains(w.days, name) {
		w.days = append(w.days, name)
	}
	var items []string
	for _, name := range w.days {
		items = append(items, `{"name":"`+name+`"}`)
	}
	w.sec.files[folder+"index.json"] = `{"directory":{"item":[` + strings.Join(items, ",") + `]}}`
}

func (w *insiderWorld) backfill(opts InsiderOptions) error {
	opts.Quarters = cmp.Or(opts.Quarters, 1)
	opts.OtherDays = cmp.Or(opts.OtherDays, 365)
	opts.Dir = w.dir
	return w.in.Backfill(w.t.Context(), opts)
}

func (w *insiderWorld) mustBackfill(opts InsiderOptions) {
	w.t.Helper()
	if err := w.backfill(opts); err != nil {
		w.t.Fatal(err)
	}
}

func (w *insiderWorld) mustCatchUp() {
	w.t.Helper()
	if err := w.in.CatchUp(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *insiderWorld) mustStore(from string, filings ...insiders.Filing) {
	w.t.Helper()
	for i := range filings {
		filings[i].IssuerCIK = issuerOf(filings[i])
	}
	if n, err := w.in.store(w.t.Context(), filings, from); err != nil || n != len(filings) {
		w.t.Fatalf("stored %d of %d: %v", n, len(filings), err)
	}
}

// askedTexts are the filings asked for since the last call, by number.
func (w *insiderWorld) askedTexts() []string {
	w.sec.mu.Lock()
	defer w.sec.mu.Unlock()
	out := []string{}
	for _, p := range w.sec.asked {
		if name, ok := strings.CutSuffix(p, ".txt"); ok {
			out = append(out, name[len(name)-3:])
		}
	}
	w.sec.asked = nil
	return out
}

func (w *insiderWorld) wantAsked(what string, want ...string) {
	w.t.Helper()
	if got := w.askedTexts(); !slices.Equal(got, want) {
		w.t.Errorf("%s: asked for the filings %q, want %q", what, got, want)
	}
}

func (w *insiderWorld) wantMark(what, through string) {
	w.t.Helper()
	w.want("mark "+what, `SELECT loaded_through::text FROM own_insider_state`, through)
}

func (w *insiderWorld) wantFilings(what string, want ...string) {
	w.t.Helper()
	w.want("filings "+what, `SELECT right(accession, 3) FROM own_insider_filings ORDER BY 1`, want...)
}

const verdictsQuery = `SELECT concat_ws(' ', right(accession, 3) || '.' || line, coalesce(status, '-'), coalesce(role, '-'), coalesce(value_ok::text, '-'))
	FROM own_insider_trades ORDER BY accession, line`

func (w *insiderWorld) wantVerdicts(what string, want ...string) {
	w.t.Helper()
	w.want("verdicts "+what, verdictsQuery, want...)
}

func (w *insiderWorld) insiderDump() []string {
	w.t.Helper()
	return slices.Concat(w.lines(`SELECT x::text FROM own_insider_filings x ORDER BY 1`), w.lines(`SELECT x::text FROM own_insider_trades x ORDER BY 1`))
}

func TestInsiderOptions(t *testing.T) {
	good := InsiderOptions{Quarters: 8, Dir: "x", OtherDays: 365}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
	for want, o := range map[string]InsiderOptions{
		"quarters":   {Quarters: 0, Dir: "x", OtherDays: 365},
		"not 21":     {Quarters: 21, Dir: "x", OtherDays: 365},
		"directory":  {Quarters: 8, OtherDays: 365},
		"other days": {Quarters: 8, Dir: "x", OtherDays: 29},
	} {
		if err := o.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", o, err, want)
		}
	}
}

func TestBackfillThenCatchUp(t *testing.T) {
	w := newInsiderWorld(t)
	both := form4(3, "2026-09-28", by(officer(3)), sold("2026-09-25", 30, 10, 0))
	w.publish(insiderQ2, form4(1, "2026-05-05", by(officer(1)), sold("2026-05-04", 10, 9, 90)))
	w.publish(insiderQ3, form4(2, "2026-08-05", by(officer(2)), bought("2026-08-04", 20, 11, 20)), both)
	w.day("2026-09-28", both, about(2, form4(4, "2026-09-28", by(officer(4)), sold("2026-09-26", 40, 10, 0))))
	w.day("2026-09-29", form4(5, "2026-09-29", by(officer(5)), sold("2026-09-28", 50, 10, 0)))
	w.day("2026-09-30")

	w.mustBackfill(InsiderOptions{Quarters: 2})
	w.want("state after the backfill", `SELECT concat_ws(' ', loaded_from, loaded_through) FROM own_insider_state`, "2026-04-01 "+backfilled)
	w.wantAsked("backfill")
	want := []string{"001.1 counted insider true", "002.1 counted insider true", "003.1 counted insider true"}
	w.wantVerdicts("after the backfill", want...)

	w.mustCatchUp()
	w.wantMark("after the catch-up", "2026-09-30")
	w.wantAsked("catch-up", "004", "005") // 3 is in the file
	want = append(want, "004.1 counted insider true", "005.1 counted insider true")
	w.wantVerdicts("after the catch-up", want...)
	w.want("trades", `SELECT concat_ws(' ', right(accession, 3), issuer_cik, traded_on, code, security, shares, price, shares_after, direct, acquired)
		FROM own_insider_trades WHERE accession IN ('`+accession(2)+`', '`+accession(4)+`') ORDER BY 1`,
		"002 1 2026-08-04 P Common Stock 20 11 20 t t", "004 2 2026-09-26 S Common Stock 40 10 0 t f")
	w.want("where the owners are from", `SELECT owners_from FROM own_insider_filings ORDER BY accession`, "file", "file", "file", "filing", "filing")

	// Nothing new: neither run changes anything, and only lists are read.
	before := w.insiderDump()
	w.sec.asked = nil
	w.mustBackfill(InsiderOptions{Quarters: 2})
	if len(w.sec.asked) != 0 {
		t.Errorf("a second backfill asked for %q", w.sec.asked)
	}
	w.mustCatchUp()
	w.wantAsked("second catch-up")
	if after := w.insiderDump(); !slices.Equal(before, after) {
		t.Errorf("a second run changed the rows:\n%q\n%q", before, after)
	}
}

// A stopped backfill starts again: it repeats what is cheap and loses nothing.
func TestBackfillResumes(t *testing.T) {
	w := newInsiderWorld(t)
	w.publish(insiderQ2, form4(1, "2026-05-05", by(officer(1)), sold("2026-05-04", 10, 9, 90)), form4(2, "2026-05-06", by(officer(1))))
	w.publish(insiderQ3, form4(3, "2026-08-05", by(officer(2)), sold("2026-08-04", 20, 11, 20)))
	whole := w.sec.files[zipFolder+insiderQ3]
	w.sec.files[zipFolder+insiderQ3] = busy
	if err := w.backfill(InsiderOptions{Quarters: 2}); err == nil {
		t.Fatal("no error without the second file")
	}
	w.want("state", `SELECT loaded_through::text FROM own_insider_state`)
	w.wantFilings("after a stopped run", "001", "002")
	// The job before the backfill is complete does nothing.
	w.sec.asked = nil
	w.mustCatchUp()
	if len(w.sec.asked) != 0 {
		t.Errorf("a catch-up before the backfill asked for %q", w.sec.asked)
	}
	w.sec.files[zipFolder+insiderQ3] = whole
	w.mustBackfill(InsiderOptions{Quarters: 2})
	w.wantFilings("after the next run", "001", "002", "003")
	w.wantVerdicts("after the next run", "001.1 counted insider true", "003.1 counted insider true")
	w.wantMark("after the next run", backfilled)
}

func TestBackfillFiles(t *testing.T) {
	f := form4(1, "2026-08-05", by(officer(1)), sold("2026-08-04", 10, 9, 90))
	t.Run("a row that cannot be read", func(t *testing.T) {
		w := newInsiderWorld(t)
		bad := f
		bad.Trades = []insiders.Trade{changed(f.Trades[0], func(t *insiders.Trade) { t.Shares = -1 })}
		w.publish(insiderQ3, bad)
		err := w.backfill(InsiderOptions{})
		if err == nil || !strings.Contains(err.Error(), insiderQ3) || !strings.Contains(err.Error(), "NONDERIV_TRANS.tsv line 2") {
			t.Errorf("err = %v, want the file and the line", err)
		}
		w.want("state", `SELECT loaded_through::text FROM own_insider_state`)
		// The next run gets the file anew, as the SEC may have mended it.
		if _, err := os.Stat(filepath.Join(w.dir, insiderQ3)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the broken file is still there: %v", err)
		}
		w.sec.files[zipFolder+insiderQ3] = insiderZip(t, []insiders.Filing{f})
		w.mustBackfill(InsiderOptions{})
		w.wantFilings("of the mended file", "001")
	})
	t.Run("a missing quarter", func(t *testing.T) {
		w := newInsiderWorld(t)
		w.publish("2026q1_form345.zip", f)
		w.publish(insiderQ3, f)
		if err := w.backfill(InsiderOptions{Quarters: 2}); err == nil || !strings.Contains(err.Error(), "2026q2") {
			t.Errorf("err = %v, want the missing quarter", err)
		}
		if err := w.backfill(InsiderOptions{Quarters: 4}); err == nil {
			t.Error("no error for more quarters than there are")
		}
	})
}

func TestNeedsInstitutionsFirst(t *testing.T) {
	w := newInsiderWorld(t)
	w.publish(insiderQ3, form4(1, "2026-08-05", by(officer(1)), sold("2026-08-04", 10, 9, 90)))
	w.exec(`DELETE FROM own_imports`)
	if err := w.backfill(InsiderOptions{}); err == nil || !strings.Contains(err.Error(), "run ownership-import first") {
		t.Errorf("err = %v", err)
	}
	if len(w.sec.asked) != 0 {
		t.Errorf("asked for %q", w.sec.asked)
	}
}

func TestInsidersOneAtATime(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	conn, err := pgx.ConnectConfig(t.Context(), w.db.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(hashtext('ownership_insiders'))`); err != nil {
		t.Fatal(err)
	}
	if err := w.in.CatchUp(t.Context()); !errors.Is(err, ErrBusy) {
		t.Errorf("catch-up: %v, want ErrBusy", err)
	}
	if err := w.backfill(InsiderOptions{}); !errors.Is(err, ErrBusy) {
		t.Errorf("backfill: %v, want ErrBusy", err)
	}
	if len(w.sec.asked) != 0 {
		t.Errorf("asked for %q", w.sec.asked)
	}
}

// fourSales are filings 1 to 4 of 28 September.
func fourSales() []insiders.Filing {
	out := make([]insiders.Filing, 4)
	for i := range out {
		out[i] = form4(i+1, "2026-09-28", by(officer(int64(i+1))), sold("2026-09-25", float64(10+i), 10, 0))
	}
	return out
}

func TestCatchUpResumes(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	filings := fourSales()
	w.day("2026-09-28", filings...)
	well := maps.Clone(w.sec.files)
	w.sec.onAsk = func(path string) {
		if path == textOf(filings[1]) {
			for p := range w.sec.files {
				if p != path {
					w.sec.files[p] = forbidden
				}
			}
		}
	}
	// Two refusals are fewer than five, but nothing was served after them.
	if err := w.in.CatchUp(t.Context()); err == nil {
		t.Error("no error although the SEC refuses everything")
	}
	w.wantMark("after a refusal", backfilled)
	w.wantFilings("after a refusal", "001", "002")
	w.wantVerdicts("of an unfinished day", "001.1 - - -", "002.1 - - -")

	w.sec.files, w.sec.onAsk = well, nil
	w.askedTexts()
	w.mustCatchUp()
	w.wantAsked("next run", "003", "004")
	w.wantMark("after the next run", "2026-09-28")
	w.wantVerdicts("after the next run", "001.1 counted insider true", "002.1 counted insider true",
		"003.1 counted insider true", "004.1 counted insider true")
}

func TestCatchUpSettlesAfterCrash(t *testing.T) {
	filings := fourSales()
	filings[1].IssuerCIK = 2
	filings[3] = form4A(4, "2026-09-28", "2026-09-28", by(officer(1)), sold("2026-09-25", 11, 10, 0))
	want := []string{"001.1 replaced insider true", "002.1 counted insider true", "003.1 counted insider true", "004.1 counted insider true"}
	for name, mark := range map[string]string{"a new day": backfilled, "a day listed again": "2026-09-30"} {
		t.Run(name, func(t *testing.T) {
			w := newInsiderWorld(t)
			w.loadedThrough(mark)
			w.day("2026-09-28", filings...)
			w.day("2026-09-30")
			w.mustStore(fromFiling, filings...)
			w.mustCatchUp()
			w.wantAsked("catch-up")
			w.wantVerdicts("after the next run", want...)
			w.wantMark("after the next run", "2026-09-30")
		})
	}
	// Settled in part: the rows have a verdict, but it is from before the
	// amendment.
	t.Run("an old verdict", func(t *testing.T) {
		w := newInsiderWorld(t)
		w.loadedThrough(backfilled)
		w.day("2026-09-28", filings...)
		w.mustStore(fromFiling, filings...)
		w.exec(`UPDATE own_insider_trades SET status = 'counted', role = 'insider', value_ok = true`)
		w.mustCatchUp()
		w.wantVerdicts("after the next run", want...)
	})
}

func TestCatchUpSettlesOnlyTheDaysCompanies(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	old := []insiders.Filing{
		about(1, form4(1, "2026-09-24", by(officer(1)), sold("2026-09-23", 10, 10, 0))),
		about(2, form4(2, "2026-09-24", by(officer(2)), sold("2026-09-23", 10, 10, 0))),
	}
	w.mustStore(fromFiling, old...)
	w.exec(`UPDATE own_insider_trades SET status = 'untouched', role = 'x', value_ok = true`)
	w.day("2026-09-24", old...)
	w.day("2026-09-28", about(2, form4(3, "2026-09-28", by(officer(2)), sold("2026-09-25", 20, 10, 0))))
	w.mustCatchUp()
	w.wantVerdicts("", "001.1 untouched x true", "002.1 counted insider true", "003.1 counted insider true")
}

func TestCatchUpNotReady(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	w.sec.files[qtr3+"index.json"] = forbidden
	w.mustCatchUp()
	w.wantMark("without a list of days", backfilled)

	// A day that is listed, but not there: those after it wait.
	w.day("2026-09-28", fourSales()[0])
	w.day("2026-09-29")
	w.day("2026-09-30", fourSales()[1])
	w.sec.files[qtr3+"form.20260929.idx"] = forbidden
	w.mustCatchUp()
	w.wantMark("without the list of a day", "2026-09-28")
	w.wantFilings("without the list of a day", "001")

	// Any other answer is an error.
	w.sec.files[qtr3+"index.json"] = serverError
	if err := w.in.CatchUp(t.Context()); err == nil {
		t.Error("no error for a 500")
	}
}

func TestCatchUpFallsBehind(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	w.sec.files[qtr3+"index.json"] = forbidden
	w.now = day("2026-10-03").Add(23 * time.Hour)
	w.mustCatchUp() // 7 days
	w.now = day("2026-10-04")
	if err := w.in.CatchUp(t.Context()); err == nil || !strings.Contains(err.Error(), backfilled) {
		t.Errorf("err = %v, want the last day done", err)
	}
	w.wantMark("after 8 days", backfilled)
}

func TestCatchUpSkipsOneBrokenFiling(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	filings := make([]insiders.Filing, 8)
	for i := range filings {
		filings[i] = form4(i+1, "2026-09-28", by(officer(int64(i+1))), sold("2026-09-25", float64(10+i), 10, 0))
	}
	w.day("2026-09-28", filings...)
	w.day("2026-09-29", form4(9, "2026-09-29", by(officer(9)), sold("2026-09-28", 90, 10, 0)))
	text := func(i int) string { return w.sec.files[textOf(filings[i-1])] }
	// Six in a row, which would be a block if they counted as one.
	delete(w.sec.files, textOf(filings[1]))
	w.sec.files[textOf(filings[2])] = strings.ReplaceAll(text(3), "XML>", "PDF>")
	w.sec.files[textOf(filings[3])] = strings.Replace(text(4), `version="1.0"`, `version="1.0" encoding="odd"`, 1)
	w.sec.files[textOf(filings[4])] = strings.Replace(text(5), "<value>10</value>", "<value>ten</value>", 1)
	w.sec.files[textOf(filings[5])] = strings.Replace(text(6), "<issuerCik>1", "<issuerCik>x", 1)
	delete(w.sec.files, textOf(filings[6]))
	w.mustCatchUp()
	w.wantFilings("beside broken ones", "001", "008", "009")
	w.wantMark("past broken ones", "2026-09-29")
	w.wantAsked("catch-up", "001", "002", "002", "002", "003", "003", "003", "004", "004", "004", "005", "005", "005",
		"006", "006", "006", "007", "007", "007", "008", "009")
	for i := 2; i <= 7; i++ {
		if !strings.Contains(w.logs.String(), accession(i)) {
			t.Errorf("filing %d is not in the log", i)
		}
	}
	if !strings.Contains(w.logs.String(), "passed_over=6") {
		t.Errorf("the summary does not count them:\n%s", w.logs)
	}
	// The next run asks again, and finds one mended.
	w.sec.files[textOf(filings[1])] = filingText(filings[1])
	w.mustCatchUp()
	w.want("the mended one", `SELECT status FROM own_insider_trades WHERE accession = '`+accession(2)+`'`, "counted")
}

func TestCatchUpRefusals(t *testing.T) {
	filings := make([]insiders.Filing, 9)
	for i := range filings {
		filings[i] = form4(i+1, "2026-09-28", by(officer(int64(i+1))), sold("2026-09-25", float64(10+i), 10, 0))
	}
	for name, test := range map[string]struct {
		answers map[int]string // of filings that are not served
		once    bool           // only the first time
		asked   []string
		fails   bool
		stored  []string
	}{
		"five in a row": {
			answers: map[int]string{2: forbidden, 3: forbidden, 4: forbidden, 5: forbidden, 6: forbidden},
			asked:   []string{"001", "002", "003", "004", "005", "006"}, fails: true, stored: []string{"001"},
		},
		// The SEC may answer 403 for one that is not there.
		"six, not in a row": {
			answers: map[int]string{1: forbidden, 2: forbidden, 3: forbidden, 4: forbidden, 6: forbidden, 7: forbidden},
			asked:   []string{"001", "002", "003", "004", "005", "006", "007", "008", "009", "001", "002", "003", "004", "006", "007"},
			stored:  []string{"005", "008", "009"},
		},
		"four, a broken one and another": {
			answers: map[int]string{2: forbidden, 3: forbidden, 4: forbidden, 5: forbidden, 6: "", 7: forbidden},
			asked:   []string{"001", "002", "003", "004", "005", "006", "006", "006", "007", "008", "009", "002", "003", "004", "005", "007"},
			stored:  []string{"001", "008", "009"},
		},
		"refused once": {
			answers: map[int]string{2: forbidden, 9: forbidden}, once: true,
			asked:  []string{"001", "002", "003", "004", "005", "006", "007", "008", "009", "002", "009"},
			stored: []string{"001", "002", "003", "004", "005", "006", "007", "008", "009"},
		},
		// The client asks four times. That says nothing about the filing.
		"a server that fails for one": {
			answers: map[int]string{2: busy},
			asked:   []string{"001", "002", "002", "002", "002", "003", "004", "005", "006", "007", "008", "009", "002", "002", "002", "002"},
			fails:   true, stored: []string{"001", "003", "004", "005", "006", "007", "008", "009"},
		},
		"a network that fails for one": {
			answers: map[int]string{9: cutShort},
			asked:   []string{"001", "002", "003", "004", "005", "006", "007", "008", "009", "009", "009", "009", "009", "009", "009", "009"},
			fails:   true, stored: []string{"001", "002", "003", "004", "005", "006", "007", "008"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newInsiderWorld(t)
			w.loadedThrough(backfilled)
			w.day("2026-09-28", filings...)
			for i, answer := range test.answers {
				w.sec.files[textOf(filings[i-1])] = answer
			}
			if test.once { // the second time each is served: 2 after 8 was, and 9 after 2
				w.sec.onAsk = func(path string) {
					switch path {
					case textOf(filings[7]):
						w.sec.files[textOf(filings[1])] = filingText(filings[1])
					case textOf(filings[1]):
						w.sec.files[textOf(filings[8])] = filingText(filings[8])
					}
				}
			}
			err := w.in.CatchUp(t.Context())
			if (err != nil) != test.fails {
				t.Errorf("err = %v, want one: %v", err, test.fails)
			}
			w.wantAsked("catch-up", test.asked...)
			w.wantFilings("", test.stored...)
			mark := "2026-09-28"
			if test.fails {
				mark = backfilled
			}
			w.wantMark("", mark)
		})
	}
}

func TestCatchUpStopped(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough(backfilled)
	filings := make([]insiders.Filing, 9)
	for i := range filings {
		filings[i] = form4(i+1, "2026-09-28", by(officer(int64(i+1))), sold("2026-09-25", float64(10+i), 10, 0))
	}
	w.day("2026-09-28", filings...)
	ctx, stop := context.WithCancel(t.Context())
	w.sec.onAsk = func(path string) {
		if path == textOf(filings[1]) {
			stop()
		}
	}
	// It is no block: the SEC refused nothing.
	if err := w.in.CatchUp(ctx); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "refused") {
		t.Errorf("err = %v, want it canceled", err)
	}
	w.wantMark("after a stop", backfilled)
	w.wantAsked("before the stop", "001", "002")
}

func TestCatchUpFindsALateDay(t *testing.T) {
	w := newInsiderWorld(t)
	w.loadedThrough("2026-09-28")
	filings := fourSales()
	w.day("2026-09-30", filings[0])
	w.mustCatchUp()
	w.wantMark("before the late day", "2026-09-30")
	w.day("2026-09-29", filings[1])
	// The first of the 7 days before the mark, and the day before it.
	w.day("2026-09-23", filings[2])
	w.day("2026-09-21", filings[3])
	w.mustCatchUp()
	w.wantFilings("after the late day", "001", "002", "003")
	w.wantVerdicts("after the late day", "001.1 counted insider true", "002.1 counted insider true", "003.1 counted insider true")
	w.wantMark("after the late day", "2026-09-30")
}

func TestAmendmentOfAnOlderQuarter(t *testing.T) {
	w := newInsiderWorld(t)
	w.publish(insiderQ3, form4(1, "2026-08-05", by(officer(1)), sold("2026-08-04", 10, 9, 90), sold("2026-08-04", 20, 9, 70)))
	w.mustBackfill(InsiderOptions{})
	w.wantVerdicts("before the amendment", "001.1 counted insider true", "001.2 counted insider true")
	w.day("2026-09-28", form4A(2, "2026-09-28", "2026-08-05", by(officer(1)), sold("2026-08-04", 11, 9, 90), sold("2026-08-04", 20, 9, 70)),
		// An amendment without a trade, as of derivatives, changes nothing.
		form4A(3, "2026-09-28", "2026-08-05", by(officer(1))))
	w.mustCatchUp()
	w.wantVerdicts("after the amendment", "001.1 replaced insider true", "001.2 replaced insider true",
		"002.1 counted insider true", "002.2 counted insider true")
	w.wantFilings("after the amendment", "001", "002", "003")
}

func named(name, title string, o insiders.Owner) insiders.Owner {
	o.Name, o.Title = name, title
	return o
}

func TestBackfillReadsUncertainOwners(t *testing.T) {
	const on, traded = "2026-08-05", "2026-08-04"
	fund, boss := named("Fund", "", tenPercent(1)), named("Boss", "President", officer(2))
	// The quarterly file has moved the title and the roles.
	moved := by(named("Fund", "President", officer(1)), named("Boss", "", tenPercent(2)))
	inFile := []insiders.Filing{
		form4(1, on, moved, sold(traded, 10, 9, 0)),
		form4(2, on, moved, sold(traded, 20, 9, 0)), // not there
		form4(3, on, by(tenPercent(3), tenPercent(4)), sold(traded, 30, 9, 0)),
		form4(4, on, by(named("One", "Treasurer", officer(5))), sold(traded, 40, 9, 0)),
		form4(5, on, moved), // no trade
		form4(6, on, moved, other("2025-08-04", 60, 9, 0)), // trimmed
		form4(7, on, moved, sold(traded, 70, 9, 0)),
		form4(8, on, by(named("A", "Chair", director(6)), named("B", "", director(7))), sold(traded, 80, 9, 0)), // not there
	}
	w := newInsiderWorld(t)
	w.publish(insiderQ3, inFile...)
	at := func(n int) string { return "/edgar/data/1/" + accession(n) + ".txt" }
	for _, n := range []int{1, 7} {
		w.sec.files[at(n)] = filingText(form4(n, on, by(fund, boss), sold(traded, 999, 9, 0)))
	}

	// The SEC refuses everything after the first one.
	well := maps.Clone(w.sec.files)
	w.sec.onAsk = func(path string) {
		if path == at(1) {
			for p := range w.sec.files {
				if p != path {
					w.sec.files[p] = forbidden
				}
			}
			for _, n := range []int{2, 8} {
				w.sec.files[at(n)] = forbidden
			}
		}
	}
	if err := w.backfill(InsiderOptions{OtherDays: 100}); err == nil {
		t.Fatal("no error although the SEC refuses everything")
	}
	w.want("state", `SELECT loaded_through::text FROM own_insider_state`)
	w.wantAsked("first run", "001", "002", "007", "008", "002")

	w.sec.files, w.sec.onAsk = well, nil
	w.mustBackfill(InsiderOptions{OtherDays: 100})
	w.wantAsked("next run", "002", "002", "002", "007", "008", "008", "008")
	w.want("owners", `SELECT concat_ws(' ', right(accession, 3), owners_from, owners) FROM own_insider_filings
		WHERE accession IN ('`+accession(1)+`', '`+accession(2)+`', '`+accession(4)+`', '`+accession(7)+`', '`+accession(8)+`') ORDER BY 1`,
		`001 filing [{"cik": 9000000001, "name": "Fund", "tenPercent": true}, {"cik": 9000000002, "name": "Boss", "title": "President", "officer": true}]`,
		`002 file [{"cik": 9000000001, "name": "Fund", "officer": true}, {"cik": 9000000002, "name": "Boss", "tenPercent": true}]`,
		`004 file [{"cik": 9000000005, "name": "One", "title": "Treasurer", "officer": true}]`,
		`007 filing [{"cik": 9000000001, "name": "Fund", "tenPercent": true}, {"cik": 9000000002, "name": "Boss", "title": "President", "officer": true}]`,
		`008 file [{"cik": 9000000006, "name": "A", "director": true}, {"cik": 9000000007, "name": "B", "director": true}]`)
	w.want("trades", `SELECT concat_ws(' ', right(accession, 3), shares, role) FROM own_insider_trades ORDER BY 1`,
		"001 10 ten_percent", "002 20 ten_percent", "003 30 ten_percent", "004 40 insider", "007 70 ten_percent", "008 80 insider")
	w.wantMark("after the next run", backfilled)
}

// Roles decide the verdict, so the owners must be read before it.
func TestBackfillSettlesWithTheRightOwners(t *testing.T) {
	const on, traded = "2026-08-05", "2026-08-04"
	w := newInsiderWorld(t)
	w.publish(insiderQ3, form4(1, on, by(officer(1), tenPercent(2)), sold(traded, 10, 9, 0)))
	w.sec.files["/edgar/data/1/"+accession(1)+".txt"] = filingText(form4(1, on, by(officer(1), outsider(2)), sold(traded, 10, 9, 0)))
	w.mustBackfill(InsiderOptions{})
	w.wantVerdicts("", "001.1 counted insider true")
}

func TestTrimInsiders(t *testing.T) {
	const old, oldTrade, before = "2025-05-05", "2025-05-04", "2026-01-01"
	award := func(shares, after float64) insiders.Trade { return other(oldTrade, shares, 10, after) }
	filings := []insiders.Filing{
		// Goes, but for its sale.
		form4(1, old, by(officer(1)), sold(oldTrade, 10, 10, 90), award(5, 95), changed(award(6, 101), func(t *insiders.Trade) { t.Code = "" })),
		form4(2, old, by(officer(2)), award(7, 7)), // goes
		form4(3, old, by(officer(3))),              // goes
		form4(4, "2026-08-05", by(officer(4))),     // young
		form4(5, "2026-08-05", by(officer(5)), other("2026-08-04", 5, 10, 5)),
		// The amendment corrects two of three trades. With only the sales left it
		// would seem to be about the whole report.
		form4(6, "2025-05-06", by(officer(6)), sold(oldTrade, 20, 10, 80), sold(oldTrade, 25, 10, 55), award(21, 76)),
		form4A(7, "2025-05-20", "2025-05-06", by(officer(6)), sold(oldTrade, 20, 11, 80), award(23, 78)),
		// The same award in the report of someone else, who comes first.
		form4(8, "2025-05-10", by(tenPercent(8)), award(30, 30)),
		form4(9, "2025-05-07", by(officer(9)), award(30, 30), award(31, 61)),
		form4A(10, "2025-05-21", "2025-05-07", by(officer(9)), award(31, 61)),
		// Two originals of a day fit alike, one of them without a trade.
		form4(11, "2025-05-08", by(officer(11)), sold(oldTrade, 40, 10, 60)),
		form4(12, "2025-05-08", by(officer(11))),
		form4A(13, "2025-05-22", "2025-05-08", by(officer(11)), sold(oldTrade, 41, 10, 60)),
		// A later amendment names the day of one without a trade.
		form4(14, "2025-05-09", by(officer(14)), sold(oldTrade, 50, 10, 50), award(51, 101)),
		form4A(15, "2025-05-23", "2025-05-09", by(officer(14))),
		form4A(16, "2025-05-24", "2025-05-23", by(officer(14)), sold(oldTrade, 52, 10, 50)),
		// Such a later one can still come.
		form4A(17, "2025-05-25", "2024-05-05", by(officer(17))),
	}
	w := newInsiderWorld(t)
	w.mustStore(fromFiling, filings...)
	settled := func() map[string]string {
		t.Helper()
		w.exec(`UPDATE own_insider_trades SET status = NULL, role = NULL, value_ok = NULL`)
		if err := w.in.settleIssuers(t.Context(), []int64{1}); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, line := range w.lines(verdictsQuery) {
			row, verdict, _ := strings.Cut(line, " ")
			out[row] = verdict
		}
		return out
	}
	all := settled()
	if len(all) == 0 {
		t.Fatal("nothing settled")
	}
	if all["006.2"] != "counted insider true" || all["009.1"] != "duplicate ten_percent true" || all["011.1"] != "counted insider true" ||
		all["014.1"] != "replaced insider true" {
		t.Errorf("the cases do not show what they should: %v", all)
	}
	if err := w.in.trim(t.Context(), day(before)); err != nil {
		t.Fatal(err)
	}
	w.wantFilings("after the trim", "001", "004", "005", "006", "007", "008", "009", "010", "011", "012", "013", "014", "015", "016", "017")
	left := settled()
	if rows := slices.Sorted(maps.Keys(left)); !slices.Equal(rows, []string{
		"001.1", "005.1", "006.1", "006.2", "006.3", "007.1", "007.2", "008.1", "009.1", "009.2", "010.1", "011.1", "013.1", "014.1", "014.2", "016.1",
	}) {
		t.Errorf("trades left: %q", rows)
	}
	for row, verdict := range left {
		if verdict != all[row] {
			t.Errorf("%s: %q before the trim, %q after it", row, all[row], verdict)
		}
	}
}

// The backfill trims by the day it is complete through.
func TestBackfillTrims(t *testing.T) {
	w := newInsiderWorld(t)
	w.publish(insiderQ3,
		form4(1, "2026-08-05", by(officer(1)), other("2026-06-18", 5, 10, 5), other("2026-06-17", 6, 10, 11), sold("2026-06-17", 1, 10, 10)))
	w.mustBackfill(InsiderOptions{OtherDays: 100})
	w.wantVerdicts("", "001.1 counted insider true", "001.3 counted insider true")
}

func TestInsiderPricesOfEveryClass(t *testing.T) {
	w := newInsiderWorld(t)
	w.price("AAA.A", 1, "2026-06-30", 9000)
	w.price("AAA", 1, "2026-03-31", nil)
	w.price("AAA.A", 1, "2026-03-31", 9000)
	w.mustStore(fromFiling,
		form4(1, "2026-08-05", by(officer(1)), sold("2026-08-04", 1, 8900, 9), sold("2026-08-04", 2, 11, 7), sold("2026-08-04", 3, 300, 4)),
		// Only one class has a price for the first quarter.
		form4(2, "2026-05-05", by(officer(1)), sold("2026-05-04", 1, 11, 9)),
		about(2, form4(3, "2026-08-05", by(officer(1)), sold("2026-08-04", 1, 8900, 9))),
		about(77, form4(4, "2026-08-05", by(officer(1)), sold("2026-08-04", 1, 11, 9))))
	if err := w.in.settleIssuers(t.Context(), []int64{1, 2, 77}); err != nil {
		t.Fatal(err)
	}
	w.wantVerdicts("", "001.1 counted insider true", "001.2 counted insider true", "001.3 counted insider false",
		"002.1 counted insider false", "003.1 counted insider false", "004.1 counted insider false")
}

func TestSettleWritesOnlyChanges(t *testing.T) {
	w := newInsiderWorld(t)
	w.mustStore(fromFiling, form4(1, "2026-08-05", by(officer(1)), sold("2026-08-04", 1, 10, 9)), form4(2, "2026-08-05", by(officer(1)), sold("2026-08-04", 2, 10, 7)))
	versions := func() []string { return w.lines(`SELECT xmin::text FROM own_insider_trades ORDER BY accession`) }
	run := func() (before, after []string) {
		t.Helper()
		before = versions()
		if err := w.in.settleIssuers(t.Context(), []int64{1}); err != nil {
			t.Fatal(err)
		}
		return before, versions()
	}
	run()
	if before, after := run(); !slices.Equal(before, after) {
		t.Errorf("rows were written again: %q, then %q", before, after)
	}
	for _, change := range []string{`status = 'duplicate'`, `role = 'other'`, `value_ok = false`} {
		w.exec(`UPDATE own_insider_trades SET ` + change + ` WHERE accession = '` + accession(1) + `'`)
		if before, after := run(); before[0] == after[0] || before[1] != after[1] {
			t.Errorf("%s: rows were %q, then %q, want only the first written", change, before, after)
		}
		w.wantVerdicts("after "+change, "001.1 counted insider true", "002.1 counted insider true")
	}
}

// What settle gets from the tables is what the readers gave.
func TestInsiderFilingsSurviveStorage(t *testing.T) {
	odd := sold("2026-08-04", 21671.425, 0.1+0.2, 9007199254740993)
	odd.Security, odd.Code, odd.Direct = `Common Stock, par value $0.001 ("Common")`, "", false
	filings := []insiders.Filing{
		about(1, form4(1, "2026-08-05", by(named("Example A, Jr.", "EVP, Sales & Service", officer(1)), director(2), tenPercent(3), outsider(4)),
			odd, noAfter(bought("0202-08-04", 0.01, 0, 0)), changed(sold("2026-08-04", 3, 1e30, 1), func(t *insiders.Trade) { t.Price = nil }))),
		about(1, form4A(2, "2026-08-06", "2026-08-05", by(officer(1)))),
		about(1, form4A(3, "2026-08-06", "2026-08-05", by(officer(1)), sold("2026-08-04", 1234567.89, 118.24, 1140994))),
		about(1, form4(4, "2026-08-06", by(officer(1)))),
	}
	filings[1].OriginalFiledOn = nil
	filings[2].Form = "5/A"
	filings[0].Plan10b51, filings[3].Plan10b51 = new(true), new(false)
	w := newInsiderWorld(t)
	w.mustStore(fromFile, filings...)
	stored, _, err := w.in.filingsOf(t.Context(), []int64{1})
	if err != nil {
		t.Fatal(err)
	}
	got := stored[1]
	slices.SortFunc(got, func(a, b insiders.Filing) int { return cmp.Compare(a.Accession, b.Accession) })
	if len(got) != len(filings) {
		t.Fatalf("%d filings, want %d", len(got), len(filings))
	}
	for i := range got {
		if !reflect.DeepEqual(got[i], filings[i]) {
			t.Errorf("filing %d:\n got %+v\nwant %+v", i+1, got[i], filings[i])
		}
	}
	// A second time nothing changes, also not the owners read from a filing.
	before := w.insiderDump()
	filings[0].Owners = by(outsider(9))
	if n, err := w.in.store(t.Context(), filings, fromFiling); err != nil || n != 0 {
		t.Errorf("stored %d again, %v", n, err)
	}
	if after := w.insiderDump(); !slices.Equal(before, after) {
		t.Error("storing again changed the rows")
	}
	// Postgres takes neither, and a filing must not stop a whole day.
	bad := about(1, form4(5, "2026-08-06", by(named("A\x00\xff", "T\x00\xff", officer(1))), titled("C\x00\xff", sold("2026-08-04", 1, 1, 1))))
	w.mustStore(fromFiling, bad)
	w.want("text", `SELECT concat_ws(' ', owners->0->>'name', owners->0->>'title', security) FROM own_insider_filings JOIN own_insider_trades USING (accession)
		WHERE accession = '`+accession(5)+`'`, "A T C")
}

func TestInsiderLogsSayNothingPersonal(t *testing.T) {
	w := newInsiderWorld(t)
	owner := named("SECRETNAME", "SECRETTITLE", officer(1))
	uncertain := form4(1, "2026-08-05", by(owner, tenPercent(2)), titled("SECRETSHARES", sold("2026-08-04", 10, 9, 0)))
	w.publish(insiderQ3, uncertain)
	var filings []insiders.Filing
	for i := 2; i < 12; i++ {
		filings = append(filings, form4(i, "2026-09-28", by(owner), titled("SECRETSHARES", sold("2026-09-25", float64(i), 10, 0))))
	}
	w.day("2026-09-28", filings...)
	w.sec.files[textOf(filings[0])] = "SECRETBODY"
	delete(w.sec.files, textOf(filings[1]))
	w.sec.files[textOf(filings[2])] = forbidden
	w.mustBackfill(InsiderOptions{})
	w.mustCatchUp()
	for _, f := range filings[3:] {
		w.exec(`DELETE FROM own_insider_filings WHERE accession = $1`, f.Accession)
		w.sec.files[textOf(f)] = cutShort
	}
	err := w.in.CatchUp(t.Context())
	if err == nil {
		t.Fatal("no error without a network")
	}
	said := w.logs.String() + err.Error()
	for _, secret := range []string{"SECRET", "9000000001/", "/edgar/data", "9000000002"} {
		if strings.Contains(said, secret) {
			t.Errorf("%q is in the log or the error:\n%s", secret, said)
		}
	}
	if !strings.Contains(said, accession(2)) {
		t.Error("the broken filing is not named")
	}
}
