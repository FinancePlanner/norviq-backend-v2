package insiders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"norviq-api/internal/platform/edgar"
)

const (
	// maxIndex is the most read of a list of days or of a day's filings. A day
	// is about 1 MB.
	maxIndex = 16 << 20
	// youngDays is how long a new quarter may be without a single index. Later
	// than that something is wrong.
	youngDays = 7
)

// ErrNotReady is returned for a list the SEC does not have yet. It answers 403
// then, as it does to a client it blocks, so it never means "no filings".
var ErrNotReady = errors.New("not published by the SEC yet")

var (
	dayPattern  = regexp.MustCompile(`^form\.(\d{8})\.idx$`)
	pathPattern = regexp.MustCompile(`^edgar/data/\d+/(\d{10}-\d{2}-\d{6})\.txt$`)
)

// Daily reads insider filings from EDGAR's archive day by day, for the time
// after the newest quarterly file.
type Daily struct {
	sec     *edgar.Client
	baseURL string
}

// NewDaily reads the archive at baseURL, which is https://www.sec.gov/Archives.
func NewDaily(sec *edgar.Client, baseURL string) *Daily {
	return &Daily{sec: sec, baseURL: baseURL}
}

// Ref says where a filing is.
type Ref struct {
	Accession string
	// Path is relative to the archive. It can hold the number of a person, so
	// it does not belong in a log.
	Path string
}

// String is the accession number, so that printing a Ref does not show an
// owner's number. Printing cannot use it for a Ref in an unexported field.
func (r Ref) String() string { return r.Accession }

// GoString does the same for %#v.
func (r Ref) GoString() string { return strconv.Quote(r.Accession) }

// MarshalText does it for JSON and the logs, also inside a list or a struct.
func (r Ref) MarshalText() ([]byte, error) { return []byte(r.Accession), nil }

// RefFor is the Ref of a filing about an issuer. The SEC keeps a filing under
// the issuer and under every owner alike.
func RefFor(issuerCIK int64, accession string) Ref {
	return Ref{Accession: accession, Path: fmt.Sprintf("edgar/data/%d/%s.txt", issuerCIK, accession)}
}

// Days lists the days after `after` up to and including `until` that have an
// index of filings, oldest first. A missing day can be a holiday or one whose
// index is late: the SEC may publish it after that of the next day.
//
// Without the list of a quarter the answer is ErrNotReady, and a list without
// any day is an error. A new quarter has neither before its first day is out,
// so in its first 7 days, going by until, both are passed over; a missing list
// only when the range begins in an earlier quarter, whose list was there.
func (d *Daily) Days(ctx context.Context, after, until time.Time) ([]time.Time, error) {
	after, until = dateOf(after), dateOf(until)
	first := after.AddDate(0, 0, 1)
	start := time.Date(first.Year(), time.Month(3*quarter(first)-2), 1, 0, 0, 0, 0, time.UTC)
	if first.After(until) {
		return nil, nil
	}
	var days []time.Time
	for q := start; !q.After(until); q = q.AddDate(0, 3, 0) {
		young := until.Before(q.AddDate(0, 0, youngDays))
		listed, err := d.quarterDays(ctx, q)
		if errors.Is(err, ErrNotReady) && young && !q.Equal(start) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(listed) == 0 && !young {
			return nil, fmt.Errorf("%s: no day in the list", d.folder(q))
		}
		for _, day := range listed {
			if day.After(after) && !day.After(until) {
				days = append(days, day)
			}
		}
	}
	slices.SortFunc(days, time.Time.Compare)
	return days, nil
}

// quarterDays lists the days in the folder of the quarter that q is in.
func (d *Daily) quarterDays(ctx context.Context, q time.Time) ([]time.Time, error) {
	url := d.folder(q) + "index.json"
	b, err := d.index(ctx, url)
	if err != nil {
		return nil, err
	}
	var folder struct {
		Directory struct {
			Item []struct {
				Name string `json:"name"`
			} `json:"item"`
		} `json:"directory"`
	}
	if err := json.Unmarshal(b, &folder); err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if folder.Directory.Item == nil {
		return nil, fmt.Errorf("%s: no list of files", url)
	}
	var days []time.Time
	for _, item := range folder.Directory.Item {
		name := dayPattern.FindStringSubmatch(item.Name)
		if name == nil {
			continue
		}
		if day, err := time.Parse("20060102", name[1]); err == nil {
			days = append(days, day)
		}
	}
	return days, nil
}

// Accessions lists the Forms 4 and 5 of a day and their amendments, each one
// once: the index has a line for every filer of a filing.
func (d *Daily) Accessions(ctx context.Context, day time.Time) ([]Ref, error) {
	url := d.folder(day) + "form." + day.Format("20060102") + ".idx"
	b, err := d.index(ctx, url)
	if err != nil {
		return nil, err
	}
	var refs []Ref
	seen := map[string]bool{}
	inTable := false
	line := 0
	for row := range bytes.Lines(b) {
		line++
		if !inTable {
			inTable = bytes.HasPrefix(row, []byte("-----"))
			continue
		}
		// The form comes first and the path last. Names in between hold spaces.
		fields := bytes.Fields(row)
		if len(fields) == 0 || !isForm4or5(string(fields[0])) {
			continue
		}
		path := pathPattern.FindSubmatch(fields[len(fields)-1])
		if path == nil {
			return nil, fmt.Errorf("%s line %d: bad path", url, line)
		}
		if accession := string(path[1]); !seen[accession] {
			seen[accession] = true
			refs = append(refs, Ref{Accession: accession, Path: string(path[0])})
		}
	}
	if !inTable {
		return nil, fmt.Errorf("%s: no list of filings", url)
	}
	return refs, nil
}

// index returns the file at url, or ErrNotReady when it is not there.
func (d *Daily) index(ctx context.Context, url string) ([]byte, error) {
	b, err := d.read(ctx, url, maxIndex)
	var status *edgar.StatusError
	if errors.As(err, &status) && status.Code == http.StatusForbidden {
		return nil, fmt.Errorf("%w: %w", ErrNotReady, err)
	}
	if err == nil && len(b) == maxIndex {
		return nil, fmt.Errorf("%s: too large", url)
	}
	return b, err
}

// read returns the first limit bytes of the file at url.
func (d *Daily) read(ctx context.Context, url string, limit int64) ([]byte, error) {
	var b []byte
	err := d.sec.Read(ctx, url, func(r io.Reader) (err error) {
		b, err = io.ReadAll(io.LimitReader(r, limit))
		return err
	})
	return b, err
}

// folder is the address of the day indexes of the quarter that day is in.
func (d *Daily) folder(day time.Time) string {
	return fmt.Sprintf("%s/edgar/daily-index/%d/QTR%d/", d.baseURL, day.Year(), quarter(day))
}

func quarter(day time.Time) int { return (int(day.Month()) + 2) / 3 }

// dateOf is the date t shows, at midnight UTC.
func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func isForm4or5(form string) bool {
	return form == "4" || form == "4/A" || form == "5" || form == "5/A"
}
