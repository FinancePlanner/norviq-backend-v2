package insiders

import (
	"archive/zip"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar/tsv"
)

const (
	submissionTable = "SUBMISSION.tsv"
	ownerTable      = "REPORTINGOWNER.tsv"
	tradeTable      = "NONDERIV_TRANS.tsv"

	dateLayout = "02-Jan-2006"
	// maxTable is the most a table may unpack to, since a whole file is held in
	// memory. The largest one read is under 10 MB.
	maxTable = 200 << 20
)

// ReadFile calls fn for every Form 4 and 5 of a quarterly data set, and every
// amendment of one, in the order the file lists them. It stops at fn's first
// error. The whole file is read before the first call, so a broken one gives
// no filings at all.
func ReadFile(path string, fn func(Filing) error) error {
	filings, err := load(path)
	if err != nil {
		return fmt.Errorf("insider file %s: %w", filepath.Base(path), err)
	}
	for _, f := range filings {
		if err := fn(f.Filing); err != nil {
			return err
		}
	}
	return nil
}

// filing is a Filing being put together.
type filing struct {
	Filing
	// rows are its trades with the SEC's key, which follows the order of the
	// form. The table holds them in no order.
	rows []row
}

type row struct {
	key int64
	Trade
}

func load(name string) (filings []*filing, err error) {
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, z.Close()) }()
	tables := map[string]*zip.File{}
	for _, entry := range z.File {
		tables[path.Base(entry.Name)] = entry
	}
	for _, table := range []string{submissionTable, ownerTable, tradeTable} {
		if tables[table] == nil {
			return nil, fmt.Errorf("no %s", table)
		}
		// The zip reader fails on an entry that unpacks to more than it says.
		if tables[table].UncompressedSize64 > maxTable {
			return nil, fmt.Errorf("%s: too large", table)
		}
	}

	// The owner and trade tables are in their own orders, so the filings are
	// kept by accession number. A Form 3 is kept as nil: its rows are known
	// and not wanted.
	byAccession := map[string]*filing{}
	if filings, err = readSubmissions(tables[submissionTable], byAccession); err != nil {
		return nil, err
	}
	if err := readOwners(tables[ownerTable], byAccession); err != nil {
		return nil, err
	}
	if err := readTrades(tables[tradeTable], byAccession); err != nil {
		return nil, err
	}

	for _, f := range filings {
		slices.SortFunc(f.rows, func(a, b row) int { return cmp.Compare(a.key, b.key) })
		for i, r := range f.rows {
			r.Line = i + 1
			f.Trades = append(f.Trades, r.Trade)
		}
		f.rows = nil
		sortOwners(f.Owners)
	}
	return filings, nil
}

// readSubmissions lists the Forms 4 and 5. The ticker is not asked for: it is
// free text that can hold anything.
func readSubmissions(entry *zip.File, byAccession map[string]*filing) ([]*filing, error) {
	columns := []string{"ACCESSION_NUMBER", "FILING_DATE", "DATE_OF_ORIG_SUB", "DOCUMENT_TYPE", "ISSUERCIK"}
	var filings []*filing
	// Files made before the box existed have no AFF10B5ONE.
	err := tsv.Read(entry, columns, []string{"AFF10B5ONE"}, func(line int, v [][]byte) error {
		bad := func(what string) error { return tsv.BadLine(submissionTable, line, what) }
		accession, form := string(v[0]), trimmed(v[3])
		if _, ok := byAccession[accession]; ok {
			return bad("accession number listed twice")
		}
		switch form {
		case "4", "4/A", "5", "5/A":
		default:
			byAccession[accession] = nil
			return nil
		}
		f := &filing{Filing: Filing{Accession: accession, Form: form}}
		var err error
		if f.FiledOn, err = time.Parse(dateLayout, string(v[1])); err != nil {
			return bad("bad FILING_DATE")
		}
		if strings.HasSuffix(form, "/A") && len(v[2]) != 0 {
			original, err := time.Parse(dateLayout, string(v[2]))
			if err != nil {
				return bad("bad DATE_OF_ORIG_SUB")
			}
			f.OriginalFiledOn = &original
		}
		if f.IssuerCIK, err = cik(v[4]); err != nil {
			return bad("bad ISSUERCIK")
		}
		switch trimmed(v[5]) {
		case "1", "true":
			f.Plan10b51 = new(true)
		case "0", "false":
			f.Plan10b51 = new(false)
		case "":
		default:
			return bad("bad AFF10B5ONE")
		}
		byAccession[accession] = f
		filings = append(filings, f)
		return nil
	})
	return filings, err
}

func readOwners(entry *zip.File, byAccession map[string]*filing) error {
	columns := []string{"ACCESSION_NUMBER", "RPTOWNERCIK", "RPTOWNERNAME", "RPTOWNER_RELATIONSHIP", "RPTOWNER_TITLE"}
	return tsv.Read(entry, columns, nil, func(line int, v [][]byte) error {
		bad := func(what string) error { return tsv.BadLine(ownerTable, line, what) }
		f, ok := byAccession[string(v[0])]
		if !ok {
			return bad("no filing with its accession number")
		}
		if f == nil {
			return nil
		}
		number, err := cik(v[1])
		if err != nil {
			return bad("bad RPTOWNERCIK")
		}
		// Older files join Other to the word before it without a comma, so
		// the list is searched and not split.
		relationship := string(v[3])
		f.Owners = append(f.Owners, Owner{
			CIK:        number,
			Name:       text(v[2]),
			Title:      text(v[4]),
			Officer:    strings.Contains(relationship, "Officer"),
			Director:   strings.Contains(relationship, "Director"),
			TenPercent: strings.Contains(relationship, "TenPercentOwner"),
		})
		return nil
	})
}

func readTrades(entry *zip.File, byAccession map[string]*filing) error {
	columns := []string{
		"ACCESSION_NUMBER", "NONDERIV_TRANS_SK", "SECURITY_TITLE", "TRANS_DATE", "TRANS_CODE",
		"TRANS_SHARES", "TRANS_PRICEPERSHARE", "SHRS_OWND_FOLWNG_TRANS", "DIRECT_INDIRECT_OWNERSHIP",
		"TRANS_ACQUIRED_DISP_CD",
	}
	return tsv.Read(entry, columns, nil, func(line int, v [][]byte) error {
		bad := func(what string) error { return tsv.BadLine(tradeTable, line, what) }
		f, ok := byAccession[string(v[0])]
		if !ok {
			return bad("no filing with its accession number")
		}
		if f == nil {
			return nil
		}
		r := row{Trade: Trade{Code: trimmed(v[4]), Security: text(v[2])}}
		var err error
		// strconv's and time's errors quote their input, so they are not
		// passed on.
		if r.key, err = strconv.ParseInt(string(v[1]), 10, 64); err != nil {
			return bad("bad NONDERIV_TRANS_SK")
		}
		if r.On, err = time.Parse(dateLayout, string(v[3])); err != nil {
			return bad("bad TRANS_DATE")
		}
		shares, err := amount(v[5])
		if err != nil || shares == nil {
			return bad("bad TRANS_SHARES")
		}
		r.Shares = *shares
		if r.Price, err = amount(v[6]); err != nil {
			return bad("bad TRANS_PRICEPERSHARE")
		}
		if r.After, err = amount(v[7]); err != nil {
			return bad("bad SHRS_OWND_FOLWNG_TRANS")
		}
		switch trimmed(v[8]) {
		case "D":
			r.Direct = true
		case "I":
		default:
			return bad("bad DIRECT_INDIRECT_OWNERSHIP")
		}
		switch trimmed(v[9]) {
		case "A":
			r.Acquired = true
		case "D":
		default:
			return bad("bad TRANS_ACQUIRED_DISP_CD")
		}
		f.rows = append(f.rows, r)
		return nil
	})
}

// cik reads the SEC's number for a company or a person.
func cik(b []byte) (int64, error) {
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err == nil && n <= 0 {
		err = errors.New("not positive")
	}
	return n, err
}

// amount reads a count or a price, nil when it is left empty.
func amount(b []byte) (*float64, error) {
	if len(b) == 0 {
		return nil, nil
	}
	n, err := strconv.ParseFloat(string(b), 64)
	// Written so that NaN fails too.
	if err == nil && !(n >= 0 && n <= math.MaxFloat64) {
		err = errors.New("out of range")
	}
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// text reads free text. The export puts a value that holds quotes between
// quotes and doubles the ones inside, and leaves some filers' &amp; as it is.
func text(b []byte) string {
	s := trimmed(b)
	if len(s) > 1 && s[0] == '"' && s[len(s)-1] == '"' && strings.Contains(s[1:len(s)-1], `""`) {
		s = strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return strings.ReplaceAll(s, "&amp;", "&")
}

func trimmed(b []byte) string { return string(bytes.TrimSpace(b)) }
