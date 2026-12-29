package thirteenf

import (
	"archive/zip"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	infoHeader = "ACCESSION_NUMBER\tINFOTABLE_SK\tNAMEOFISSUER\tTITLEOFCLASS\tCUSIP\tFIGI\tVALUE\tSSHPRNAMT\tSSHPRNAMTTYPE\tPUTCALL\n"
	subHeader  = "ACCESSION_NUMBER\tFILING_DATE\tSUBMISSIONTYPE\tCIK\tPERIODOFREPORT\n"
	covHeader  = "ACCESSION_NUMBER\tAMENDMENTTYPE\tFILINGMANAGER_NAME\n"
)

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// openZip writes the tables into a zip and opens it.
func openZip(t *testing.T, tables map[string]string) *File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "form13f.zip")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	for name, content := range tables {
		e, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

// testTables are small real extracts of one SEC file.
func testTables(t *testing.T) map[string]string {
	t.Helper()
	tables := map[string]string{}
	for _, name := range []string{"SUBMISSION.tsv", "COVERPAGE.tsv", "INFOTABLE.tsv"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		tables[name] = string(b)
	}
	return tables
}

func infoZip(t *testing.T, info string) *File {
	t.Helper()
	return openZip(t, map[string]string{
		"SUBMISSION.tsv": subHeader, "COVERPAGE.tsv": covHeader, "INFOTABLE.tsv": info,
	})
}

func all(string) bool { return true }

func collect(t *testing.T, f *File, keep func(string) bool) []Row {
	t.Helper()
	var rows []Row
	if err := f.Rows(keep, func(r Row) error { rows = append(rows, r); return nil }); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRowsSkipsOptionsAndBonds(t *testing.T) {
	f := infoZip(t, infoHeader+
		"a-1\t1\tALPHABET INC\tCL C\t02079k107\t\t28673271\t84150\tSH\t\n"+
		"a-1\t2\tNVIDIA CORPORATION\tCOM\t67066G104\t\t46191\t7100\tSH\tPut\n"+
		"a-1\t3\tINTEL CORP\tCOM\t458140100\t\t15866\t800\tSH\tCall\n"+
		"a-1\t4\tBEYOND MEAT INC\tDEBT\t08862EAD1\t\t71028\t146187\tPRN\t\n")

	got := collect(t, f, all)
	want := []Row{{Accession: "a-1", CUSIP: "02079K107", Issuer: "ALPHABET INC", Value: 28673271, Shares: 84150}}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
}

func TestRowsKeepsAskedFilingsOnly(t *testing.T) {
	// Windows line ends, a lone quote and a filing that comes back later.
	f := infoZip(t, strings.ReplaceAll(infoHeader+
		"a-1\t1\t\"QUOTED CO\tCOM\t111111111\t\t1\t2\tSH\t\n"+
		"a-2\t2\tOTHER\tCOM\t222222222\t\t3\t4\tSH\t\n"+
		"a-1\t3\tLAST\tCOM\t333333333\t\t5\t6\tSH\t\n", "\n", "\r\n"))

	got := collect(t, f, func(a string) bool { return a == "a-1" })
	want := []Row{
		{Accession: "a-1", CUSIP: "111111111", Issuer: `"QUOTED CO`, Value: 1, Shares: 2},
		{Accession: "a-1", CUSIP: "333333333", Issuer: "LAST", Value: 5, Shares: 6},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
}

func TestRowsReadsRealRows(t *testing.T) {
	f := openZip(t, testTables(t))
	var shares int64
	rows := collect(t, f, func(a string) bool { return a == "0000947871-26-000982" })
	for _, r := range rows {
		shares += r.Shares
	}
	if len(rows) != 4 || shares != 84150+60200+68360+1034294 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestRowsNamesTheBadLine(t *testing.T) {
	good := "a-1\t1\tALPHABET INC\tCL C\t02079K107\t\t1\t2\tSH\t\n"
	for name, bad := range map[string]string{
		"missing column": "a-1\t2\tALPHABET INC\t02079K107\t\t1\t2\tSH\t\n",
		"shifted value":  "a-1\t2\tALPHABET INC\tCL C\t\t\t02079K107\t2\tSH\t\n",
		"bad shares":     "a-1\t2\tALPHABET INC\tCL C\t\t\t1\t02079K107\tSH\t\n",
	} {
		t.Run(name, func(t *testing.T) {
			err := infoZip(t, infoHeader+good+bad).Rows(all, func(Row) error { return nil })
			if err == nil || !strings.Contains(err.Error(), "line 3") {
				t.Fatalf("error = %v, want it to name line 3", err)
			}
			if strings.Contains(err.Error(), "02079K107") {
				t.Fatalf("error holds a CUSIP: %v", err)
			}
		})
	}
}

func TestRowsStopsOnCallbackError(t *testing.T) {
	stop := errors.New("stop")
	calls := 0
	err := openZip(t, testTables(t)).Rows(all, func(Row) error { calls++; return stop })
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("error = %v after %d calls", err, calls)
	}
}

func TestFilings(t *testing.T) {
	got, err := openZip(t, testTables(t)).Filings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("got %d filings, want 6", len(got))
	}
	byAccession := map[string]Filing{}
	for _, f := range got {
		byAccession[f.Accession] = f
	}
	want := Filing{
		Accession: "0001465109-26-000102", CIK: "1465109", Manager: "NEUBERGER BERMAN GROUP LLC",
		Type: "13F-HR/A", Amendment: "RESTATEMENT", Period: date(2026, 6, 30), Filed: date(2026, 10, 27),
	}
	if f := byAccession[want.Accession]; f != want {
		t.Fatalf("filing = %+v, want %+v", f, want)
	}
	effective := Effective(got, date(2026, 9, 30))
	wantEffective := map[string]string{
		"0000947871-26-000982": "1830731",
		"0000905148-26-004586": "1569395",
		"0000905148-26-004633": "1569395",
	}
	if !maps.Equal(effective, wantEffective) {
		t.Fatalf("effective = %v, want %v", effective, wantEffective)
	}
}

func TestOpenWantsAllTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.zip")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(zip.NewWriter(out).Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(path); err == nil {
		_ = f.Close()
		t.Fatal("opened a zip without tables")
	}
}
