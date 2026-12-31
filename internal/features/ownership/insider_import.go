package ownership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/platform/edgar/insiders"
	"norviq-api/internal/platform/joblock"
	"norviq-api/internal/store/ownershipdb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	insiderLock     = "ownership_insiders"
	insiderPageURL  = "https://www.sec.gov/data-research/sec-markets-data/insider-transactions-data-sets"
	insiderIndexURL = "https://www.sec.gov/Archives"

	maxInsiderQuarters = 20
	// minOtherDays keeps the filings of the days that are listed again. Without
	// them those filings would be asked for once more.
	minOtherDays = 30

	// lateDays is how long before a quarter's end its file can lack filings:
	// late ones of the last days are in the next file.
	lateDays = 4
	// relistDays is how many days before the last one done are listed again,
	// because an index can come late.
	relistDays = 7
	// maxBehindDays is how old the last day done may be after a run. The SEC
	// refuses a blocked client as it does one that asks too early, so a run
	// cannot tell. This can.
	maxBehindDays = 7

	// maxRefused is how many filings in a row the SEC may refuse.
	maxRefused = 5
	// filingTries is how often a filing is read that is missing or broken.
	filingTries = 3

	storeBatch  = 1000 // filings in a transaction
	settleBatch = 100  // companies
)

// Where the owners of a stored filing are from.
const (
	fromFile   = "file"
	fromFiling = "filing"
)

// ErrBusy is returned while another run holds the lock.
var ErrBusy = errors.New("another import of insider trades is running")

// InsiderOptions says what Backfill loads.
type InsiderOptions struct {
	// Quarters is how many quarterly files to load, 1 to 20.
	Quarters int
	// Dir holds the downloaded files, about 12 MB for each quarter.
	Dir string
	// OtherDays is for how many days, at least 30, trades other than purchases
	// and sales are kept.
	OtherDays int
}

// Validate reports what is wrong with the options.
func (o InsiderOptions) Validate() error {
	if o.Quarters < 1 || o.Quarters > maxInsiderQuarters {
		return fmt.Errorf("quarters must be 1 to %d, not %d", maxInsiderQuarters, o.Quarters)
	}
	if o.Dir == "" {
		return errors.New("a directory for the downloads is required")
	}
	if o.OtherDays < minOtherDays {
		return fmt.Errorf("other days must be %d or more, not %d", minOtherDays, o.OtherDays)
	}
	return nil
}

// InsidersSettings configures Insiders. Zero values take the live services.
type InsidersSettings struct {
	SEC      *edgar.Client
	PageURL  string // lists the quarterly files
	IndexURL string // the archive of day indexes and filings
	Log      *slog.Logger
	Now      func() time.Time
}

// Insiders fills the own_insider_ tables from SEC Forms 4 and 5. Its errors and
// log lines name filings by accession number and nothing else about them.
type Insiders struct {
	db    *pgxpool.Pool
	s     InsidersSettings
	daily *insiders.Daily
}

// NewInsiders builds an Insiders on db.
func NewInsiders(db *pgxpool.Pool, s InsidersSettings) *Insiders {
	if s.SEC == nil {
		s.SEC = edgar.New(edgar.Settings{})
	}
	if s.PageURL == "" {
		s.PageURL = insiderPageURL
	}
	if s.IndexURL == "" {
		s.IndexURL = insiderIndexURL
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	return &Insiders{db: db, s: s, daily: insiders.NewDaily(s.SEC, s.IndexURL)}
}

// Backfill loads the newest quarterly files, once: when it was completed before,
// it does nothing. A run that was stopped can be repeated. It reads the files
// again, but skips what is stored, owners read from filings included.
func (in *Insiders) Backfill(ctx context.Context, opts InsiderOptions) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	return in.exclusive(ctx, func(ctx context.Context) error { return in.backfill(ctx, opts) })
}

// CatchUp reads the filings of the days since the last one done. Before a
// completed Backfill it does nothing.
func (in *Insiders) CatchUp(ctx context.Context) error {
	return in.exclusive(ctx, in.catchUp)
}

func (in *Insiders) exclusive(ctx context.Context, run func(context.Context) error) error {
	session := joblock.NewSession(in.db)
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		session.Close(closing)
	}()
	var runErr error
	ran, err := joblock.RunExclusive(ctx, session, in.s.Log, insiderLock, func(ctx context.Context) { runErr = run(ctx) })
	if err != nil {
		return err
	}
	if !ran {
		return ErrBusy
	}
	return runErr
}

// state is nil before a completed backfill.
func (in *Insiders) state(ctx context.Context) (*ownershipdb.InsiderStateRow, error) {
	state, err := ownershipdb.New(in.db).InsiderState(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the state of the insider trades: %w", err)
	}
	return &state, nil
}

// backfill writes the state last, so a run that stops before is started again.
// Owners are read before the trades are settled, because roles depend on them,
// and after the trim, which leaves fewer to read.
func (in *Insiders) backfill(ctx context.Context, opts InsiderOptions) error {
	started, log, q := time.Now(), in.s.Log, ownershipdb.New(in.db)
	state, err := in.state(ctx)
	if err != nil {
		return err
	}
	if state != nil {
		log.InfoContext(ctx, "ownership: insider files are loaded already", "from", state.LoadedFrom.Format(time.DateOnly))
		return nil
	}
	if _, err := q.LastImport(ctx); errors.Is(err, pgx.ErrNoRows) {
		return errors.New("prices are checked against the 13F tables, which are empty: run ownership-import first")
	} else if err != nil {
		return fmt.Errorf("read the last import: %w", err)
	}

	page, err := in.s.SEC.Get(ctx, in.s.PageURL)
	if err != nil {
		return fmt.Errorf("list of insider files: %w", err)
	}
	links, err := insiders.Links(page)
	if err != nil {
		return err
	}
	if links, err = newestQuarters(links, opts.Quarters); err != nil {
		return err
	}
	if err := os.MkdirAll(opts.Dir, 0o750); err != nil {
		return err
	}
	for _, link := range links {
		if err := in.load(ctx, link, opts.Dir); err != nil {
			return err
		}
	}
	from := firstDay(links[0])
	through := firstDay(links[len(links)-1]).AddDate(0, 3, -1-lateDays)

	if err := in.trim(ctx, through.AddDate(0, 0, -opts.OtherDays)); err != nil {
		return err
	}
	// Settling writes every row again. It can use the space of the trimmed ones,
	// and it needs statistics.
	if _, err := in.db.Exec(ctx, `VACUUM (ANALYZE) own_insider_filings, own_insider_trades`); err != nil {
		log.WarnContext(ctx, "ownership: vacuum failed", "error", err)
	}
	if err := in.readUncertainOwners(ctx); err != nil {
		return err
	}
	issuers, err := q.InsiderIssuers(ctx)
	if err != nil {
		return fmt.Errorf("read the companies with insider filings: %w", err)
	}
	log.InfoContext(ctx, "ownership: settling insider trades", "companies", len(issuers))
	if err := in.settleIssuers(ctx, issuers); err != nil {
		return err
	}
	if err := q.StartInsiderState(ctx, ownershipdb.StartInsiderStateParams{LoadedFrom: from, LoadedThrough: through, UpdatedAt: in.s.Now()}); err != nil {
		return fmt.Errorf("write the state of the insider trades: %w", err)
	}
	log.InfoContext(ctx, "ownership: insider files loaded",
		"from", from.Format(time.DateOnly), "through", through.Format(time.DateOnly), "took", time.Since(started).Round(time.Second))
	return nil
}

// newestQuarters picks the newest n files. links are oldest first. A gap is an
// error: trades would be missing without a sign of it.
func newestQuarters(links []insiders.Link, n int) ([]insiders.Link, error) {
	newest := firstDay(links[len(links)-1])
	links = links[max(0, len(links)-n):]
	for i, link := range links {
		if want := newest.AddDate(0, -3*(n-1-i), 0); !firstDay(link).Equal(want) {
			return nil, fmt.Errorf("the SEC's page has no insider file for %dq%d", want.Year(), (int(want.Month())+2)/3)
		}
	}
	return links, nil
}

// firstDay is the first day of a file's quarter.
func firstDay(l insiders.Link) time.Time {
	return time.Date(l.Year, time.Month(3*l.Quarter-2), 1, 0, 0, 0, 0, time.UTC)
}

// load stores a quarterly file, which it downloads unless it is in dir.
func (in *Insiders) load(ctx context.Context, link insiders.Link, dir string) error {
	name := path.Base(link.URL)
	file := filepath.Join(dir, name)
	// Download renames only finished files, so one that is there is whole.
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		in.s.Log.InfoContext(ctx, "ownership: downloading", "file", name)
		if err := in.s.SEC.Download(ctx, link.URL, file); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	filings, stored := 0, 0
	var batch []insiders.Filing
	var storeErr error
	flush := func() error {
		var n int
		n, storeErr = in.store(ctx, batch, fromFile)
		filings, stored = filings+len(batch), stored+n
		batch = batch[:0]
		return storeErr
	}
	err := insiders.ReadFile(file, func(f insiders.Filing) error {
		if batch = append(batch, f); len(batch) == storeBatch {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	switch {
	case storeErr != nil:
		return storeErr
	case err != nil:
		// It would fail every later run too.
		in.s.Log.WarnContext(ctx, "ownership: an insider file cannot be read, deleting it", "file", name)
		return errors.Join(err, os.Remove(file))
	}
	in.s.Log.InfoContext(ctx, "ownership: insider file stored", "file", name, "filings", filings, "new", stored)
	return nil
}

// storedOwner is an owner in own_insider_filings.owners.
type storedOwner struct {
	CIK        int64  `json:"cik"`
	Name       string `json:"name,omitempty"`
	Title      string `json:"title,omitempty"`
	Officer    bool   `json:"officer,omitempty"`
	Director   bool   `json:"director,omitempty"`
	TenPercent bool   `json:"tenPercent,omitempty"`
}

func ownersToJSON(owners []insiders.Owner) (json.RawMessage, error) {
	stored := make([]storedOwner, len(owners))
	for i, o := range owners {
		o.Name, o.Title = storable(o.Name), storable(o.Title)
		stored[i] = storedOwner(o)
	}
	return json.Marshal(stored)
}

func ownersFromJSON(b json.RawMessage) ([]insiders.Owner, error) {
	var stored []storedOwner
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, err
	}
	owners := make([]insiders.Owner, len(stored))
	for i, o := range stored {
		owners[i] = insiders.Owner(o)
	}
	return owners, nil
}

// storable leaves out what Postgres refuses in a text, so that one odd filing
// cannot stop an import.
func storable(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}

// store adds filings with their trades, all or none, and counts those that were
// not there. One that was stays as it is. The trades have no verdict yet.
func (in *Insiders) store(ctx context.Context, filings []insiders.Filing, from string) (added int, err error) {
	err = pgx.BeginFunc(ctx, in.db, func(tx pgx.Tx) error {
		q := ownershipdb.New(tx)
		added = 0
		var trades [][]any
		for i := range filings {
			f := &filings[i]
			owners, err := ownersToJSON(f.Owners)
			if err != nil {
				return err
			}
			n, err := q.AddInsiderFiling(ctx, ownershipdb.AddInsiderFilingParams{
				Accession: f.Accession, IssuerCik: f.IssuerCIK, Form: f.Form, FiledOn: f.FiledOn,
				OriginalFiledOn: f.OriginalFiledOn, Plan10b51: f.Plan10b51, Owners: owners, OwnersFrom: from,
			})
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			added++
			for _, t := range f.Trades {
				trades = append(trades, []any{
					f.Accession, t.Line, f.IssuerCIK, t.On, storable(t.Code), storable(t.Security),
					t.Shares, t.Price, t.After, t.Direct, t.Acquired,
				})
			}
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"own_insider_trades"}, []string{
			"accession", "line", "issuer_cik", "traded_on", "code", "security", "shares", "price", "shares_after", "direct", "acquired",
		}, pgx.CopyFromRows(trades))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("store insider filings: %w", err)
	}
	return added, nil
}

// trim deletes what is from before a day, except purchases, sales and what the
// rules still need.
func (in *Insiders) trim(ctx context.Context, before time.Time) error {
	var trades, filings int64
	err := pgx.BeginFunc(ctx, in.db, func(tx pgx.Tx) (err error) {
		q := ownershipdb.New(tx)
		if trades, err = q.TrimInsiderTrades(ctx, before); err != nil {
			return err
		}
		filings, err = q.TrimInsiderFilings(ctx, before)
		return err
	})
	if err != nil {
		return fmt.Errorf("trim insider trades: %w", err)
	}
	in.s.Log.InfoContext(ctx, "ownership: old insider trades deleted", "before", before.Format(time.DateOnly), "trades", trades, "filings", filings)
	return nil
}

// readUncertainOwners replaces the owners the quarterly file can have wrong by
// those of the filing itself. If that is not to be had, the roles stay and the
// titles go: a title beside the wrong person is worse than none.
func (in *Insiders) readUncertainOwners(ctx context.Context) error {
	q := ownershipdb.New(in.db)
	joint, err := q.JointFilingsFromFile(ctx)
	if err != nil {
		return fmt.Errorf("read joint insider filings: %w", err)
	}
	var refs []insiders.Ref
	owners := map[string][]insiders.Owner{}
	for _, f := range joint {
		o, err := ownersFromJSON(f.Owners)
		if err != nil {
			return fmt.Errorf("owners of %s: %w", f.Accession, err)
		}
		if (insiders.Filing{Owners: o}).OwnersUncertain() {
			refs = append(refs, insiders.RefFor(f.IssuerCik, f.Accession))
			owners[f.Accession] = o
		}
	}
	set := func(accession string, owners []insiders.Owner, from string) error {
		b, err := ownersToJSON(owners)
		if err != nil {
			return err
		}
		return q.SetInsiderOwners(ctx, ownershipdb.SetInsiderOwnersParams{Accession: accession, Owners: b, OwnersFrom: from})
	}
	in.s.Log.InfoContext(ctx, "ownership: reading owners from filings", "filings", len(refs))
	return in.readFilings(ctx, refs, filingReader{
		got: func(f insiders.Filing) error { return set(f.Accession, f.Owners, fromFiling) },
		passOver: func(ref insiders.Ref) error {
			without := owners[ref.Accession]
			for i := range without {
				without[i].Title = ""
			}
			return set(ref.Accession, without, fromFile)
		},
		probe: func() error { _, err := in.s.SEC.Get(ctx, in.s.PageURL); return err },
	})
}

// filingReader is what readFilings calls.
type filingReader struct {
	got func(insiders.Filing) error
	// passOver is for a filing that is not to be had.
	passOver func(insiders.Ref) error
	// probe asks the SEC for something it certainly has.
	probe func() error
}

// readFilings reads filings one after the other. One that is missing or broken
// is passed over. One that the SEC refuses or does not deliver is asked for
// again after the others, and five of those in a row end the run: that is a
// block, or the network.
//
// A 403 can also mean that a filing is not there. So one that is refused twice
// is passed over too, if the SEC still serves other things.
func (in *Insiders) readFilings(ctx context.Context, refs []insiders.Ref, r filingReader) error {
	var again []insiders.Ref
	refused := 0 // in a row
	read := func(ref insiders.Ref, last bool) error {
		f, err := in.readFiling(ctx, ref)
		switch {
		case err == nil:
			refused = 0
			return r.got(f)
		case ctx.Err() != nil:
			return ctx.Err()
		case !isRefusal(err):
			refused = 0
		case !last:
			if refused++; refused == maxRefused {
				return fmt.Errorf("%d filings refused in a row: %w", refused, err)
			}
			again = append(again, ref)
			return nil
		case statusOf(err) != http.StatusForbidden || r.probe() != nil:
			return err
		}
		in.s.Log.WarnContext(ctx, "ownership: insider filing passed over", "accession", ref.Accession, "error", err)
		return r.passOver(ref)
	}
	for _, ref := range refs {
		if err := read(ref, false); err != nil {
			return err
		}
	}
	for _, ref := range again {
		if err := read(ref, true); err != nil {
			return err
		}
	}
	return nil
}

// readFiling reads a filing. The SEC may list one before it is there, so a
// missing or broken one is asked for three times.
func (in *Insiders) readFiling(ctx context.Context, ref insiders.Ref) (f insiders.Filing, err error) {
	for range filingTries {
		if f, err = in.daily.Filing(ctx, ref); err == nil || isRefusal(err) {
			break
		}
	}
	return f, err
}

// isRefusal says that the SEC did not deliver a filing, for a reason other than
// not having it.
func isRefusal(err error) bool {
	return errors.Is(err, insiders.ErrNotServed) && statusOf(err) != http.StatusNotFound
}

// statusOf is the SEC's answer in err, 0 when there was none.
func statusOf(err error) int {
	var status *edgar.StatusError
	if errors.As(err, &status) {
		return status.Code
	}
	return 0
}

// caughtUp is what a catch-up did.
type caughtUp struct{ days, filings, passedOver int }

// catchUp does the days in order. The last one done moves only once all filings
// of a day are stored and settled, so a run can stop anywhere.
func (in *Insiders) catchUp(ctx context.Context) error {
	started, log, q := time.Now(), in.s.Log, ownershipdb.New(in.db)
	state, err := in.state(ctx)
	if err != nil {
		return err
	}
	if state == nil {
		log.InfoContext(ctx, "ownership: no insider trades yet, run insiders-import")
		return nil
	}
	through := state.LoadedThrough
	var done caughtUp
	defer func() {
		log.InfoContext(ctx, "ownership: insider catch-up ended", "through", through.Format(time.DateOnly), "days", done.days,
			"filings", done.filings, "passed_over", done.passedOver, "took", time.Since(started).Round(time.Second))
	}()

	// A run that stopped on a day listed again has left trades without a verdict.
	issuers, err := q.UnsettledInsiderIssuers(ctx)
	if err != nil {
		return fmt.Errorf("read unsettled insider trades: %w", err)
	}
	if err := in.settleIssuers(ctx, issuers); err != nil {
		return err
	}

	today := in.s.Now().UTC().Truncate(24 * time.Hour)
	days, err := in.daily.Days(ctx, through.AddDate(0, 0, -relistDays-1), today)
	for _, day := range days {
		if err = in.catchUpDay(ctx, day, day.After(through), &done); err != nil {
			break
		}
		if day.After(through) {
			through = day
		}
	}
	if errors.Is(err, insiders.ErrNotReady) {
		log.InfoContext(ctx, "ownership: no newer list of insider filings yet", "error", err)
	} else if err != nil {
		return err
	}
	if today.Sub(through) > maxBehindDays*24*time.Hour {
		return fmt.Errorf("insider filings are behind: the last day done is %s", through.Format(time.DateOnly))
	}
	return nil
}

// catchUpDay stores the filings of a day that are missing and settles their
// companies. On a new day it settles those of all its filings, as an earlier run
// may have stopped before it did. The error is ErrNotReady only when the day has
// no list.
func (in *Insiders) catchUpDay(ctx context.Context, day time.Time, isNew bool, done *caughtUp) error {
	q := ownershipdb.New(in.db)
	refs, err := in.daily.Accessions(ctx, day)
	if err != nil {
		return err
	}
	listed := make([]string, len(refs))
	for i, ref := range refs {
		listed[i] = ref.Accession
	}
	stored, err := q.StoredInsiderFilings(ctx, listed)
	if err != nil {
		return fmt.Errorf("read stored insider filings: %w", err)
	}
	there := make(map[string]bool, len(stored))
	for _, accession := range stored {
		there[accession] = true
	}
	refs = slices.DeleteFunc(refs, func(ref insiders.Ref) bool { return there[ref.Accession] })

	var added []string
	err = in.readFilings(ctx, refs, filingReader{
		got: func(f insiders.Filing) error {
			n, err := in.store(ctx, []insiders.Filing{f}, fromFiling)
			if n > 0 {
				added = append(added, f.Accession)
				done.filings++
			}
			return err
		},
		passOver: func(insiders.Ref) error { done.passedOver++; return nil },
		probe:    func() error { _, err := in.daily.Accessions(ctx, day); return err },
	})
	if err != nil {
		return fmt.Errorf("insider filings of %s: %w", day.Format(time.DateOnly), err)
	}

	if !isNew {
		listed = added
	}
	issuers, err := q.InsiderIssuersOf(ctx, listed)
	if err != nil {
		return fmt.Errorf("read the companies of %s: %w", day.Format(time.DateOnly), err)
	}
	if err := in.settleIssuers(ctx, issuers); err != nil {
		return err
	}
	if isNew || len(added) > 0 {
		done.days++
		if err := q.MoveInsiderState(ctx, ownershipdb.MoveInsiderStateParams{Done: day, Now: in.s.Now()}); err != nil {
			return fmt.Errorf("write the state of the insider trades: %w", err)
		}
	}
	return nil
}

// settleIssuers applies the rules to all stored filings of the companies and
// writes the verdicts that changed. All of a company's change at once.
func (in *Insiders) settleIssuers(ctx context.Context, issuers []int64) error {
	for batch := range slices.Chunk(issuers, settleBatch) {
		if err := in.settleBatch(ctx, batch); err != nil {
			return fmt.Errorf("settle insider trades: %w", err)
		}
	}
	return nil
}

func (in *Insiders) settleBatch(ctx context.Context, issuers []int64) error {
	q := ownershipdb.New(in.db)
	filings, trades, err := in.filingsOf(ctx, issuers)
	if err != nil {
		return err
	}
	rows, err := q.InsiderPricesOf(ctx, issuers)
	if err != nil {
		return err
	}
	prices := map[int64][]quarterPrice{}
	for _, r := range rows {
		prices[r.Cik] = append(prices[r.Cik], quarterPrice{Period: r.Period, Price: r.Price})
	}

	var changed ownershipdb.SetInsiderVerdictsParams
	for issuer, filings := range filings {
		for _, v := range settle(filings, prices[issuer]) {
			t := trades[tradeID{v.Accession, v.Line}]
			if t.Status != nil && *t.Status == v.Status && t.Role != nil && *t.Role == v.Role && t.ValueOk != nil && *t.ValueOk == v.ValueOK {
				continue
			}
			changed.Accessions = append(changed.Accessions, v.Accession)
			changed.Lines = append(changed.Lines, t.Line)
			changed.Statuses = append(changed.Statuses, v.Status)
			changed.Roles = append(changed.Roles, v.Role)
			changed.ValuesOk = append(changed.ValuesOk, v.ValueOK)
		}
	}
	if len(changed.Lines) == 0 {
		return nil
	}
	return q.SetInsiderVerdicts(ctx, changed)
}

type tradeID struct {
	accession string
	line      int
}

// filingsOf reads the stored filings of companies as the readers gave them, and
// the rows of their trades.
func (in *Insiders) filingsOf(ctx context.Context, issuers []int64) (map[int64][]insiders.Filing, map[tradeID]*ownershipdb.OwnInsiderTrade, error) {
	q := ownershipdb.New(in.db)
	tradeRows, err := q.InsiderTradesOf(ctx, issuers)
	if err != nil {
		return nil, nil, err
	}
	rows := make(map[tradeID]*ownershipdb.OwnInsiderTrade, len(tradeRows))
	trades := map[string][]insiders.Trade{}
	for i := range tradeRows {
		t := &tradeRows[i]
		rows[tradeID{t.Accession, int(t.Line)}] = t
		trades[t.Accession] = append(trades[t.Accession], insiders.Trade{
			Line: int(t.Line), On: t.TradedOn, Code: t.Code, Security: t.Security,
			Shares: t.Shares, Price: t.Price, After: t.SharesAfter, Direct: t.Direct, Acquired: t.Acquired,
		})
	}
	filingRows, err := q.InsiderFilingsOf(ctx, issuers)
	if err != nil {
		return nil, nil, err
	}
	filings := map[int64][]insiders.Filing{}
	for i := range filingRows {
		f := &filingRows[i]
		owners, err := ownersFromJSON(f.Owners)
		if err != nil {
			return nil, nil, fmt.Errorf("owners of %s: %w", f.Accession, err)
		}
		filings[f.IssuerCik] = append(filings[f.IssuerCik], insiders.Filing{
			Accession: f.Accession, Form: f.Form, IssuerCIK: f.IssuerCik, FiledOn: f.FiledOn, OriginalFiledOn: f.OriginalFiledOn,
			Plan10b51: f.Plan10b51, Owners: owners, Trades: trades[f.Accession],
		})
	}
	return filings, rows, nil
}
