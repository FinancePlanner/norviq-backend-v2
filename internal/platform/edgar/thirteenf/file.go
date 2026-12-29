// Package thirteenf reads the SEC's quarterly Form 13F data sets: one zip of
// tab separated tables per filing-date window, listing what large managers
// held at the end of a quarter.
package thirteenf

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	submissionTable = "SUBMISSION.tsv"
	coverTable      = "COVERPAGE.tsv"
	infoTable       = "INFOTABLE.tsv"

	dateLayout = "02-Jan-2006"
	maxLine    = 1 << 20
)

// Filing is one 13F submission. A file holds filings for many report periods.
type Filing struct {
	Accession string
	// CIK is the manager's number without leading zeros.
	CIK     string
	Manager string
	// Type is 13F-HR (holdings), 13F-NT (notice) or either with /A.
	Type string
	// Amendment is empty, RESTATEMENT or NEW HOLDINGS.
	Amendment string
	// Period is the quarter end the filing reports on.
	Period time.Time
	Filed  time.Time
}

// Row is one holding of shares.
type Row struct {
	Accession string
	CUSIP     string
	Issuer    string
	Value     int64
	Shares    int64
}

// File is an open data set.
type File struct {
	zip    *zip.ReadCloser
	tables map[string]*zip.File
}

// Open opens a data set zip.
func Open(name string) (*File, error) {
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, fmt.Errorf("open 13F file: %w", err)
	}
	f := &File{zip: z, tables: map[string]*zip.File{}}
	for _, entry := range z.File {
		f.tables[path.Base(entry.Name)] = entry
	}
	for _, table := range []string{submissionTable, coverTable, infoTable} {
		if f.tables[table] == nil {
			return nil, errors.Join(fmt.Errorf("open 13F file: no %s", table), z.Close())
		}
	}
	return f, nil
}

// Close closes the zip.
func (f *File) Close() error { return f.zip.Close() }

// Filings lists the filings of the file.
func (f *File) Filings() ([]Filing, error) {
	type cover struct{ amendment, manager string }
	covers := map[string]cover{}
	err := f.read(coverTable, []string{"ACCESSION_NUMBER", "AMENDMENTTYPE", "FILINGMANAGER_NAME"},
		func(_ int, v [][]byte) error {
			covers[string(v[0])] = cover{amendment: trimmed(v[1]), manager: trimmed(v[2])}
			return nil
		})
	if err != nil {
		return nil, err
	}

	var filings []Filing
	err = f.read(submissionTable, []string{"ACCESSION_NUMBER", "FILING_DATE", "SUBMISSIONTYPE", "CIK", "PERIODOFREPORT"},
		func(line int, v [][]byte) error {
			filing := Filing{
				Accession: string(v[0]),
				Type:      trimmed(v[2]),
				CIK:       strings.TrimLeft(trimmed(v[3]), "0"),
			}
			c, ok := covers[filing.Accession]
			if !ok {
				return badLine(submissionTable, line, "no cover page")
			}
			filing.Amendment, filing.Manager = c.amendment, c.manager
			var err error
			if filing.Filed, err = time.Parse(dateLayout, string(v[1])); err != nil {
				return badLine(submissionTable, line, "bad FILING_DATE")
			}
			if filing.Period, err = time.Parse(dateLayout, string(v[4])); err != nil {
				return badLine(submissionTable, line, "bad PERIODOFREPORT")
			}
			filings = append(filings, filing)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return filings, nil
}

// Rows calls fn for every share holding of the filings keep asks for, leaving
// out options and principal amounts. It streams the table and stops at fn's
// first error. keep is asked once for each run of rows of one filing.
func (f *File) Rows(keep func(accession string) bool, fn func(Row) error) error {
	var accession string
	var kept bool
	columns := []string{"ACCESSION_NUMBER", "NAMEOFISSUER", "CUSIP", "VALUE", "SSHPRNAMT", "SSHPRNAMTTYPE", "PUTCALL"}
	return f.read(infoTable, columns, func(line int, v [][]byte) error {
		if string(v[5]) != "SH" || len(v[6]) != 0 {
			return nil
		}
		if string(v[0]) != accession {
			accession = string(v[0])
			kept = keep(accession)
		}
		if !kept {
			return nil
		}
		// strconv's errors quote their input, which on a shifted line may be
		// a CUSIP, so they are not passed on.
		value, err := strconv.ParseInt(string(v[3]), 10, 64)
		if err != nil {
			return badLine(infoTable, line, "bad VALUE")
		}
		shares, err := strconv.ParseInt(string(v[4]), 10, 64)
		if err != nil {
			return badLine(infoTable, line, "bad SSHPRNAMT")
		}
		return fn(Row{
			Accession: accession,
			CUSIP:     strings.ToUpper(trimmed(v[2])),
			Issuer:    trimmed(v[1]),
			Value:     value,
			Shares:    shares,
		})
	})
}

// read streams a table and calls fn with the named columns of every line, in
// the order asked. The values are only valid during the call. Lines are split
// on tabs by hand: quotes are literal in these files.
func (f *File) read(table string, columns []string, fn func(line int, values [][]byte) error) (err error) {
	r, err := f.tables[table].Open()
	if err != nil {
		return fmt.Errorf("%s: %w", table, err)
	}
	// Closing a broken entry repeats its read error, so the first one counts.
	defer func() {
		if closeErr := r.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("%s: %w", table, closeErr)
		}
	}()

	src := &source{r: r}
	lines := bufio.NewScanner(src)
	lines.Buffer(make([]byte, 64<<10), maxLine)
	lines.Split(src.lines)

	var fields [][]byte
	var at []int
	values := make([][]byte, len(columns))
	width, line := 0, 0
	for lines.Scan() {
		line++
		if len(lines.Bytes()) == 0 {
			continue
		}
		fields = split(fields[:0], lines.Bytes())
		if at == nil {
			width = len(fields)
			if at, err = positions(fields, columns); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
			continue
		}
		if len(fields) != width {
			return badLine(table, line, fmt.Sprintf("%d columns, want %d", len(fields), width))
		}
		for i, p := range at {
			values[i] = fields[p]
		}
		if err := fn(line, values); err != nil {
			return err
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("%s line %d: %w", table, line+1, err)
	}
	if at == nil {
		return fmt.Errorf("%s: empty", table)
	}
	return nil
}

// source remembers that reading an entry failed.
type source struct {
	r      io.Reader
	failed bool
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.failed = true
	}
	return n, err //nolint:wrapcheck // a Reader hands io.EOF on as it is.
}

// lines is bufio.ScanLines, which takes off both \n and \r\n, except that it
// drops the line a failed read cut short, so that the scanner reports the
// failure and not what is wrong with half a line.
func (s *source) lines(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && s.failed && bytes.IndexByte(data, '\n') < 0 {
		return 0, nil, nil
	}
	return bufio.ScanLines(data, atEOF)
}

// positions finds each column in the header line.
func positions(header [][]byte, columns []string) ([]int, error) {
	at := make([]int, len(columns))
	for i, column := range columns {
		at[i] = -1
		for p, name := range header {
			if string(name) == column {
				at[i] = p
				break
			}
		}
		if at[i] < 0 {
			return nil, fmt.Errorf("no column %s", column)
		}
	}
	return at, nil
}

func split(fields [][]byte, line []byte) [][]byte {
	for {
		field, rest, more := bytes.Cut(line, []byte{'\t'})
		fields = append(fields, field)
		if !more {
			return fields
		}
		line = rest
	}
}

func trimmed(b []byte) string { return string(bytes.TrimSpace(b)) }

func badLine(table string, line int, what string) error {
	return fmt.Errorf("%s line %d: %s", table, line, what)
}
