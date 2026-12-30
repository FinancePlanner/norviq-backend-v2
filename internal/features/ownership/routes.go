package ownership

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/datameta"
	"norviq-api/internal/store/ownershipdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v5"
)

const (
	maxYours  = 200
	maxSymbol = 20

	// The overview holds the user's own symbols, and clients cache by address.
	cacheNever = "private, no-store"
	cacheStock = "private, max-age=300"

	// The lists of largest moves leave out small companies and stocks few
	// managers hold, where one manager makes a large percentage.
	movesListed     = 10
	minCompanyValue = 1e9 // dollars
	minMoveFilers   = 25

	staleAfterDays = 170 // the next quarter is out by then
)

type handlers struct {
	db     *pgxpool.Pool
	now    func() time.Time
	prices *prices
}

// GET /v1/ownership/overview
func (h *handlers) overview(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	// A token sees only the symbols it could read elsewhere.
	held := auth.CheckScope(c, auth.ScopePortfolioRead) == nil
	watched := auth.CheckScope(c, auth.ScopeWatchlistRead) == nil
	out := overviewDTO{Status: statusPending, Added: []stockLine{}, Reduced: []stockLine{}}
	err = h.snapshot(c.Request().Context(), func(ctx context.Context, q *ownershipdb.Queries) error {
		in, err := newestFilings(ctx, q)
		if err != nil {
			return err
		}
		symbols, err := symbolsOf(ctx, q, s.UserID, held, watched)
		if err != nil {
			return err
		}
		if out.Yours, err = yours(ctx, q, symbols, in); err != nil || in == nil {
			return err
		}
		meta := in.meta(h.now())
		out.Status, out.Meta = statusReady, &meta
		if out.Added, err = largestMoves(ctx, q, in, 1); err != nil {
			return err
		}
		out.Reduced, err = largestMoves(ctx, q, in, -1)
		return err
	})
	if err != nil {
		return err
	}
	return answer(c, cacheNever, out)
}

// GET /v1/ownership/stocks/:symbol
func (h *handlers) stock(c *echo.Context) error {
	symbol, err := pathSymbol(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	var out stockDTO
	var in *filings
	err = h.snapshot(ctx, func(ctx context.Context, q *ownershipdb.Queries) (err error) {
		if in, err = newestFilings(ctx, q); err != nil {
			return err
		}
		out, err = readStock(ctx, q, symbol, in)
		return err
	})
	if err != nil {
		return err
	}
	if in != nil && out.Institutions != nil {
		meta := in.meta(h.now())
		out.Meta = &meta
		if out.Price = h.prices.since(ctx, symbol.symbol, in.newest()); out.Price != nil {
			out.Insight = insightOf(out.Institutions.ChangePercent, &out.Price.ChangePercent)
		}
	}
	return answer(c, cacheStock, out)
}

// GET /v1/ownership/stocks/:symbol/holders
func (h *handlers) holders(c *echo.Context) error {
	symbol, err := pathSymbol(c)
	if err != nil {
		return err
	}
	var out holdersDTO
	err = h.snapshot(c.Request().Context(), func(ctx context.Context, q *ownershipdb.Queries) error {
		in, err := newestFilings(ctx, q)
		if err != nil {
			return err
		}
		if out, err = readHolders(ctx, q, symbol, in); err != nil || in == nil || out.Coverage != coverageCovered {
			return err
		}
		meta := in.meta(h.now())
		out.Meta = &meta
		return nil
	})
	if err != nil {
		return err
	}
	return answer(c, cacheStock, out)
}

func answer(c *echo.Context, cacheControl string, v any) error {
	c.Response().Header().Set("Cache-Control", cacheControl)
	return httpx.OK(c, v)
}

// snapshot runs read on one view of the database, so that an import that
// commits meanwhile cannot mix two quarters in one answer.
func (h *handlers) snapshot(ctx context.Context, read func(ctx context.Context, q *ownershipdb.Queries) error) error {
	return pgx.BeginTxFunc(ctx, h.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return read(ctx, ownershipdb.New(tx))
	})
}

// filings is the newest import: what every stored number comes from.
type filings struct {
	periods    []time.Time // oldest first, never empty
	finishedAt time.Time
}

// newestFilings is nil when nothing was imported yet.
func newestFilings(ctx context.Context, q *ownershipdb.Queries) (*filings, error) {
	row, err := q.NewestImport(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(row.Periods) == 0 {
		return nil, errors.New("ownership: the newest import has no periods")
	}
	return &filings{periods: row.Periods, finishedAt: row.FinishedAt}, nil
}

func (f filings) newest() time.Time { return f.periods[len(f.periods)-1] }

func (f filings) meta(now time.Time) datameta.Meta {
	today := now.UTC().Truncate(24 * time.Hour)
	return datameta.Meta{
		Source: "SEC filings", SourceURL: pageURL, AsOf: f.newest().Format(time.DateOnly),
		UpdatedAt: apijson.NewTime(f.finishedAt), Cadence: datameta.Quarterly,
		Stale: today.After(f.newest().AddDate(0, 0, staleAfterDays)),
	}
}

// asked is a symbol a caller or a user's list named. An answer about a covered
// stock says symbol, any other one says written: asking for that again then
// gives the same answer.
type asked struct {
	symbol  string // the way it is stored
	written string // trimmed and in upper case
	abroad  bool   // written with an exchange
}

func pathSymbol(c *echo.Context) (asked, error) {
	raw := c.Param("symbol")
	if v, err := url.PathUnescape(raw); err == nil {
		raw = v
	}
	symbol, ok := usableSymbol(raw)
	if !ok {
		return asked{}, httpx.BadRequest("Invalid symbol.")
	}
	return symbol, nil
}

// usableSymbol reads a symbol. ok is false when it cannot be one.
func usableSymbol(raw string) (a asked, ok bool) {
	written := strings.ToUpper(strings.TrimSpace(raw))
	symbol := symbolOf(written)
	odd := func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' }
	return asked{symbol, written, listedAbroad(written)}, symbol != "" && len(symbol) <= maxSymbol && !strings.ContainsFunc(symbol, odd)
}

// listedAbroad reports whether a symbol as it was written names an exchange:
// every suffix after a dot does, but for the share classes A and B. BTC-USD and
// BAC-PL do not.
func listedAbroad(written string) bool {
	dot := strings.LastIndexByte(written, '.')
	if dot <= 0 {
		return false
	}
	suffix := written[dot+1:]
	return suffix != "" && suffix != "A" && suffix != "B"
}

func namesOf(symbols []asked) []string {
	out := make([]string, len(symbols))
	for i, s := range symbols {
		out[i] = s.symbol
	}
	return out
}

// lookUp finds the covered stocks among symbols, and says of each symbol
// whether it is covered or why not.
func lookUp(ctx context.Context, q *ownershipdb.Queries, symbols []asked, in *filings) (map[string]ownershipdb.OwnStock, map[string]string, error) {
	covered, coverage := map[string]ownershipdb.OwnStock{}, map[string]string{}
	if in != nil {
		rows, err := q.Stocks(ctx, namesOf(symbols))
		if err != nil {
			return nil, nil, err
		}
		for i := range rows {
			covered[rows[i].Symbol], coverage[rows[i].Symbol] = rows[i], coverageCovered
		}
	}
	var missing []string
	for _, s := range symbols {
		switch {
		case coverage[s.symbol] != "":
		case s.abroad:
			coverage[s.symbol] = coverageRegionNotCovered
		case in == nil:
			coverage[s.symbol] = coveragePending
		default:
			coverage[s.symbol] = coverageUnknownSymbol
			missing = append(missing, s.symbol)
		}
	}
	if len(missing) == 0 {
		return covered, coverage, nil
	}
	few, err := q.MatchedSymbols(ctx, missing)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range few {
		coverage[s] = coverageTooFewFilers
	}
	return covered, coverage, nil
}

// symbolsOf lists what a user holds and watches, each symbol once, in order. Of
// several spellings of one it keeps one, with an exchange if there is such.
// Symbols that no US stock can have, such as those of indexes, are left out.
func symbolsOf(ctx context.Context, q *ownershipdb.Queries, user uuid.UUID, held, watched bool) ([]asked, error) {
	var raw []string
	for _, source := range []struct {
		allowed bool
		read    func(context.Context, uuid.UUID) ([]string, error)
	}{{held, q.HeldSymbols}, {watched, q.WatchedSymbols}} {
		if !source.allowed {
			continue
		}
		symbols, err := source.read(ctx, user)
		if err != nil {
			return nil, err
		}
		raw = append(raw, symbols...)
	}
	out := make([]asked, 0, len(raw))
	for _, r := range raw {
		if a, ok := usableSymbol(r); ok {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b asked) int {
		if a.symbol == b.symbol && a.abroad != b.abroad {
			if a.abroad {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(a.symbol, b.symbol), strings.Compare(a.written, b.written))
	})
	out = slices.CompactFunc(out, func(a, b asked) bool { return a.symbol == b.symbol })
	return out[:min(len(out), maxYours)], nil
}

func yours(ctx context.Context, q *ownershipdb.Queries, symbols []asked, in *filings) ([]stockLine, error) {
	covered, coverage, err := lookUp(ctx, q, symbols, in)
	if err != nil {
		return nil, err
	}
	changes := map[string]ownershipdb.ChangesInRow{}
	if len(covered) > 0 && in != nil {
		rows, err := q.ChangesIn(ctx, ownershipdb.ChangesInParams{Period: in.newest(), Symbols: namesOf(symbols)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			changes[r.Symbol] = r
		}
	}
	out := make([]stockLine, len(symbols))
	for i, s := range symbols {
		out[i] = stockLine{Symbol: s.written, Coverage: coverage[s.symbol]}
		if stock, ok := covered[s.symbol]; ok {
			change := changes[s.symbol]
			out[i].Symbol, out[i].Name = s.symbol, stock.Name
			out[i].ChangePercent, out[i].Added, out[i].Reduced = percent(change.ChangePercent), change.Added, change.Reduced
		}
	}
	slices.SortFunc(out, func(a, b stockLine) int { return strings.Compare(a.Symbol, b.Symbol) })
	return out, nil
}

// largestMoves lists the largest rises (direction 1) or falls (-1). There are
// none without a quarter to compare with.
func largestMoves(ctx context.Context, q *ownershipdb.Queries, in *filings, direction float64) ([]stockLine, error) {
	out := []stockLine{}
	if len(in.periods) < 2 {
		return out, nil
	}
	rows, err := q.LargestMoves(ctx, ownershipdb.LargestMovesParams{
		Newest: in.newest(), Before: in.periods[len(in.periods)-2], UnequalClasses: unequalClasses,
		MinValue: minCompanyValue, MinFilers: minMoveFilers, Direction: direction, Lim: movesListed,
	})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, stockLine{
			Symbol: r.Symbol, Name: r.Name, Coverage: coverageCovered,
			ChangePercent: percent(r.ChangePercent), Added: r.Added, Reduced: r.Reduced,
		})
	}
	return out, nil
}
