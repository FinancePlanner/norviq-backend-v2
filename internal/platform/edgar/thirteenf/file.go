// Package thirteenf reads the SEC's quarterly Form 13F data sets: one zip of
// tab separated tables per filing-date window, listing what large managers
// held at the end of a quarter.
package thirteenf

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar/tsv"
)

const (
	submissionTable = "SUBMISSION.tsv"
	coverTable      = "COVERPAGE.tsv"
	infoTable       = "INFOTABLE.tsv"

	dateLayout = "02-Jan-2006"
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
	CUSIP  string
	Value  int64
	Shares int64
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
				return tsv.BadLine(submissionTable, line, "no cover page")
			}
			filing.Amendment, filing.Manager = c.amendment, c.manager
			var err error
			if filing.Filed, err = time.Parse(dateLayout, string(v[1])); err != nil {
				return tsv.BadLine(submissionTable, line, "bad FILING_DATE")
			}
			if filing.Period, err = time.Parse(dateLayout, string(v[4])); err != nil {
				return tsv.BadLine(submissionTable, line, "bad PERIODOFREPORT")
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
	columns := []string{"ACCESSION_NUMBER", "CUSIP", "VALUE", "SSHPRNAMT", "SSHPRNAMTTYPE", "PUTCALL"}
	return f.read(infoTable, columns, func(line int, v [][]byte) error {
		if string(bytes.TrimSpace(v[4])) != "SH" || len(bytes.TrimSpace(v[5])) != 0 {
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
		value, err := strconv.ParseInt(string(v[2]), 10, 64)
		if err != nil {
			return tsv.BadLine(infoTable, line, "bad VALUE")
		}
		shares, err := strconv.ParseInt(string(v[3]), 10, 64)
		if err != nil {
			return tsv.BadLine(infoTable, line, "bad SSHPRNAMT")
		}
		return fn(Row{
			CUSIP:  strings.ToUpper(trimmed(v[1])),
			Value:  value,
			Shares: shares,
		})
	})
}

// read streams one of the tables; see tsv.Read.
func (f *File) read(table string, columns []string, fn func(line int, values [][]byte) error) error {
	return tsv.Read(f.tables[table], columns, nil, fn)
}

func trimmed(b []byte) string { return string(bytes.TrimSpace(b)) }
