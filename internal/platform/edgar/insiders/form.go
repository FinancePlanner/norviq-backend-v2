package insiders

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar"
)

const (
	// maxFiling is the most read of a filing. The form comes first and is under
	// 100 KB with 30 trades; exhibits after it do not matter.
	maxFiling = 8 << 20
	// maxTitle is where the quarterly file cuts the title of a security.
	maxTitle = 60
)

var (
	filedPattern = regexp.MustCompile(`(?m)^FILED AS OF DATE:[ \t]*(\d{8})`)
	// A line break and a tab become a space; spaces stay as they are.
	lineBreaks = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ")
	// The limit on digits keeps the exact arithmetic small.
	amountPattern = regexp.MustCompile(`^(\d{1,40}(\.\d{0,40})?|\.\d{1,40})$`)
)

// ErrNotServed is in the error for a filing the SEC did not hand over, because
// it refused, did not have it or could not be reached. An error without it says
// that the filing itself cannot be read.
var ErrNotServed = errors.New("not served by the SEC")

// Filing reads one filing as filed. Its trades equal those of the same filing
// in the quarterly file, and so does the rest, except the titles and roles of
// a filing for which OwnersUncertain is true: here they are right.
//
// An error names the accession number and nothing else of the filing. It wraps
// an *edgar.StatusError when the SEC did not serve the filing.
func (d *Daily) Filing(ctx context.Context, ref Ref) (Filing, error) {
	f, err := d.filing(ctx, ref)
	if err != nil {
		return Filing{}, fmt.Errorf("insider filing %s: %w", ref.Accession, err)
	}
	return f, nil
}

func (d *Daily) filing(ctx context.Context, ref Ref) (Filing, error) {
	if path := pathPattern.FindStringSubmatch(ref.Path); len(path) != 2 || path[1] != ref.Accession {
		return Filing{}, errors.New("bad path")
	}
	b, err := d.read(ctx, d.baseURL+"/"+ref.Path, maxFiling)
	if err != nil {
		return Filing{}, fetchError{err}
	}
	f, err := parseFiling(b)
	f.Accession = ref.Accession
	return f, err
}

// fetchError leaves out the address, which can hold the number of a person.
type fetchError struct{ err error }

func (e fetchError) Unwrap() error { return e.err }

func (e fetchError) Is(target error) bool { return target == ErrNotServed }

func (e fetchError) Error() string {
	var status *edgar.StatusError
	if errors.As(e.err, &status) {
		return fmt.Sprintf("EDGAR returned %d", status.Code)
	}
	var request *url.Error
	if errors.As(e.err, &request) {
		return request.Err.Error()
	}
	return e.err.Error()
}

// document is what is read of a form. The ticker is left out: it is free text
// that can hold anything.
type document struct {
	XMLName xml.Name `xml:"ownershipDocument"`
	Form    value    `xml:"documentType"`
	Issuers []struct {
		CIK value `xml:"issuerCik"`
	} `xml:"issuer"`
	Original value `xml:"dateOfOriginalSubmission"`
	Plan     value `xml:"aff10b5One"`
	Owners   []struct {
		CIK        value `xml:"reportingOwnerId>rptOwnerCik"`
		Name       value `xml:"reportingOwnerId>rptOwnerName"`
		Director   value `xml:"reportingOwnerRelationship>isDirector"`
		Officer    value `xml:"reportingOwnerRelationship>isOfficer"`
		TenPercent value `xml:"reportingOwnerRelationship>isTenPercentOwner"`
		Title      value `xml:"reportingOwnerRelationship>officerTitle"`
	} `xml:"reportingOwner"`
	// Rows of holdings without a trade have a name of their own.
	Trades []transaction `xml:"nonDerivativeTable>nonDerivativeTransaction"`
}

// transaction holds values that can be missing, with a footnote in their place.
type transaction struct {
	Security  value `xml:"securityTitle>value"`
	On        value `xml:"transactionDate>value"`
	Code      value `xml:"transactionCoding>transactionCode"`
	Shares    value `xml:"transactionAmounts>transactionShares>value"`
	Price     value `xml:"transactionAmounts>transactionPricePerShare>value"`
	Acquired  value `xml:"transactionAmounts>transactionAcquiredDisposedCode>value"`
	After     value `xml:"postTransactionAmounts>sharesOwnedFollowingTransaction>value"`
	Ownership value `xml:"ownershipNature>directOrIndirectOwnership>value"`
}

// value is the text of an element that stands at most once in its place and
// holds nothing but text. Anything else is an error, not a guess at which text
// is meant.
type value struct {
	text string
	set  bool
}

func (v *value) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error {
	if v.set {
		return errors.New("element repeated")
	}
	v.set = true
	var b strings.Builder
	for {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case xml.CharData:
			b.Write(token)
		case xml.StartElement:
			return errors.New("element in a value")
		case xml.EndElement:
			v.text = strings.TrimSpace(b.String())
			return nil
		}
	}
}

// line is free text on one line, as a row of the quarterly file holds it.
func (v *value) line() string {
	return text([]byte(lineBreaks.Replace(v.text)))
}

// parseFiling reads a whole submission: a header and one or more documents.
// Errors of xml, strconv and time quote their input, so they are not passed on.
func parseFiling(b []byte) (Filing, error) {
	header, _, _ := bytes.Cut(b, []byte("<DOCUMENT>"))
	// The form itself has no filing date.
	filed := filedPattern.FindSubmatch(header)
	if filed == nil {
		return Filing{}, errors.New("no filing date")
	}
	filedOn, err := time.Parse("20060102", string(filed[1]))
	if err != nil {
		return Filing{}, errors.New("bad filing date")
	}
	form := formXML(b)
	if form == nil {
		return Filing{}, errors.New("no XML of a Form 4 or 5")
	}
	var doc document
	// It loads no external entities and knows none that a document declares.
	decoder := xml.NewDecoder(bytes.NewReader(form))
	decoder.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		// ASCII is UTF-8 already.
		if strings.EqualFold(charset, "US-ASCII") {
			return r, nil
		}
		return nil, errors.New("unknown encoding")
	}
	if err := decoder.Decode(&doc); err != nil {
		return Filing{}, errors.New("XML cannot be read")
	}

	f := Filing{Form: doc.Form.text, FiledOn: filedOn}
	if !isForm4or5(f.Form) {
		return Filing{}, errors.New("bad documentType")
	}
	if len(doc.Issuers) != 1 {
		return Filing{}, errors.New("not one issuer")
	}
	if f.IssuerCIK, err = cik([]byte(doc.Issuers[0].CIK.text)); err != nil {
		return Filing{}, errors.New("bad issuerCik")
	}
	if original := doc.Original.text; strings.HasSuffix(f.Form, "/A") && original != "" {
		on, err := formDate(original)
		if err != nil {
			return Filing{}, errors.New("bad dateOfOriginalSubmission")
		}
		f.OriginalFiledOn = &on
	}
	if f.Plan10b51, err = mark(doc.Plan.text); err != nil {
		return Filing{}, errors.New("bad aff10b5One")
	}
	if len(doc.Owners) == 0 {
		return Filing{}, errors.New("no reportingOwner")
	}
	for i := range doc.Owners {
		o := &doc.Owners[i]
		bad := func(what string) (Filing, error) { return Filing{}, fmt.Errorf("owner %d: bad %s", i+1, what) }
		owner := Owner{Name: o.Name.line(), Title: o.Title.line()}
		if owner.CIK, err = cik([]byte(o.CIK.text)); err != nil {
			return bad("rptOwnerCik")
		}
		for _, role := range []struct {
			name, value string
			to          *bool
		}{
			{"isDirector", o.Director.text, &owner.Director},
			{"isOfficer", o.Officer.text, &owner.Officer},
			{"isTenPercentOwner", o.TenPercent.text, &owner.TenPercent},
		} {
			set, err := mark(role.value)
			if err != nil {
				return bad(role.name)
			}
			*role.to = set != nil && *set
		}
		f.Owners = append(f.Owners, owner)
	}
	sortOwners(f.Owners)
	for i := range doc.Trades {
		trade, err := doc.Trades[i].trade()
		if err != nil {
			return Filing{}, fmt.Errorf("trade %d: %w", i+1, err)
		}
		trade.Line = i + 1
		f.Trades = append(f.Trades, trade)
	}
	return f, nil
}

// formXML finds the XML of the form between a submission's documents, nil when
// there is none.
func formXML(b []byte) []byte {
	for _, doc := range bytes.Split(b, []byte("<DOCUMENT>"))[1:] {
		_, kind, _ := bytes.Cut(doc, []byte("<TYPE>"))
		kind, _, _ = bytes.Cut(kind, []byte("\n"))
		if !isForm4or5(trimmed(kind)) {
			continue
		}
		_, form, started := bytes.Cut(doc, []byte("<XML>"))
		form, _, ended := bytes.Cut(form, []byte("</XML>"))
		if started && ended {
			return bytes.TrimSpace(form)
		}
	}
	return nil
}

func (row *transaction) trade() (Trade, error) {
	t := Trade{Code: row.Code.text, Security: row.Security.line()}
	if title := []rune(t.Security); len(title) > maxTitle {
		t.Security = strings.TrimSpace(string(title[:maxTitle]))
	}
	var err error
	if t.On, err = formDate(row.On.text); err != nil {
		return Trade{}, errors.New("bad transactionDate")
	}
	shares, err := rounded(row.Shares.text)
	if err != nil || shares == nil {
		return Trade{}, errors.New("bad transactionShares")
	}
	t.Shares = *shares
	if t.Price, err = rounded(row.Price.text); err != nil {
		return Trade{}, errors.New("bad transactionPricePerShare")
	}
	if t.After, err = rounded(row.After.text); err != nil {
		return Trade{}, errors.New("bad sharesOwnedFollowingTransaction")
	}
	switch row.Ownership.text {
	case "D":
		t.Direct = true
	case "I":
	default:
		return Trade{}, errors.New("bad directOrIndirectOwnership")
	}
	switch row.Acquired.text {
	case "A":
		t.Acquired = true
	case "D":
	default:
		return Trade{}, errors.New("bad transactionAcquiredDisposedCode")
	}
	return t, nil
}

// mark reads a yes or no, nil when it is left out.
func mark(s string) (*bool, error) {
	switch s {
	case "1", "true":
		return new(true), nil
	case "0", "false":
		return new(false), nil
	case "":
		return nil, nil
	}
	return nil, errors.New("not a boolean")
}

// formDate reads an XML date, which may name a time zone.
func formDate(s string) (time.Time, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t, err = time.Parse(time.DateOnly+"Z07:00", s)
	}
	return dateOf(t), err
}

// rounded reads a count or a price and rounds it as the quarterly file does,
// half up to 2 decimals. It works on the decimals as written: 1.005 is less
// than that as a float. It is nil when the value is left out.
func rounded(s string) (*float64, error) {
	if s == "" {
		return nil, nil
	}
	if !amountPattern.MatchString(s) {
		return nil, errors.New("not an amount")
	}
	n, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, errors.New("not an amount")
	}
	n.Mul(n, big.NewRat(100, 1)).Add(n, big.NewRat(1, 2))
	cents := new(big.Int).Quo(n.Num(), n.Denom())
	amount, _ := new(big.Rat).SetFrac(cents, big.NewInt(100)).Float64()
	return &amount, nil
}
