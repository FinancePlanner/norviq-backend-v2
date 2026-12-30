package ownership

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"norviq-api/internal/store/ownershipdb"

	"github.com/jackc/pgx/v5"
)

// write replaces the summary tables and records the import, all at once: a
// reader sees the old numbers or the new ones. Rows are deleted, not
// truncated, so that nobody waits. periods are newest first.
func (im *Importer) write(ctx context.Context, d *dataset, stocks []stock, h *history, counts map[int64]outstanding,
	newestFile string, periods []time.Time, complete bool,
) error {
	oldestFirst := slices.Clone(periods)
	slices.Reverse(oldestFirst)

	var stockRows [][]any
	for i, s := range stocks {
		if !h.covered[i] {
			continue
		}
		row := []any{s.symbol, ref(s.name), s.kind, ref(s.cik), nil, nil, nil}
		// An ADR's or a fund's units are not its company's shares.
		if c, ok := counts[s.cik]; ok && s.kind == KindCommon {
			row[4], row[5], row[6] = c.shares, c.asOf, c.source
		}
		stockRows = append(stockRows, row)
	}
	named := map[uint32]bool{}
	var managerRows [][]any
	for i := range h.holders {
		if k := h.holders[i].key; !named[k] {
			named[k] = true
			managerRows = append(managerRows, []any{d.keys[k], d.names[k]})
		}
	}

	err := pgx.BeginFunc(ctx, im.db, func(tx pgx.Tx) error {
		q := ownershipdb.New(tx)
		for _, clearTable := range []func(context.Context) error{
			q.ClearStocks, q.ClearStockQuarters, q.ClearHolders, q.ClearManagers,
		} {
			if err := clearTable(ctx); err != nil {
				return err
			}
		}
		for _, table := range []struct {
			name    string
			columns []string
			rows    pgx.CopyFromSource
		}{
			{
				"own_stocks",
				[]string{"symbol", "name", "kind", "cik", "shares_outstanding", "shares_as_of", "source_url"},
				pgx.CopyFromRows(stockRows),
			},
			{"own_managers", []string{"id", "name"}, pgx.CopyFromRows(managerRows)},
			{
				"own_stock_quarters",
				[]string{
					"symbol", "period", "shares", "price", "filers", "split_factor",
					"change_percent", "added", "reduced", "opened", "exited", "did_not_report",
				},
				pgx.CopyFromSlice(len(h.quarters), func(i int) ([]any, error) {
					r := &h.quarters[i]
					row := []any{
						stocks[r.stock].symbol, periods[r.period], r.shares, ref(r.price), r.filers, r.split,
						nil, nil, nil, nil, nil, nil,
					}
					if c := r.change; c != nil {
						copy(row[6:], []any{c.Percent, c.Added, c.Reduced, c.Opened, c.Exited, c.DidNotReport})
					}
					return row, nil
				}),
			},
			{
				"own_holders",
				[]string{"symbol", "manager_id", "shares", "book_percent"},
				pgx.CopyFromSlice(len(h.holders), func(i int) ([]any, error) {
					r := &h.holders[i]
					return []any{stocks[r.stock].symbol, d.keys[r.key], oldestFirstShares(r.shares), book(r.book)}, nil
				}),
			},
		} {
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{table.name}, table.columns, table.rows); err != nil {
				return fmt.Errorf("%s: %w", table.name, err)
			}
		}
		return q.AddImport(ctx, ownershipdb.AddImportParams{
			NewestFile: newestFile, Periods: oldestFirst, RuleVersion: ruleVersion, Complete: complete, FinishedAt: im.s.Now(),
		})
	})
	if err != nil {
		return fmt.Errorf("write ownership tables: %w", err)
	}
	// The numbers are in; without fresh statistics queries are only slower.
	if _, err := im.db.Exec(ctx, `ANALYZE own_stocks, own_stock_quarters, own_holders, own_managers`); err != nil {
		im.s.Log.WarnContext(ctx, "ownership: analyze failed", "error", err)
	}
	return nil
}

// oldestFirstShares is the array to store, null where nothing was reported.
func oldestFirstShares(shares []int64) []*int64 {
	out := make([]*int64, len(shares))
	for i := range shares {
		if shares[i] != notReported {
			out[len(shares)-1-i] = &shares[i]
		}
	}
	return out
}

func book(percent float32) *float32 {
	if percent < 0 {
		return nil
	}
	return &percent
}

// outstanding is a company's shares outstanding in the newest period's units.
type outstanding struct {
	shares int64
	asOf   *time.Time
	source *string
}

// shareCounts reads the counts Refresh stored for a period and its splits,
// leaving out those too old. One that is still from another split could not be
// read again, and is left out too.
func (im *Importer) shareCounts(ctx context.Context, ciks []int64, period time.Time, splits map[int64]float64) (map[int64]outstanding, error) {
	rows, err := ownershipdb.New(im.db).Companies(ctx, ciks)
	if err != nil {
		return nil, fmt.Errorf("read companies: %w", err)
	}
	out := make(map[int64]outstanding, len(rows))
	for i := range rows {
		c := &rows[i]
		if c.SharesOutstanding == nil || c.SplitAfter <= 0 || !sameDay(c.Period, period) || c.SplitInQuarter != splits[c.Cik] ||
			c.SharesAsOf == nil || countTooOld(*c.SharesAsOf, period) {
			continue
		}
		out[c.Cik] = outstanding{
			shares: int64(math.Round(float64(*c.SharesOutstanding) / c.SplitAfter)),
			asOf:   c.SharesAsOf, source: c.SourceUrl,
		}
	}
	return out, nil
}
