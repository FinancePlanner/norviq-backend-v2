package ownership

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/platform/edgar/thirteenf"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/store/ownershipdb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// ruleVersion must go up when a code change would give other numbers for the
	// same files: an import with an older one is then not taken as done.
	ruleVersion = 6

	lockName = "ownership_import"
	pageURL  = "https://www.sec.gov/data-research/sec-markets-data/form-13f-data-sets"

	minQuarters = 2
	maxQuarters = 8
)

// ImportConfig is the environment of the ownership-import and insiders-import
// commands. The second needs only the User-Agent.
type ImportConfig struct {
	SECUserAgent string `env:"SEC_EDGAR_USER_AGENT"`
	OpenFIGIKey  string `env:"OPENFIGI_API_KEY"` // optional; matching is far slower without
}

// ImportOptions says what to import.
type ImportOptions struct {
	// Quarters is how many report periods to load, 2 to 8.
	Quarters int
	// Dir holds the downloaded files, about 110 MB for each quarter.
	Dir string
	// Force imports even when nothing is new.
	Force bool
}

// Validate reports what is wrong with the options.
func (o ImportOptions) Validate() error {
	if o.Quarters < minQuarters || o.Quarters > maxQuarters {
		return fmt.Errorf("quarters must be %d to %d, not %d", minQuarters, maxQuarters, o.Quarters)
	}
	if o.Dir == "" {
		return errors.New("a directory for the downloads is required")
	}
	return nil
}

// Report is what an import did.
type Report struct {
	Skipped bool // nothing new, or another run is busy
	// Complete is false when some codes or companies could not be read. The next
	// run then tries again.
	Complete bool
	Periods  []time.Time // oldest first
	Stocks   int
	Holders  int
	// PeakBytes is the most memory the process took from the system.
	PeakBytes uint64
}

// ImporterSettings configures an Importer. Zero values take the live services.
type ImporterSettings struct {
	SEC         *edgar.Client
	PageURL     string // lists the 13F files
	Securities  *Securities
	ShareCounts *ShareCounts
	Now         func() time.Time
	Log         *slog.Logger
}

// Importer fills the own_ tables from the SEC's quarterly 13F files. Security
// codes never appear in its errors or log lines.
type Importer struct {
	db *pgxpool.Pool
	s  ImporterSettings
}

// NewImporter builds an Importer on db.
func NewImporter(db *pgxpool.Pool, s ImporterSettings) *Importer {
	if s.SEC == nil {
		s.SEC = edgar.New(edgar.Settings{})
	}
	if s.PageURL == "" {
		s.PageURL = pageURL
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Securities == nil {
		s.Securities = NewSecurities(db, SecuritiesSettings{SEC: s.SEC, Now: s.Now, Log: s.Log})
	}
	if s.ShareCounts == nil {
		s.ShareCounts = NewShareCounts(db, ShareCountsSettings{SEC: s.SEC, Now: s.Now, Log: s.Log})
	}
	return &Importer{db: db, s: s}
}

// Run rebuilds the summaries from the newest files, unless the last import
// already did in full. Until its final transaction it changes nothing that is shown.
// Only one run works at a time; another one is skipped, but a lock that cannot
// be checked is an error.
func (im *Importer) Run(ctx context.Context, opts ImportOptions) (Report, error) {
	if err := opts.Validate(); err != nil {
		return Report{}, err
	}
	session := joblock.NewSession(im.db)
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		session.Close(closing)
	}()
	var report Report
	var runErr error
	ran, err := joblock.RunExclusive(ctx, session, im.s.Log, lockName, func(ctx context.Context) {
		report, runErr = im.run(ctx, opts)
	})
	if err != nil {
		return Report{}, err
	}
	if ran {
		return report, runErr
	}
	im.s.Log.InfoContext(ctx, "ownership: import skipped, another run holds the lock")
	return Report{Skipped: true}, nil
}

func (im *Importer) run(ctx context.Context, opts ImportOptions) (report Report, err error) {
	started, log := time.Now(), im.s.Log
	page, err := im.s.SEC.Get(ctx, im.s.PageURL)
	if err != nil {
		return Report{}, fmt.Errorf("list of 13F files: %w", err)
	}
	links, err := thirteenf.Links(page)
	if err != nil {
		return Report{}, err
	}
	links, periods, err := chooseFiles(links, opts.Quarters)
	if err != nil {
		return Report{}, err
	}
	if !opts.Force {
		done, err := im.done(ctx, links)
		if err != nil {
			return Report{}, err
		}
		if done {
			log.InfoContext(ctx, "ownership: import skipped, no new file", "newest", links[0].Name)
			return Report{Skipped: true}, nil
		}
	}

	files, err := im.open(ctx, links, opts.Dir)
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	if err != nil {
		return Report{}, err
	}
	// A file that opens and then cannot be read would fail every later run too.
	defer func() {
		var broken *readError
		if errors.As(err, &broken) {
			name := links[broken.file].Name
			log.WarnContext(ctx, "ownership: a 13F file cannot be read, deleting it", "file", name)
			err = errors.Join(fmt.Errorf("%s: %w", name, err), os.Remove(filepath.Join(opts.Dir, name)))
		}
	}()
	log.InfoContext(ctx, "ownership: reading filings", "files", len(files))
	d, err := readFilings(ctx, files, periods)
	if err != nil {
		return Report{}, err
	}
	if err := d.count(ctx); err != nil {
		return Report{}, err
	}
	codes := d.widelyHeld()
	log.InfoContext(ctx, "ownership: matching securities", "count", len(codes))
	found, refused, err := im.s.Securities.Resolve(ctx, codes)
	if err != nil {
		return Report{}, err
	}
	stocks, of := d.stocksOf(found)
	joined := d.joinRetired(found, of)
	ratios, err := d.joinSuccessors(ctx, found, of)
	if err != nil {
		return Report{}, err
	}
	log.InfoContext(ctx, "ownership: comparing quarters", "stocks", len(stocks), "joined_codes", joined, "joined_successors", len(ratios))
	h, err := d.history(ctx, stocks, of, ratios, log)
	if err != nil {
		return Report{}, err
	}

	ciks, splits := companies(stocks, h)
	log.InfoContext(ctx, "ownership: reading share counts", "companies", len(ciks))
	unread, err := im.s.ShareCounts.Refresh(ctx, ciks, periods[0], splits)
	if err != nil {
		return Report{}, err
	}
	counts, err := im.shareCounts(ctx, ciks, periods[0], splits)
	if err != nil {
		return Report{}, err
	}
	without := len(ciks) - len(counts)
	unusable := dropImpossible(counts, stocks, h)
	complete := refused+unread.Failed == 0 // a malformed report stays so
	if err := im.write(ctx, d, stocks, h, counts, links[0].Name, periods, complete); err != nil {
		return Report{}, err
	}

	report = Report{Complete: complete, Holders: len(h.holders), Periods: slices.Clone(periods)}
	slices.Reverse(report.Periods)
	unlisted := 0 // common stocks without a company
	for s, covered := range h.covered {
		if covered {
			report.Stocks++
			if stocks[s].kind == KindCommon && stocks[s].cik == 0 {
				unlisted++
			}
		}
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	report.PeakBytes = mem.Sys
	log.InfoContext(ctx, "ownership: import finished",
		"from", report.Periods[0].Format(time.DateOnly), "to", periods[0].Format(time.DateOnly), "periods", len(periods),
		"stocks", report.Stocks, "holders", report.Holders,
		"complete", report.Complete, "refused_codes", refused, "failed_companies", unread.Failed, "malformed_reports", unread.Malformed,
		"companies_without_count", without, "unusable_counts", unusable,
		"doubtful_positions", h.doubtful, "confirmed_positions", h.confirmed, "stocks_without_company", unlisted,
		"peak_mb", report.PeakBytes>>20, "took", time.Since(started).Round(time.Second))
	return report, nil
}

// chooseFiles picks the newest files, one for each of n quarters in a row. A
// gap is an error, as a change is always against the quarter before.
func chooseFiles(links []thirteenf.Link, n int) (files []thirteenf.Link, periods []time.Time, err error) {
	for _, link := range links {
		period := thirteenf.Period(link)
		if last := len(periods) - 1; last >= 0 {
			if period.Equal(periods[last]) {
				continue
			}
			// Day 0 is the last day of the month before.
			before := time.Date(periods[last].Year(), periods[last].Month()-2, 0, 0, 0, 0, 0, time.UTC)
			if !period.Equal(before) {
				return nil, nil, fmt.Errorf("the SEC's page has no 13F file for %s", before.Format(time.DateOnly))
			}
		}
		files, periods = append(files, link), append(periods, period)
		if len(files) == n {
			return files, periods, nil
		}
	}
	return nil, nil, fmt.Errorf("the SEC's page has 13F files for %d quarters, want %d", len(files), n)
}

// done reports whether the last import, whose rows are the ones stored, was
// complete and had the same newest file, rules and number of periods.
func (im *Importer) done(ctx context.Context, links []thirteenf.Link) (bool, error) {
	last, err := ownershipdb.New(im.db).LastImport(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the last import: %w", err)
	}
	return last.Complete && last.NewestFile == links[0].Name && last.RuleVersion == ruleVersion && len(last.Periods) == len(links), nil
}

// open opens the files, downloading those that are not in dir. One that does
// not open is downloaded again, once. The files opened so far are returned with
// an error too.
func (im *Importer) open(ctx context.Context, links []thirteenf.Link, dir string) ([]*thirteenf.File, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	var files []*thirteenf.File
	for _, link := range links {
		f, err := im.openOne(ctx, link, filepath.Join(dir, link.Name))
		if err != nil {
			return files, fmt.Errorf("%s: %w", link.Name, err)
		}
		files = append(files, f)
	}
	return files, nil
}

func (im *Importer) openOne(ctx context.Context, link thirteenf.Link, path string) (*thirteenf.File, error) {
	for again := false; ; again = true {
		// Download renames only finished files, so one that is there is whole.
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			im.s.Log.InfoContext(ctx, "ownership: downloading", "file", link.Name)
			if err := im.s.SEC.Download(ctx, link.URL, path); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		f, err := thirteenf.Open(path)
		if err == nil || again {
			return f, err
		}
		im.s.Log.WarnContext(ctx, "ownership: a 13F file does not open, downloading it again", "file", link.Name, "error", err)
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
}

// companies lists the companies of the covered common stocks, most held first,
// and the split each one's most held stock had in the newest quarter.
func companies(stocks []stock, h *history) (ciks []int64, splits map[int64]float64) {
	var order []int
	for s := range stocks {
		if h.covered[s] && stocks[s].kind == KindCommon && stocks[s].cik != 0 {
			order = append(order, s)
		}
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(h.filers[b], h.filers[a]), strings.Compare(stocks[a].symbol, stocks[b].symbol))
	})
	splits = map[int64]float64{}
	for _, s := range order {
		cik := stocks[s].cik
		if _, seen := splits[cik]; !seen {
			ciks = append(ciks, cik)
			splits[cik] = h.split[s]
		}
	}
	return ciks, splits
}

// maxHeldPercent is how much of a company institutions can seem to hold. Lent
// shares are counted twice, so 100% is no limit.
const maxHeldPercent = 150

// dropImpossible removes the share counts of companies of which institutions
// hold more in the newest period, all common stocks together, and counts them.
func dropImpossible(counts map[int64]outstanding, stocks []stock, h *history) int {
	held := map[int64]int64{}
	for i := range h.quarters {
		if q := &h.quarters[i]; q.period == 0 && stocks[q.stock].kind == KindCommon {
			held[stocks[q.stock].cik] += q.shares
		}
	}
	before := len(counts)
	for cik, count := range counts {
		if float64(held[cik])*100 > maxHeldPercent*float64(count.shares) {
			delete(counts, cik)
		}
	}
	return before - len(counts)
}
