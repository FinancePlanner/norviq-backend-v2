package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/store/ownershipdb"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CountFact is one reported number of shares outstanding, on the day it was
// counted, with the company's name and where a person can read it.
type CountFact struct {
	Shares          int64
	AsOf            time.Time
	Name, SourceURL string
}

// PickCount chooses the count nearest to the end of a period, as reported.
// splitInQuarter is SplitFactor's result for the period's quarter. splitAfter
// divides shares into the period's share units. With no split seen in the
// quarter it is not 1 when the count is dated after the period and jumped by a
// split ratio. With one, it is 1/splitInQuarter when the count is from before
// that split. ok is false when there is no count, or when a count from inside
// the quarter has nothing to show which side of the split it is on; shares and
// asOf then still name it. Of two facts for one day the first is used.
func PickCount(facts []CountFact, period time.Time, splitInQuarter float64) (shares int64, asOf time.Time, splitAfter float64, ok bool) {
	var nearest, before *CountFact // before is the newest on or before period
	for i := range facts {
		f := &facts[i]
		if f.Shares <= 0 {
			continue
		}
		if !f.AsOf.After(period) && (before == nil || f.AsOf.After(before.AsOf)) {
			before = f
		}
		if nearest == nil {
			nearest = f
			continue
		}
		d, best := f.AsOf.Sub(period).Abs(), nearest.AsOf.Sub(period).Abs()
		if d < best || (d == best && f.AsOf.Before(nearest.AsOf)) {
			nearest = f
		}
	}
	if nearest == nil {
		return 0, time.Time{}, 1, false
	}
	splitAfter = 1
	quarterStart := time.Date(period.Year(), (period.Month()-1)/3*3+1, 1, 0, 0, 0, 0, period.Location())
	switch {
	case splitInQuarter == 1:
		if nearest.AsOf.After(period) && before != nil {
			splitAfter = laterSplit(before.Shares, nearest.Shares)
		}
	case nearest.AsOf.After(period): // counted after the split
	case nearest.AsOf.Before(quarterStart):
		splitAfter = 1 / splitInQuarter
	default:
		done, known := splitDone(facts, nearest, splitInQuarter)
		if !known {
			return nearest.Shares, nearest.AsOf, 0, false
		}
		if !done {
			splitAfter = 1 / splitInQuarter
		}
	}
	return nearest.Shares, nearest.AsOf, splitAfter, true
}

// splitDone reports whether count already has a split of k in it, judged by the
// earliest count after it, or else the newest one before it. known is false
// when there is neither.
func splitDone(facts []CountFact, count *CountFact, k float64) (done, known bool) {
	var later, older *CountFact
	for i := range facts {
		f := &facts[i]
		switch {
		case f.Shares <= 0:
		case f.AsOf.After(count.AsOf) && (later == nil || f.AsOf.Before(later.AsOf)):
			later = f
		case f.AsOf.Before(count.AsOf) && (older == nil || f.AsOf.After(older.AsOf)):
			older = f
		}
	}
	// jumped reports whether the split lies between two counts.
	jumped := func(from, to *CountFact) bool {
		r := float64(to.Shares) / float64(from.Shares)
		return math.Abs(math.Log(r/k)) < math.Abs(math.Log(r))
	}
	switch {
	case later != nil:
		return !jumped(count, later), true
	case older != nil:
		return jumped(older, count), true
	}
	return false, false
}

// laterSplit is the split ratio that turns before into after, or 1. Unlike
// SplitFactor, which also sees what holders did, it has only the two counts, so
// it leaves out 3:2 and 2:3: a company can issue or buy back that much.
func laterSplit(before, after int64) float64 {
	moved := float64(after) / float64(before)
	for _, ratio := range splitRatios {
		if ratio == 1.5 {
			continue
		}
		for _, k := range [...]float64{ratio, 1 / ratio} {
			if math.Abs(moved-k) <= splitTolerance*k {
				return k
			}
		}
	}
	return 1
}

const (
	framesURL      = "https://data.sec.gov/api/xbrl/frames/dei/EntityCommonStockSharesOutstanding/shares"
	submissionsURL = "https://data.sec.gov/submissions"
	archivesURL    = "https://www.sec.gov/Archives/edgar/data"
	// The pages a person can open, whatever the addresses read from.
	companyPage  = "https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany&CIK=%010d&type=10-Q"
	documentPage = archivesURL + "/%d/%s/%s"
	// A count read this recently is not read again.
	countFresh = 7 * 24 * time.Hour
	// A count from more months than this before the period is not used. A company
	// that stopped reporting keeps its last count for good, and no longer has
	// that many shares. One that reports once a year stays within it.
	maxCountMonths = 15
	// With this many filings tried and more than half failed, the SEC or the
	// reading of it is broken.
	minFilingsToJudge = 20
)

// ShareCountsSettings configures ShareCounts. Zero values take the live
// addresses.
type ShareCountsSettings struct {
	SEC                                    *edgar.Client
	FramesURL, SubmissionsURL, ArchivesURL string
	Now                                    func() time.Time
	Log                                    *slog.Logger
}

// ShareCounts keeps each company's shares outstanding, all classes together.
type ShareCounts struct {
	q *ownershipdb.Queries
	s ShareCountsSettings
}

// NewShareCounts builds a ShareCounts on db.
func NewShareCounts(db *pgxpool.Pool, s ShareCountsSettings) *ShareCounts {
	if s.SEC == nil {
		s.SEC = edgar.New(edgar.Settings{})
	}
	if s.FramesURL == "" {
		s.FramesURL = framesURL
	}
	if s.SubmissionsURL == "" {
		s.SubmissionsURL = submissionsURL
	}
	if s.ArchivesURL == "" {
		s.ArchivesURL = archivesURL
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	return &ShareCounts{q: ownershipdb.New(db), s: s}
}

// Unread counts the companies whose filings could not be read. Failed ones may
// be readable later. Malformed ones are stored without a count.
type Unread struct{ Failed, Malformed int }

// Refresh stores the shares outstanding of each company at the end of period.
// splits holds the split factor seen inside the period's quarter; a missing
// company had none. Each company is saved as it is read, and one read for this
// period and split in the last week is left alone, so a stopped run continues
// where it was. A company that fails is logged and skipped, but too many unread
// filings are an error. One without a report is not unread.
func (s *ShareCounts) Refresh(ctx context.Context, ciks []int64, period time.Time, splits map[int64]float64) (unread Unread, err error) {
	rows, err := s.q.Companies(ctx, ciks)
	if err != nil {
		return unread, fmt.Errorf("read companies: %w", err)
	}
	splitOf := func(cik int64) float64 {
		if k, ok := splits[cik]; ok {
			return k
		}
		return 1
	}
	stored := make(map[int64]ownershipdb.OwnCompany, len(rows))
	done := make(map[int64]bool, len(ciks))
	for i := range rows {
		stored[rows[i].Cik] = rows[i]
		done[rows[i].Cik] = sameDay(rows[i].Period, period) && rows[i].SplitInQuarter == splitOf(rows[i].Cik) &&
			s.s.Now().Sub(rows[i].CheckedAt) < countFresh
	}
	var pending []int64
	for _, cik := range ciks {
		if cik > 0 && !done[cik] {
			pending = append(pending, cik)
			done[cik] = true
		}
	}
	if len(pending) == 0 {
		return unread, nil
	}

	// The period's quarter first: it wins when both report the same day.
	bulk := map[int64][]CountFact{}
	year, quarter := period.Year(), (int(period.Month())+2)/3
	for range 2 {
		if err := s.frame(ctx, year, quarter, bulk); err != nil {
			return unread, fmt.Errorf("SEC share counts for %dQ%d: %w", year, quarter, err)
		}
		if quarter--; quarter == 0 {
			year, quarter = year-1, 4
		}
	}

	tried := 0
	var withoutCount []ownershipdb.UpsertCompanyParams // the malformed ones
	for _, cik := range pending {
		if err := ctx.Err(); err != nil {
			return unread, err
		}
		facts, name := bulk[cik], ""
		if len(facts) == 0 {
			tried++
			if facts, name, err = s.filing(ctx, cik); err != nil {
				if ctx.Err() != nil {
					return unread, ctx.Err()
				}
				if broken := (*xml.SyntaxError)(nil); errors.As(err, &broken) {
					unread.Malformed++
					s.s.Log.WarnContext(ctx, "ownership: no share count, the report is malformed", "cik", cik, "error", err)
					row, _ := s.row(cik, name, nil, stored[cik], period, splitOf(cik))
					withoutCount = append(withoutCount, row)
					continue
				}
				unread.Failed++
				s.s.Log.WarnContext(ctx, "ownership: no share count", "cik", cik, "error", err)
				continue
			}
		}
		row, undecided := s.row(cik, name, facts, stored[cik], period, splitOf(cik))
		if undecided {
			s.s.Log.WarnContext(ctx, "ownership: share count on an unknown side of a split", "cik", cik)
		}
		if err := s.q.UpsertCompany(ctx, row); err != nil {
			return unread, fmt.Errorf("store company %d: %w", cik, err)
		}
	}
	if n := unread.Failed + unread.Malformed; tried >= minFilingsToJudge && n*2 > tried {
		return unread, fmt.Errorf("%d of %d filings could not be read, %d of them malformed", n, tried, unread.Malformed)
	}
	// Only now, so that the next run reads them again after such an error.
	for i := range withoutCount {
		if err := s.q.UpsertCompany(ctx, withoutCount[i]); err != nil {
			return unread, fmt.Errorf("store company %d: %w", withoutCount[i].Cik, err)
		}
	}
	return unread, nil
}

// row is what to store for a company, from the facts just read and the row
// stored before. undecided says there was a count whose units are unknown.
func (s *ShareCounts) row(cik int64, name string, facts []CountFact, old ownershipdb.OwnCompany,
	period time.Time, split float64,
) (out ownershipdb.UpsertCompanyParams, undecided bool) {
	if old.SharesOutstanding != nil && old.SharesAsOf != nil {
		// Last, so that a fresh fact for the same day wins.
		facts = append(slices.Clip(facts), CountFact{
			Shares: *old.SharesOutstanding, AsOf: *old.SharesAsOf,
			Name: deref(old.Name), SourceURL: deref(old.SourceUrl),
		})
	}
	out = ownershipdb.UpsertCompanyParams{
		Cik: cik, Name: ref(name), Period: &period, SplitAfter: 1, SplitInQuarter: split, CheckedAt: s.s.Now(),
	}
	shares, asOf, splitAfter, ok := PickCount(facts, period, split)
	if asOf.IsZero() {
		return out, false
	}
	// An earlier run for this period may have seen an older count that this one
	// lacks.
	seen := sameDay(old.SharesAsOf, asOf) && sameDay(old.Period, period) && old.SplitInQuarter == split
	if seen && (!ok || split == 1 && asOf.After(period)) {
		splitAfter, ok = old.SplitAfter, true
	}
	from := facts[slices.IndexFunc(facts, func(f CountFact) bool { return f.Shares > 0 && f.AsOf.Equal(asOf) })]
	out.Name = ref(from.Name)
	if !ok {
		return out, true
	}
	out.SourceUrl = ref(from.SourceURL)
	out.SharesOutstanding, out.SharesAsOf, out.SplitAfter = &shares, &asOf, splitAfter
	return out, false
}

// countTooOld reports whether a count is from before the month end maxCountMonths
// before period, itself a month end.
func countTooOld(asOf, period time.Time) bool {
	return asOf.Before(time.Date(period.Year(), period.Month()-maxCountMonths+1, 0, 0, 0, 0, 0, period.Location()))
}

// sameDay reports whether the stored date is d's day.
func sameDay(stored *time.Time, d time.Time) bool {
	return stored != nil && stored.Format(time.DateOnly) == d.Format(time.DateOnly)
}

// frame adds one quarter of the SEC's bulk counts to facts. A quarter the SEC
// has not published yet has none.
func (s *ShareCounts) frame(ctx context.Context, year, quarter int, facts map[int64][]CountFact) error {
	body, err := s.s.SEC.Get(ctx, fmt.Sprintf("%s/CY%dQ%dI.json", s.s.FramesURL, year, quarter))
	if notFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var answer struct {
		Data []struct {
			Cik        int64       `json:"cik"`
			EntityName string      `json:"entityName"`
			End        string      `json:"end"`
			Val        json.Number `json:"val"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	for _, d := range answer.Data {
		end, err := time.Parse(time.DateOnly, d.End)
		shares, ok := shareCount(d.Val.String())
		if err != nil || !ok {
			continue
		}
		facts[d.Cik] = append(facts[d.Cik], CountFact{
			Shares: shares, AsOf: end, Name: d.EntityName, SourceURL: fmt.Sprintf(companyPage, d.Cik),
		})
	}
	return nil
}

// notFound reports whether EDGAR has no such file.
func notFound(err error) bool {
	var status *edgar.StatusError
	return errors.As(err, &status) && status.Code == http.StatusNotFound
}

// shareCount reads a reported number of shares, rounding the fraction that
// partnership units have. ok is false for anything that cannot be a count.
func shareCount(text string) (int64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || !(value >= 1 && value <= 1e15) {
		return 0, false
	}
	return int64(math.Round(value)), true
}

// filing reads the count from a company's newest periodic report. A company
// with no submissions or no such report, or a report that is missing or lacks
// the count, has no facts. A malformed report is an xml.SyntaxError; some are
// broken at the SEC and stay so.
func (s *ShareCounts) filing(ctx context.Context, cik int64) (facts []CountFact, name string, err error) {
	body, err := s.s.SEC.Get(ctx, fmt.Sprintf("%s/CIK%010d.json", s.s.SubmissionsURL, cik))
	if notFound(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var sub struct {
		Name    string `json:"name"`
		Filings struct {
			Recent struct {
				Form      []string `json:"form"`
				Accession []string `json:"accessionNumber"`
				Document  []string `json:"primaryDocument"`
			} `json:"recent"`
		} `json:"filings"`
	}
	if err := json.Unmarshal(body, &sub); err != nil {
		return nil, "", err
	}
	r := sub.Filings.Recent
	i := slices.IndexFunc(r.Form, func(form string) bool {
		return form == "10-Q" || form == "10-K" || form == "20-F" || form == "40-F"
	})
	if i < 0 || i >= len(r.Accession) || i >= len(r.Document) {
		return nil, sub.Name, nil
	}
	stem, ok := strings.CutSuffix(r.Document[i], ".htm")
	if !ok {
		return nil, sub.Name, nil
	}
	folder := strings.ReplaceAll(r.Accession[i], "-", "")
	// The data of an inline XBRL document, with exact numbers.
	instance, err := s.s.SEC.Get(ctx, fmt.Sprintf("%s/%d/%s/%s_htm.xml", s.s.ArchivesURL, cik, folder, stem))
	if notFound(err) {
		return nil, sub.Name, nil
	}
	if err != nil {
		return nil, "", err
	}
	count, ok, err := filingCount(instance, cik)
	if err != nil || !ok { // what came before an error is not used: classes may be missing
		return nil, sub.Name, err
	}
	count.Name, count.SourceURL = sub.Name, fmt.Sprintf(documentPage, cik, folder, r.Document[i])
	return []CountFact{count}, sub.Name, nil
}

type xbrlContext struct {
	ID     string `xml:"id,attr"`
	Entity struct {
		Identifier string `xml:"identifier"`
		// Segment says which part of the company a figure is for.
		Segment *struct {
			Members []struct {
				Dimension string `xml:"dimension,attr"`
				Value     string `xml:",chardata"`
			} `xml:"explicitMember"`
			Typed []struct{} `xml:"typedMember"`
		} `xml:"segment"`
	} `xml:"entity"`
	Instant  string    `xml:"period>instant"`
	Scenario *struct{} `xml:"scenario"`
}

type xbrlFact struct {
	Context string `xml:"contextRef,attr"`
	Value   string `xml:",chardata"`
}

// filingCount reads a filing's shares outstanding: the figure without a share
// class if there is one, else the classes added up, each at the newest date.
// Figures for another company or along another axis are left out.
func filingCount(instance []byte, cik int64) (CountFact, bool, error) {
	contexts := map[string]xbrlContext{}
	var facts []xbrlFact
	dec := xml.NewDecoder(bytes.NewReader(instance))
	dec.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "us-ascii") || strings.EqualFold(charset, "ascii") {
			return r, nil
		}
		return nil, fmt.Errorf("unsupported charset %q", charset)
	}
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return CountFact{}, false, err
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		switch {
		case start.Name.Local == "context":
			var c xbrlContext
			if err := dec.DecodeElement(&c, &start); err != nil {
				return CountFact{}, false, err
			}
			contexts[c.ID] = c
		case start.Name.Local == "EntityCommonStockSharesOutstanding" &&
			strings.HasPrefix(start.Name.Space, "http://xbrl.sec.gov/dei/"):
			var f xbrlFact
			if err := dec.DecodeElement(&f, &start); err != nil {
				return CountFact{}, false, err
			}
			facts = append(facts, f)
		}
	}

	// Contexts may follow the facts that name them.
	var whole CountFact
	classes := map[string]CountFact{}
	for _, f := range facts {
		c, known := contexts[f.Context]
		shares, ok := shareCount(f.Value)
		if !known || !ok || c.Scenario != nil {
			continue // a nil or empty fact does not parse
		}
		if id, err := strconv.ParseInt(strings.TrimSpace(c.Entity.Identifier), 10, 64); err != nil || id != cik {
			continue
		}
		instant, err := time.Parse(time.DateOnly, strings.TrimSpace(c.Instant))
		if err != nil {
			continue
		}
		count := CountFact{Shares: shares, AsOf: instant}
		switch segment := c.Entity.Segment; {
		case segment == nil:
			if instant.After(whole.AsOf) {
				whole = count
			}
		case len(segment.Members) == 1 && len(segment.Typed) == 0 &&
			strings.HasSuffix(":"+segment.Members[0].Dimension, ":StatementClassOfStockAxis"):
			class := strings.TrimSpace(segment.Members[0].Value)
			if instant.After(classes[class].AsOf) {
				classes[class] = count
			}
		}
	}
	if whole.Shares > 0 {
		return whole, true, nil
	}
	var sum CountFact
	for _, c := range classes {
		if c.AsOf.After(sum.AsOf) {
			sum = CountFact{AsOf: c.AsOf}
		}
		if c.AsOf.Equal(sum.AsOf) {
			sum.Shares += c.Shares
		}
	}
	return sum, sum.Shares > 0, nil
}
