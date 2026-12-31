// Package tsv reads the tab separated tables of the SEC's zipped data sets.
package tsv

import (
	"archive/zip"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
)

const maxLine = 1 << 20

// Read streams a table and calls fn with the named columns of every line: first
// columns, then optional, each in the order asked. A table without one of
// columns is an error; without one of optional, its value is always empty. The
// values are only valid during the call. Lines are split on tabs by hand:
// quotes are literal here. fn's first error stops the read and is returned as
// it is.
func Read(entry *zip.File, columns, optional []string, fn func(line int, values [][]byte) error) (err error) {
	table := path.Base(entry.Name)
	r, err := entry.Open()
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
	values := make([][]byte, len(columns)+len(optional))
	width, line := 0, 0
	for lines.Scan() {
		line++
		if len(lines.Bytes()) == 0 {
			continue
		}
		fields = split(fields[:0], lines.Bytes())
		if at == nil {
			width = len(fields)
			if at, err = positions(fields, columns, optional); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
			continue
		}
		if len(fields) != width {
			return BadLine(table, line, fmt.Sprintf("%d columns, want %d", len(fields), width))
		}
		for i, p := range at {
			if p >= 0 {
				values[i] = fields[p]
			}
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

// positions finds each column in the header line, -1 for an optional one that
// is not there.
func positions(header [][]byte, columns, optional []string) ([]int, error) {
	at := make([]int, 0, len(columns)+len(optional))
	for i, column := range slices.Concat(columns, optional) {
		p := slices.IndexFunc(header, func(name []byte) bool { return string(name) == column })
		if p < 0 && i < len(columns) {
			return nil, fmt.Errorf("no column %s", column)
		}
		at = append(at, p)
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

// BadLine is the error for a line of a table that cannot be read. what must not
// quote the line: on a shifted one any column may hold private data.
func BadLine(table string, line int, what string) error {
	return fmt.Errorf("%s line %d: %s", table, line, what)
}
