package insiders

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Rows of filings 9000000001-26-000011 and so on are the SEC's own, less the
// address columns and with the ticker, remarks and nature of ownership emptied.
// Their accession numbers and row keys are invented, and so is every owner's
// name, number and title. The keys keep their order. Rows of filings a-1, a-2
// and so on are made up.
const (
	subHeader   = "ACCESSION_NUMBER\tFILING_DATE\tPERIOD_OF_REPORT\tDATE_OF_ORIG_SUB\tDOCUMENT_TYPE\tISSUERCIK\tISSUERNAME\tISSUERTRADINGSYMBOL\tREMARKS\tAFF10B5ONE\n"
	ownerHeader = "ACCESSION_NUMBER\tRPTOWNERCIK\tRPTOWNERNAME\tRPTOWNER_RELATIONSHIP\tRPTOWNER_TITLE\tRPTOWNER_TXT\tFILE_NUMBER\n"
	transHeader = "ACCESSION_NUMBER\tNONDERIV_TRANS_SK\tSECURITY_TITLE\tSECURITY_TITLE_FN\tTRANS_DATE\tTRANS_CODE\t" +
		"TRANS_SHARES\tTRANS_PRICEPERSHARE\tTRANS_ACQUIRED_DISP_CD\tSHRS_OWND_FOLWNG_TRANS\tDIRECT_INDIRECT_OWNERSHIP\tNATURE_OF_OWNERSHIP\n"
)

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func writeZip(t *testing.T, tables map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "form345.zip")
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
	return path
}

func tables(sub, owners, trans string) map[string]string {
	return map[string]string{"SUBMISSION.tsv": sub, "REPORTINGOWNER.tsv": owners, "NONDERIV_TRANS.tsv": trans}
}

func readAll(t *testing.T, path string) []Filing {
	t.Helper()
	var filings []Filing
	if err := ReadFile(path, func(f Filing) error { filings = append(filings, f); return nil }); err != nil {
		t.Fatal(err)
	}
	return filings
}

func compare(t *testing.T, got, want []Filing) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d filings, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("filing %d:\n got %s\nwant %s", i, show(got[i]), show(want[i]))
		}
	}
}

// show prints a filing with what its pointers point at.
func show(f Filing) string {
	b, err := json.Marshal(f)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// TestReadFile reads rows of 2026q3. Their accession numbers are in no order,
// since filings must come in that of the file.
func TestReadFile(t *testing.T) {
	path := writeZip(t, tables(
		subHeader+
			"9000000001-26-000014\t31-JUL-2026\t27-JUL-2026\t\t3\t0001880661\tTPG Inc.\t\t\t\n"+
			"9000000001-26-000016\t31-JUL-2026\t29-JUL-2026\t\t4\t0001496443\tPaysign, Inc.\t\t\t1\n"+
			"9000000001-26-000012\t31-JUL-2026\t27-JUL-2026\t28-JUL-2026\t4/A\t0000785557\tDLH Holdings Corp.\t\t\t0\n"+
			"9000000001-26-000017\t31-AUG-2026\t30-JUL-2026\t03-AUG-2026\t4/A\t0002088281\tMidera Food Processing, Inc.\t\t\tfalse\n"+
			"9000000001-26-000011\t28-JUL-2026\t27-JUL-2026\t\t4\t0001172052\tSAFETY INSURANCE GROUP INC\t\t\t0\n"+
			"9000000001-26-000015\t20-AUG-2026\t18-AUG-2026\t\t4\t0001088856\tCORCEPT THERAPEUTICS INC\t\t\ttrue\n"+
			"9000000001-26-000013\t07-AUG-2026\t05-AUG-2026\t\t4\t0000319201\tKLA CORP\t\t\tfalse\n",
		ownerHeader+
			// The owner table has its own order.
			"9000000001-26-000017\t9000000001\tExample Dana\tDirector\t\t\t\n"+
			"9000000001-26-000015\t9000000002\tExample Grace\tDirector\t\t\t\n"+
			"9000000001-26-000013\t9000000003\tExample Erin\tOfficer\tEVP, Sales & Service\t\t\n"+
			"9000000001-26-000016\t9000000004\tExample Frank\tDirector,Officer,TenPercentOwner\tTreasurer\t\t\n"+
			"9000000001-26-000012\t9000000005\tExample Carol\tTenPercentOwner\t\t\t\n"+
			"9000000001-26-000014\t9000000006\tExample Alice\tOfficer\tTreasurer\t\t\n"+
			"9000000001-26-000011\t9000000007\tExample Partners LP\tTenPercentOwner\t\t\t\n"+
			"9000000001-26-000011\t9000000008\tExample Holdings LLC\tTenPercentOwner\t\t\t\n",
		transHeader+
			"9000000001-26-000017\t15\tCommon Stock\t\t30-JUL-2026\tA\t3802.0\t\tA\t15391.0\tD\t\n"+
			"9000000001-26-000017\t14\tCommon Stock\t\t30-JUL-2026\tA\t1870.0\t\tA\t11589.0\tD\t\n"+
			"9000000001-26-000015\t11\tCommon Stock\t\t18-AUG-2026\tS\t91167.0\t118.24\tD\t1140994.0\tI\t\n"+
			"9000000001-26-000015\t13\tCommon Stock\t\t18-AUG-2026\tS\t400.0\t119.64\tD\t1133539.0\tI\t\n"+
			"9000000001-26-000015\t12\tCommon Stock\t\t18-AUG-2026\tS\t7055.0\t118.88\tD\t1133939.0\tI\t\n"+
			"9000000001-26-000015\t10\tCommon Stock\t\t18-AUG-2026\tS\t4984.0\t117.47\tD\t1232161.0\tI\t\n"+
			"9000000001-26-000013\t7\tCommon Stock\t\t06-AUG-2026\tF\t21671.42\t192.8\tD\t244256.36\tD\t\n"+
			"9000000001-26-000013\t6\tCommon Stock\t\t06-AUG-2026\tA\t87420.0\t0.0\tA\t265927.77\tD\t\n"+
			"9000000001-26-000013\t5\tCommon Stock\t\t05-AUG-2026\tA\t24410.85\t0.0\tA\t178507.77\tD\t\n"+
			"9000000001-26-000013\t8\tCommon Stock\t\t06-AUG-2026\tA\t62475.7\t0.0\tA\t306732.06\tD\t\n"+
			"9000000001-26-000013\t9\tCommon Stock\t\t06-AUG-2026\tF\t30975.45\t192.8\tD\t275756.6\tD\t\n"+
			"9000000001-26-000016\t4\tCommon Stock\t\t29-JUL-2026\tS\t50000.0\t9.38\tD\t9222027.0\tD\t\n"+
			"9000000001-26-000012\t1\t\"Common Stock, par value $0.001 per share (\"\"Common Stock\"\")\"\t\t27-JUL-2026\tP\t10.0\t5.09\tA\t2158780.0\tI\t\n"+
			"9000000001-26-000011\t3\tCommon Stock\t\t27-JUL-2026\tS\t774177.0\t103.05\tD\t473387.0\tI\t\n"+
			"9000000001-26-000011\t2\tCommon Stock\t\t27-JUL-2026\tS\t466175.0\t103.09\tD\t1247564.0\tI\t\n",
	))

	const common = "Common Stock"
	compare(t, readAll(t, path), []Filing{
		{
			Accession: "9000000001-26-000016", Form: "4", IssuerCIK: 1496443, FiledOn: date(2026, 7, 31),
			Plan10b51: new(true),
			Owners:    []Owner{{CIK: 9000000004, Name: "Example Frank", Title: "Treasurer", Officer: true, Director: true, TenPercent: true}},
			Trades: []Trade{
				{Line: 1, On: date(2026, 7, 29), Code: "S", Security: common, Shares: 50000, Price: new(9.38), After: new(9222027.0), Direct: true},
			},
		},
		{
			Accession: "9000000001-26-000012", Form: "4/A", IssuerCIK: 785557, FiledOn: date(2026, 7, 31),
			OriginalFiledOn: new(date(2026, 7, 28)), Plan10b51: new(false),
			Owners: []Owner{{CIK: 9000000005, Name: "Example Carol", TenPercent: true}},
			Trades: []Trade{
				{Line: 1, On: date(2026, 7, 27), Code: "P", Acquired: true, Security: `Common Stock, par value $0.001 per share ("Common Stock")`, Shares: 10, Price: new(5.09), After: new(2158780.0)},
			},
		},
		{
			Accession: "9000000001-26-000017", Form: "4/A", IssuerCIK: 2088281, FiledOn: date(2026, 8, 31),
			OriginalFiledOn: new(date(2026, 8, 3)), Plan10b51: new(false),
			Owners: []Owner{{CIK: 9000000001, Name: "Example Dana", Director: true}},
			Trades: []Trade{
				{Line: 1, On: date(2026, 7, 30), Code: "A", Acquired: true, Security: common, Shares: 1870, After: new(11589.0), Direct: true},
				{Line: 2, On: date(2026, 7, 30), Code: "A", Acquired: true, Security: common, Shares: 3802, After: new(15391.0), Direct: true},
			},
		},
		{
			Accession: "9000000001-26-000011", Form: "4", IssuerCIK: 1172052, FiledOn: date(2026, 7, 28),
			Plan10b51: new(false),
			Owners: []Owner{
				{CIK: 9000000007, Name: "Example Partners LP", TenPercent: true},
				{CIK: 9000000008, Name: "Example Holdings LLC", TenPercent: true},
			},
			Trades: []Trade{
				{Line: 1, On: date(2026, 7, 27), Code: "S", Security: common, Shares: 466175, Price: new(103.09), After: new(1247564.0)},
				{Line: 2, On: date(2026, 7, 27), Code: "S", Security: common, Shares: 774177, Price: new(103.05), After: new(473387.0)},
			},
		},
		{
			Accession: "9000000001-26-000015", Form: "4", IssuerCIK: 1088856, FiledOn: date(2026, 8, 20),
			Plan10b51: new(true),
			Owners:    []Owner{{CIK: 9000000002, Name: "Example Grace", Director: true}},
			Trades: []Trade{
				{Line: 1, On: date(2026, 8, 18), Code: "S", Security: common, Shares: 4984, Price: new(117.47), After: new(1232161.0)},
				{Line: 2, On: date(2026, 8, 18), Code: "S", Security: common, Shares: 91167, Price: new(118.24), After: new(1140994.0)},
				{Line: 3, On: date(2026, 8, 18), Code: "S", Security: common, Shares: 7055, Price: new(118.88), After: new(1133939.0)},
				{Line: 4, On: date(2026, 8, 18), Code: "S", Security: common, Shares: 400, Price: new(119.64), After: new(1133539.0)},
			},
		},
		{
			Accession: "9000000001-26-000013", Form: "4", IssuerCIK: 319201, FiledOn: date(2026, 8, 7),
			Plan10b51: new(false),
			Owners:    []Owner{{CIK: 9000000003, Name: "Example Erin", Title: "EVP, Sales & Service", Officer: true}},
			Trades: []Trade{
				{Line: 1, On: date(2026, 8, 5), Code: "A", Acquired: true, Security: common, Shares: 24410.85, Price: new(0.0), After: new(178507.77), Direct: true},
				{Line: 2, On: date(2026, 8, 6), Code: "A", Acquired: true, Security: common, Shares: 87420, Price: new(0.0), After: new(265927.77), Direct: true},
				{Line: 3, On: date(2026, 8, 6), Code: "F", Security: common, Shares: 21671.42, Price: new(192.8), After: new(244256.36), Direct: true},
				{Line: 4, On: date(2026, 8, 6), Code: "A", Acquired: true, Security: common, Shares: 62475.7, Price: new(0.0), After: new(306732.06), Direct: true},
				{Line: 5, On: date(2026, 8, 6), Code: "F", Security: common, Shares: 30975.45, Price: new(192.8), After: new(275756.6), Direct: true},
			},
		},
	})
}

// TestReadFileFrom2021 reads rows of 2021q4, which has no AFF10B5ONE, joins
// "Other" to the relationship before it without a comma, and has owners
// without a name.
func TestReadFileFrom2021(t *testing.T) {
	path := writeZip(t, tables(
		strings.Replace(subHeader, "\tAFF10B5ONE", "", 1)+
			"9000000001-21-000011\t29-DEC-2021\t11-FEB-2021\t18-FEB-2021\t4/A\t0001047127\tAMKOR TECHNOLOGY, INC.\t\t\n"+
			"9000000001-21-000012\t28-DEC-2021\t24-DEC-2021\t\t4\t0000719274\t\t\t\n",
		ownerHeader+
			"9000000001-21-000011\t9000000001\tExample Trust\tDirector,TenPercentOwnerOther\t\t\t\n"+
			"9000000001-21-000012\t9000000002\t\tDirector,Officer\tController and Treasurer\t\t\n",
		transHeader+
			"9000000001-21-000011\t2\tCommon Stock\t\t11-FEB-2021\tA\t10893.0\t0.0\tA\t1275770.0\tD\t\n"+
			"9000000001-21-000012\t1\tCommon Stock\t\t24-DEC-2021\tA\t10.0\t0.0\tA\t40957.0\tD\t\n",
	))

	compare(t, readAll(t, path), []Filing{
		{
			Accession: "9000000001-21-000011", Form: "4/A", IssuerCIK: 1047127, FiledOn: date(2021, 12, 29),
			OriginalFiledOn: new(date(2021, 2, 18)),
			Owners:          []Owner{{CIK: 9000000001, Name: "Example Trust", Director: true, TenPercent: true}},
			Trades: []Trade{
				{Line: 1, On: date(2021, 2, 11), Code: "A", Acquired: true, Security: "Common Stock", Shares: 10893, Price: new(0.0), After: new(1275770.0), Direct: true},
			},
		},
		{
			Accession: "9000000001-21-000012", Form: "4", IssuerCIK: 719274, FiledOn: date(2021, 12, 28),
			Owners: []Owner{{CIK: 9000000002, Title: "Controller and Treasurer", Officer: true, Director: true}},
			Trades: []Trade{
				{Line: 1, On: date(2021, 12, 24), Code: "A", Acquired: true, Security: "Common Stock", Shares: 10, Price: new(0.0), After: new(40957.0), Direct: true},
			},
		},
	})
}

// TestReadFileOddRows holds what the real rows above do not show.
func TestReadFileOddRows(t *testing.T) {
	path := writeZip(t, tables(
		subHeader+
			"a-1\t31-JUL-2026\t29-JUL-2026\t\t4\t0000000001\tExample Co\t\t\t\n"+
			"a-2\t31-JUL-2026\t29-JUL-2026\t\t4\t0000000001\tExample Co\t\t\t0\n"+
			"a-3\t31-JUL-2026\t29-JUL-2026\t\t4\t0000000001\tExample Co\t\t\t0\n"+
			"a-4\t31-JUL-2026\t29-JUL-2026\t\t4\t0000000001\tExample Co\t\t\t0\n",
		ownerHeader+
			"a-1\t9000000001\tExample Alice\tDirector,OfficerOther\tEVP &amp; Secretary\t\t\n"+
			"a-3\t9000000002\tExample Bob\tOther\t\"See \"\"Remarks\"\"\"\t\t\n",
		transHeader+
			// A filing may come back after another one's rows.
			"a-1\t2\tCommon Stock\t\t29-JUL-2026\tS\t1.0\t\tD\t\tI\t\n"+
			"a-2\t3\tCommon Stock\t\t29-JUL-2026\tZ\t2.0\t\tD\t\tI\t\n"+
			"a-1\t1\tCommon Stock\t\t29-JUL-2026\tS\t3.0\t\tD\t\tI\t\n"+
			// The code may be empty.
			"a-4\t4\tCommon Stock\t\t29-JUL-2026\t\t5.0\t\tD\t\tI\t\n",
	))

	filing := func(accession string, plan *bool, owners []Owner, trades ...Trade) Filing {
		return Filing{Accession: accession, Form: "4", IssuerCIK: 1, FiledOn: date(2026, 7, 31), Plan10b51: plan, Owners: owners, Trades: trades}
	}
	trade := func(line int, code string, shares float64) Trade {
		return Trade{Line: line, On: date(2026, 7, 29), Code: code, Security: "Common Stock", Shares: shares}
	}
	compare(t, readAll(t, path), []Filing{
		filing("a-1", nil, []Owner{{CIK: 9000000001, Name: "Example Alice", Title: "EVP & Secretary", Officer: true, Director: true}},
			trade(1, "S", 3), trade(2, "S", 1)),
		// A code the SEC adds later is kept.
		filing("a-2", new(false), nil, trade(1, "Z", 2)),
		// No share rows: the filing is about derivatives only.
		filing("a-3", new(false), []Owner{{CIK: 9000000002, Name: "Example Bob", Title: `See "Remarks"`}}),
		filing("a-4", new(false), nil, trade(1, "", 5)),
	})
}

// TestReadFileSortsOwners: the owner table keeps no order of its own.
func TestReadFileSortsOwners(t *testing.T) {
	path := writeZip(t, tables(
		subHeader+"a-1\t31-JUL-2026\t29-JUL-2026\t\t4\t0000000001\tExample Co\t\t\t0\n",
		ownerHeader+
			"a-1\t9000000003\tExample Alice\tDirector\t\t\t\n"+
			"a-1\t9000000001\tExample Fund LP\tTenPercentOwner\t\t\t\n"+
			"a-1\t9000000002\tExample Capital LLC\tTenPercentOwner\t\t\t\n",
		transHeader,
	))

	got := readAll(t, path)
	want := []Owner{
		{CIK: 9000000001, Name: "Example Fund LP", TenPercent: true},
		{CIK: 9000000002, Name: "Example Capital LLC", TenPercent: true},
		{CIK: 9000000003, Name: "Example Alice", Director: true},
	}
	if len(got) != 1 || !slices.Equal(got[0].Owners, want) {
		t.Fatalf("filings = %+v, want the owners %+v", got, want)
	}
}

// TestReadFileKeepsTheAcquiredMark uses the figures of a 2026q3 filing whose
// sales are marked as acquisitions. The people are invented.
func TestReadFileKeepsTheAcquiredMark(t *testing.T) {
	path := writeZip(t, tables(
		subHeader+"a-1\t22-SEP-2026\t18-SEP-2026\t\t4\t0000884624\t\t\t\t0\n",
		ownerHeader+"a-1\t9000000001\tExample Fund LP\tTenPercentOwner\t\t\t\n",
		transHeader+
			"a-1\t1\tCommon Stock, $0.10 par value per share\t\t18-SEP-2026\tS\t120000.0\t8.74\tA\t3581216.0\tI\t\n"+
			"a-1\t2\tCommon Stock, $0.10 par value per share\t\t21-SEP-2026\tS\t190000.0\t8.86\tA\t3771216.0\tI\t\n",
	))

	got := readAll(t, path)
	if len(got) != 1 || len(got[0].Trades) != 2 {
		t.Fatalf("filings = %+v", got)
	}
	for _, trade := range got[0].Trades {
		if trade.Code != "S" || !trade.Acquired {
			t.Errorf("trade = %+v, want an S marked as acquired", trade)
		}
	}
}

func TestReadFileRefusesAHugeTable(t *testing.T) {
	for _, table := range []string{"SUBMISSION.tsv", "REPORTINGOWNER.tsv", "NONDERIV_TRANS.tsv"} {
		// The entry claims a size it does not have, so no big file is needed.
		path := filepath.Join(t.TempDir(), "form345.zip")
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		w := zip.NewWriter(out)
		for name, content := range tables(subHeader, ownerHeader, transHeader) {
			header := &zip.FileHeader{Name: name, Method: zip.Store, CompressedSize64: uint64(len(content)), UncompressedSize64: uint64(len(content))}
			header.CRC32 = crc32.ChecksumIEEE([]byte(content))
			if name == table {
				header.UncompressedSize64 = 200<<20 + 1
			}
			e, err := w.CreateRaw(header)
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

		err = ReadFile(path, func(Filing) error { return nil })
		if err == nil || !strings.Contains(err.Error(), table+": too large") {
			t.Errorf("huge %s: error = %v", table, err)
		}
	}
}

func TestFormThreeIsLeftOut(t *testing.T) {
	var sub, owners, trans strings.Builder
	sub.WriteString(subHeader)
	owners.WriteString(ownerHeader)
	trans.WriteString(transHeader)
	for i, form := range []string{"3", "3/A", "5", "5/A"} {
		accession := "a-" + string(rune('1'+i))
		sub.WriteString(accession + "\t31-JUL-2026\t27-JUL-2026\t\t" + form + "\t0000000001\tExample Co\t\t\t\n")
		owners.WriteString(accession + "\t9000000001\tExample Alice\tOfficer\t\t\t\n")
		// A Form 3 has holdings and no trades; a row of one is passed over.
		trans.WriteString(accession + "\t" + string(rune('1'+i)) + "\tCommon Stock\t\t27-JUL-2026\tG\t1.0\t\tD\t2.0\tD\t\n")
	}

	var forms []string
	for _, f := range readAll(t, writeZip(t, tables(sub.String(), owners.String(), trans.String()))) {
		forms = append(forms, f.Form)
	}
	if want := []string{"5", "5/A"}; !slices.Equal(forms, want) {
		t.Fatalf("forms = %v, want %v", forms, want)
	}
}

const (
	goodSub   = "a-1\t31-JUL-2026\t29-JUL-2026\t\t4\t0001496443\tPaysign, Inc.\tPAYS\t\t1\n"
	goodOwner = "a-1\t9000000001\tExample Alice\tDirector\t\t\t\n"
	goodTrade = "a-1\t1\tCommon Stock\t\t29-JUL-2026\tS\t50000.0\t9.38\tD\t9222027.0\tD\t\n"
)

func TestReadFileNamesTheBadLine(t *testing.T) {
	// secret stands for what a shifted line could put in any column.
	const secret = "SHIFTED VALUE"
	sub := func(old, new string) string { return strings.Replace("b"+goodSub[1:], old, new, 1) }
	owner := func(old, new string) string { return strings.Replace(goodOwner, old, new, 1) }
	trade := func(old, new string) string { return strings.Replace(goodTrade, old, new, 1) }
	for name, bad := range map[string]struct{ table, row, want string }{
		"short line":         {"SUBMISSION.tsv", "b-1\t" + secret + "\n", "columns"},
		"filing twice":       {"SUBMISSION.tsv", goodSub, "accession"},
		"filing date":        {"SUBMISSION.tsv", sub("31-JUL-2026", secret), "FILING_DATE"},
		"original date":      {"SUBMISSION.tsv", sub("\t\t4\t", "\t"+secret+"\t4/A\t"), "DATE_OF_ORIG_SUB"},
		"issuer":             {"SUBMISSION.tsv", sub("0001496443", secret), "ISSUERCIK"},
		"plan flag":          {"SUBMISSION.tsv", sub("\t1\n", "\t"+secret+"\n"), "AFF10B5ONE"},
		"owner of no filing": {"REPORTINGOWNER.tsv", owner("a-1", "z-9"), "no filing"},
		"owner number":       {"REPORTINGOWNER.tsv", owner("9000000001", secret), "RPTOWNERCIK"},
		"trade of no filing": {"NONDERIV_TRANS.tsv", trade("a-1", "z-9"), "no filing"},
		"trade key":          {"NONDERIV_TRANS.tsv", trade("\t1\t", "\t"+secret+"\t"), "NONDERIV_TRANS_SK"},
		"trade date":         {"NONDERIV_TRANS.tsv", trade("29-JUL-2026", secret), "TRANS_DATE"},
		"shares":             {"NONDERIV_TRANS.tsv", trade("50000.0", secret), "TRANS_SHARES"},
		"no shares":          {"NONDERIV_TRANS.tsv", trade("50000.0", ""), "TRANS_SHARES"},
		"shares not finite":  {"NONDERIV_TRANS.tsv", trade("50000.0", "NaN"), "TRANS_SHARES"},
		"negative price":     {"NONDERIV_TRANS.tsv", trade("9.38", "-9.38"), "TRANS_PRICEPERSHARE"},
		"infinite after":     {"NONDERIV_TRANS.tsv", trade("9222027.0", "Inf"), "SHRS_OWND_FOLWNG_TRANS"},
		"acquired mark":      {"NONDERIV_TRANS.tsv", trade("\tD\t9222027.0", "\t"+secret+"\t9222027.0"), "TRANS_ACQUIRED_DISP_CD"},
		"no acquired mark":   {"NONDERIV_TRANS.tsv", trade("\tD\t9222027.0", "\t\t9222027.0"), "TRANS_ACQUIRED_DISP_CD"},
		"ownership":          {"NONDERIV_TRANS.tsv", trade("\tD\t\n", "\t"+secret+"\t\n"), "DIRECT_INDIRECT_OWNERSHIP"},
	} {
		t.Run(name, func(t *testing.T) {
			content := tables(subHeader+goodSub, ownerHeader+goodOwner, transHeader+goodTrade)
			content[bad.table] += bad.row

			calls := 0
			err := ReadFile(writeZip(t, content), func(Filing) error { calls++; return nil })
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range []string{"form345.zip", bad.table + " line 3", bad.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to hold %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "SHIFTED") || calls != 0 {
				t.Errorf("%d calls, error %v", calls, err)
			}
		})
	}
}

func TestReadFileWantsAllTablesAndColumns(t *testing.T) {
	for _, table := range []string{"SUBMISSION.tsv", "REPORTINGOWNER.tsv", "NONDERIV_TRANS.tsv"} {
		content := tables(subHeader, ownerHeader, transHeader)
		delete(content, table)
		err := ReadFile(writeZip(t, content), func(Filing) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "no "+table) {
			t.Errorf("without %s: error = %v", table, err)
		}
	}
	content := tables(subHeader, ownerHeader, strings.Replace(transHeader, "TRANS_CODE", "CODE", 1))
	err := ReadFile(writeZip(t, content), func(Filing) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "NONDERIV_TRANS.tsv: no column TRANS_CODE") {
		t.Errorf("without TRANS_CODE: error = %v", err)
	}
}

func TestReadFileStopsOnCallbackError(t *testing.T) {
	stop := errors.New("stop")
	calls := 0
	path := writeZip(t, tables(subHeader+goodSub+"b"+goodSub[1:], ownerHeader, transHeader))
	err := ReadFile(path, func(Filing) error { calls++; return stop })
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("error = %v after %d calls", err, calls)
	}
}

func TestTextUndoesOnlyTheExportsMarks(t *testing.T) {
	for in, want := range map[string]string{
		` EVP&amp;CFO `:  "EVP&CFO",
		"Head of R&regs": "Head of R&regs",
		`"A" shares`:     `"A" shares`,
		`"Quoted"`:       `"Quoted"`,
		`"`:              `"`,
	} {
		if got := text([]byte(in)); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
}
