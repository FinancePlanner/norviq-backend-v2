package insiders

import (
	"errors"
	"net/http"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"norviq-api/internal/platform/edgar"
)

// The filings under testdata/archives/edgar/data and their rows in
// testdata/form345 are the SEC's own, of 2026q3, with invented accession
// numbers, row keys, owner names, owner numbers and officer titles. The keys
// keep their order. Addresses, tickers, footnotes, signatures and natures of
// ownership are taken out, and the amendment is cut to 3 of its 24 trades and 2
// of its 5 holdings.
var saved = map[string]struct {
	issuer    int64
	accession string
}{
	"fractions, true and false":     {319201, "9000000001-26-000001"},
	"an amendment with holdings":    {1000230, "9000000001-26-000002"},
	"five owners and an exhibit":    {1218683, "9000000001-26-000003"},
	"a Form 5, footnotes for price": {1775734, "9000000001-26-000004"},
	"quotes in the title":           {785557, "9000000001-26-000005"},
	"under a 10b5-1 plan":           {1014473, "9000000001-26-000006"},
}

// TestFiling reads a filing from its own document and from the quarterly file.
func TestFiling(t *testing.T) {
	rows := map[string]string{}
	for _, table := range []string{"SUBMISSION.tsv", "REPORTINGOWNER.tsv", "NONDERIV_TRANS.tsv"} {
		b, err := os.ReadFile(path.Join("testdata/form345", table))
		if err != nil {
			t.Fatal(err)
		}
		rows[table] = string(b)
	}
	quarterly := map[string]Filing{}
	for _, f := range readAll(t, writeZip(t, rows)) {
		quarterly[f.Accession] = f
	}
	d := daily(t, &archive{})
	got := map[string]Filing{}
	for name, s := range saved {
		f, err := d.Filing(t.Context(), RefFor(s.issuer, s.accession))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got[name] = f
		want := quarterly[s.accession]
		if len(want.Owners) > 1 {
			f, want = withoutRoles(f), withoutRoles(want)
		}
		if !reflect.DeepEqual(f, want) {
			t.Errorf("%s:\n      got %s\nquarterly %s", name, show(f), show(want))
		}
	}

	// What both readers could have wrong together.
	if want := (Filing{
		Accession: "9000000001-26-000002", Form: "4/A", IssuerCIK: 1000230, FiledOn: date(2026, 7, 2),
		OriginalFiledOn: new(date(2026, 7, 1)), Plan10b51: new(false),
		Owners: []Owner{{CIK: 9000000021, Name: "Example Bob", Title: "Controller and Treasurer", Officer: true, Director: true, TenPercent: true}},
		Trades: []Trade{
			{Line: 1, On: date(2026, 6, 29), Code: "S", Security: "Common Stock", Shares: 100, Price: new(20.7), After: new(1032132.0), Direct: true},
			// Filed as 20.7050.
			{Line: 2, On: date(2026, 6, 29), Code: "S", Security: "Common Stock", Shares: 1058, Price: new(20.71), After: new(1031074.0), Direct: true},
			{Line: 3, On: date(2026, 6, 29), Code: "S", Security: "Common Stock", Shares: 830, Price: new(20.71), After: new(1030244.0), Direct: true},
		},
	}); !reflect.DeepEqual(got["an amendment with holdings"], want) {
		t.Errorf("amendment:\n got %s\nwant %s", show(got["an amendment with holdings"]), show(want))
	}
	if plan := got["under a 10b5-1 plan"].Plan10b51; plan == nil || !*plan {
		t.Error("the plan mark is lost")
	}
	// The officer has the title. The quarterly file gives it to the first owner
	// in the form, who has none, and says that its owners are uncertain.
	joint := "five owners and an exhibit"
	owners := []Owner{
		{CIK: 9000000031, Name: "Example Fund LP", TenPercent: true},
		{CIK: 9000000032, Name: "Example Carol", TenPercent: true},
		{CIK: 9000000033, Name: "Example Dana", Title: "SEE REMARKS", Officer: true, TenPercent: true},
		{CIK: 9000000034, Name: "Example Capital LLC", TenPercent: true},
		{CIK: 9000000035, Name: "Example Management LLC", TenPercent: true},
	}
	if !slices.Equal(got[joint].Owners, owners) {
		t.Errorf("owners = %+v, want %+v", got[joint].Owners, owners)
	}
	owners[1].Title, owners[2].Title = owners[2].Title, ""
	if f := quarterly[saved[joint].accession]; !slices.Equal(f.Owners, owners) || !f.OwnersUncertain() {
		t.Errorf("quarterly owners = %+v, uncertain %v, want %+v", f.Owners, f.OwnersUncertain(), owners)
	}
}

// withoutRoles leaves the owners' numbers and names.
func withoutRoles(f Filing) Filing {
	owners := make([]Owner, len(f.Owners))
	for i, o := range f.Owners {
		owners[i] = Owner{CIK: o.CIK, Name: o.Name}
	}
	f.Owners = owners
	return f
}

func TestOwnersUncertain(t *testing.T) {
	officer, titled := Owner{Officer: true}, Owner{Officer: true, Title: "CEO"}
	for name, test := range map[string]struct {
		owners []Owner
		want   bool
	}{
		"nobody":                  {nil, false},
		"one owner with a title":  {[]Owner{titled}, false},
		"equal roles":             {[]Owner{{CIK: 1, Name: "A", TenPercent: true}, {CIK: 2, Name: "B", TenPercent: true}}, false},
		"no roles":                {[]Owner{{CIK: 1}, {CIK: 2}}, false},
		"one officer":             {[]Owner{officer, {}}, true},
		"one director":            {[]Owner{{}, {Director: true}}, true},
		"one 10% owner":           {[]Owner{{}, {}, {TenPercent: true}}, true},
		"a title":                 {[]Owner{titled, officer}, true},
		"equal roles and titles":  {[]Owner{titled, titled}, true},
		"a title on the last one": {[]Owner{officer, officer, titled}, true},
	} {
		if got := (Filing{Owners: test.owners}).OwnersUncertain(); got != test.want {
			t.Errorf("%s: uncertain = %v, want %v", name, got, test.want)
		}
	}
}

const (
	madeUp     = "9000000001-26-000009"
	madeUpPath = "/edgar/data/1/" + madeUp + ".txt"
	madeUpForm = `<SEC-DOCUMENT>
FILED AS OF DATE:		20260731
<DOCUMENT>
<TYPE>4
<TEXT>
<XML>
<?xml version="1.0"?>
<ownershipDocument><documentType>4</documentType><issuer><issuerCik>1</issuerCik><issuerTradingSymbol>SECRET</issuerTradingSymbol></issuer>
<reportingOwner><reportingOwnerId><rptOwnerCik>9000000001</rptOwnerCik><rptOwnerName>Example Alice</rptOwnerName></reportingOwnerId></reportingOwner>
<nonDerivativeTable><nonDerivativeTransaction>
<securityTitle><value>Common Stock</value></securityTitle><transactionDate><value>2026-07-29</value></transactionDate>
<transactionCoding><transactionCode>S</transactionCode></transactionCoding>
<transactionAmounts><transactionShares><value>1</value></transactionShares><transactionPricePerShare><value>2</value></transactionPricePerShare><transactionAcquiredDisposedCode><value>D</value></transactionAcquiredDisposedCode></transactionAmounts>
<postTransactionAmounts><sharesOwnedFollowingTransaction><value>3</value></sharesOwnedFollowingTransaction></postTransactionAmounts>
<ownershipNature><directOrIndirectOwnership><value>I</value></directOrIndirectOwnership></ownershipNature>
</nonDerivativeTransaction></nonDerivativeTable></ownershipDocument>
</XML>
</TEXT>
</DOCUMENT>
`
)

// edited serves the made up filing with a text replaced wherever it stands.
func edited(t *testing.T, old, new string) *Daily {
	t.Helper()
	if !strings.Contains(madeUpForm, old) {
		t.Fatalf("the filing has no %q", old)
	}
	return daily(t, &archive{pages: map[string]string{madeUpPath: strings.ReplaceAll(madeUpForm, old, new)}})
}

// TestFilingOddValues holds what the saved filings do not show.
func TestFilingOddValues(t *testing.T) {
	base := func() Filing {
		return Filing{
			Accession: madeUp, Form: "4", IssuerCIK: 1, FiledOn: date(2026, 7, 31),
			Owners: []Owner{{CIK: 9000000001, Name: "Example Alice"}},
			Trades: []Trade{{Line: 1, On: date(2026, 7, 29), Code: "S", Security: "Common Stock", Shares: 1, Price: new(2.0), After: new(3.0)}},
		}
	}
	for name, test := range map[string]struct {
		old, new string
		change   func(*Filing)
	}{
		"as it is": {"SECRET", "SECRET", func(*Filing) {}},
		"a title over 60 characters": {
			"Common Stock", " " + strings.Repeat("é&amp;", 31),
			func(f *Filing) { f.Trades[0].Security = strings.Repeat("é&", 30) },
		},
		"no space where the title is cut": {
			"Common Stock", strings.Repeat("a", 59) + " bc",
			func(f *Filing) { f.Trades[0].Security = strings.Repeat("a", 59) },
		},
		// A row of the quarterly file has no room for these.
		"line breaks and tabs in a title": {
			"Common Stock", "\n Class A\r\nCommon\tStock,  no&#13;&#10;par ",
			func(f *Filing) { f.Trades[0].Security = "Class A Common Stock,  no par" },
		},
		"a line break in a name": {"Example Alice", "Example\nAlice", func(*Filing) {}},
		"a tab in an officer's title": {
			"</reportingOwnerId>", "</reportingOwnerId><reportingOwnerRelationship><officerTitle>VP,\tSales</officerTitle></reportingOwnerRelationship>",
			func(f *Filing) { f.Owners[0].Title = "VP, Sales" },
		},
		"declared as US-ASCII": {`version="1.0"`, `version="1.0" encoding="us-ascii"`, func(*Filing) {}},
		"a comment in a value": {"<value>2</value>", "<value>2<!-- note --></value>", func(*Filing) {}},
		"text escaped twice":   {"Example Alice", "A &amp;amp; B", func(f *Filing) { f.Owners[0].Name = "A & B" }},
		// 1.005 is a little less than that as a float.
		"half up on the decimals": {"<value>2</value>", "<value> 1.005 </value>", func(f *Filing) { f.Trades[0].Price = new(1.01) }},
		"just under half":         {"<value>2</value>", "<value>1.00499999999999999999</value>", func(f *Filing) { f.Trades[0].Price = new(1.0) }},
		"no whole part":           {"<value>2</value>", "<value>.5</value>", func(f *Filing) { f.Trades[0].Price = new(0.5) }},
		"a footnote as price":     {"<value>2</value>", `<footnoteId id="F1"/>`, func(f *Filing) { f.Trades[0].Price = nil }},
		"the value of the holding only": {
			"<sharesOwnedFollowingTransaction><value>3</value></sharesOwnedFollowingTransaction>",
			"<valueOwnedFollowingTransaction><value>3</value></valueOwnedFollowingTransaction>",
			func(f *Filing) { f.Trades[0].After = nil },
		},
		"no code":            {"<transactionCode>S</transactionCode>", "", func(f *Filing) { f.Trades[0].Code = "" }},
		"a date with a zone": {"2026-07-29", "2026-07-29-05:00", func(*Filing) {}},
		"no original date on a first filing": {
			"<issuer>", "<dateOfOriginalSubmission>2026-07-01</dateOfOriginalSubmission><issuer>", func(*Filing) {},
		},
		"derivatives only": {"nonDerivativeTable>", "derivativeTable>", func(f *Filing) { f.Trades = nil }},
		// It comes after the form, so it is not read.
		"a huge exhibit":   {"</DOCUMENT>\n", "</DOCUMENT>\n<DOCUMENT>\n<TYPE>EX-99\n" + strings.Repeat("x", maxFiling), func(*Filing) {}},
		"an exhibit first": {"<DOCUMENT>", "<DOCUMENT>\n<TYPE>EX-99\n<XML>\n<a/>\n</XML>\n</DOCUMENT>\n<DOCUMENT>", func(*Filing) {}},
	} {
		t.Run(name, func(t *testing.T) {
			want := base()
			test.change(&want)
			got, err := edited(t, test.old, test.new).Filing(t.Context(), RefFor(1, madeUp))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%v\n got %s\nwant %s", err, show(got), show(want))
			}
		})
	}
}

// refused checks that an error names the filing and nothing it holds.
func refused(t *testing.T, name string, f Filing, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), madeUp) {
		t.Errorf("%s: filing = %s, error %v", name, show(f), err)
		return
	}
	for _, private := range []string{"SECRET", "Alice", "edgar/data", "http://"} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("%s: error %q holds %q", name, err, private)
		}
	}
	if !reflect.DeepEqual(f, Filing{}) {
		t.Errorf("%s: a filing beside the error: %s", name, show(f))
	}
}

func TestFilingWithoutXML(t *testing.T) {
	for name, cut := range map[string]string{
		"no start": "<XML>",
		"no end":   "</XML>",
		"no form":  "<TYPE>4",
	} {
		f, err := edited(t, cut, "").Filing(t.Context(), RefFor(1, madeUp))
		refused(t, name, f, err)
	}
	f, err := edited(t, "<ownershipDocument>", "<ownershipDocument>"+strings.Repeat(" ", maxFiling)).Filing(t.Context(), RefFor(1, madeUp))
	refused(t, "too large", f, err)
}

func TestFilingRefusesBadValues(t *testing.T) {
	const doctype = `<!DOCTYPE a [<!ENTITY e SYSTEM "file:///etc/passwd">]>`
	for name, edit := range map[string][2]string{
		"broken XML":       {"</issuer>", "</SECRET>"},
		"another document": {"ownershipDocument>", "SECRET>"},
		"an entity":        {"<ownershipDocument><documentType>4", doctype + "<ownershipDocument><documentType>4&e;"},
		// None of the filings looked at declares one.
		"another encoding":           {`version="1.0"`, `version="1.0" encoding="SECRET"`},
		"form":                       {"<documentType>4", "<documentType>3"},
		"two issuers":                {"</issuer>", "</issuer><issuer><issuerCik>2</issuerCik></issuer>"},
		"two values":                 {"<value>2</value>", "<value>2</value><value>3</value>"},
		"an empty value and another": {"<value>2</value>", "<value/><value>3</value>"},
		"two prices":                 {"<transactionPricePerShare>", "<transactionPricePerShare><value>3</value></transactionPricePerShare><transactionPricePerShare>"},
		"two forms":                  {"<documentType>", "<documentType>4</documentType><documentType>"},
		"an element in a value":      {"<value>2</value>", "<value>2<b>SECRET</b></value>"},
		"a value in a value":         {"<value>2</value>", "<value><value>2</value></value>"},
		"filing date":                {"20260731", "20261331"},
		"no filing date":             {"FILED AS OF DATE", "DATE"},
		"issuer":                     {"<issuerCik>1", "<issuerCik>SECRET"},
		"plan":                       {"<issuer>", "<aff10b5One>SECRET</aff10b5One><issuer>"},
		"original date":              {"<documentType>4", "<dateOfOriginalSubmission>SECRET</dateOfOriginalSubmission><documentType>4/A"},
		"owner number":               {"<rptOwnerCik>9", "<rptOwnerCik>SECRET"},
		"no owner":                   {"reportingOwner>", "x>"},
		"role":                       {"</reportingOwnerId>", "</reportingOwnerId><reportingOwnerRelationship><isOfficer>SECRET</isOfficer></reportingOwnerRelationship>"},
		"trade date":                 {"2026-07-29", "SECRET"},
		"no shares":                  {"<value>1</value>", ""},
		"shares":                     {"<value>1</value>", "<value>1,000 SECRET</value>"},
		"negative price":             {"<value>2</value>", "<value>-2</value>"},
		"exponent":                   {"<value>3</value>", "<value>1e999999999</value>"},
		"endless digits":             {"<value>3</value>", "<value>" + strings.Repeat("9", 400) + "</value>"},
		"acquired mark":              {"<value>D</value>", "<value>SECRET</value>"},
		"ownership":                  {"<value>I</value>", "<value>SECRET</value>"},
	} {
		f, err := edited(t, edit[0], edit[1]).Filing(t.Context(), RefFor(1, madeUp))
		refused(t, name, f, err)
		if errors.Is(err, ErrNotServed) {
			t.Errorf("%s: %v is ErrNotServed", name, err)
		}
	}
}

func TestFilingNotServed(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		d := daily(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		f, err := d.Filing(t.Context(), RefFor(1, madeUp))
		refused(t, http.StatusText(code), f, err)
		var status *edgar.StatusError
		if !errors.As(err, &status) || status.Code != code || errors.Is(err, ErrNotReady) || !errors.Is(err, ErrNotServed) {
			t.Errorf("error = %#v, want status %d", err, code)
		}
	}
	d := daily(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	f, err := d.Filing(t.Context(), RefFor(1, madeUp))
	refused(t, "network", f, err)
	if !errors.Is(err, ErrNotServed) {
		t.Errorf("network: %#v is not ErrNotServed", err)
	}
}

func TestFilingAsksOnlyForAFiling(t *testing.T) {
	sec := &archive{}
	d := daily(t, sec)
	for _, ref := range []Ref{
		{madeUp, "edgar/data/1/../2/" + madeUp + ".txt"},
		{madeUp, "@other.example/edgar/data/1/" + madeUp + ".txt"},
		{madeUp, "edgar/data/1/9000000001-26-000008.txt"},
		{madeUp, ""},
		RefFor(-1, madeUp),
	} {
		f, err := d.Filing(t.Context(), ref)
		refused(t, ref.Path, f, err)
	}
	if f, err := d.Filing(t.Context(), RefFor(1, "../x")); err == nil {
		t.Errorf("filing = %s", show(f))
	}
	if len(sec.asked) != 0 {
		t.Errorf("asked for %v", sec.asked)
	}
}
