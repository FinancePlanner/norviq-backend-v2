package ownership

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/store/ownershipdb"
)

// readHolders is a stock's holders without meta.
func readHolders(ctx context.Context, q *ownershipdb.Queries, a asked, in *filings) (holdersDTO, error) {
	covered, coverage, err := lookUp(ctx, q, []asked{a}, in)
	if err != nil {
		return holdersDTO{}, err
	}
	symbol := a.symbol
	out := holdersDTO{Symbol: a.written, Coverage: coverage[symbol], Holders: []holderDTO{}}
	stock, ok := covered[symbol]
	if !ok || in == nil {
		return out, nil
	}
	quarters, err := q.QuartersOf(ctx, symbol)
	if err != nil {
		return holdersDTO{}, err
	}
	newest, err := newestQuarter(symbol, quarters, in)
	if err != nil {
		return holdersDTO{}, err
	}
	company := companyOf(&stock)
	if noteOf(&stock, company) != "" {
		company = nil // no percentages
	}
	rows, err := q.HoldersOf(ctx, symbol)
	if err != nil {
		return holdersDTO{}, err
	}
	out.Symbol, out.Period, out.TotalFilers = symbol, in.newest().Format(time.DateOnly), newest.Filers
	if out.Holders, err = holdersOf(rows, in, newest, company); err != nil {
		return holdersDTO{}, fmt.Errorf("ownership: holders of %s: %w", symbol, err)
	}
	return out, nil
}

// holdersOf turns the stored rows into the list to show, largest first. When the
// newest quarter has no change figures, the holders have none either. Without a
// company there are no percentages of it.
func holdersOf(rows []ownershipdb.HoldersOfRow, in *filings, newest *ownershipdb.OwnStockQuarter, company *companyDTO) ([]holderDTO, error) {
	type ranked struct {
		holderDTO
		now, before int64 // 0 when it did not report
	}
	list := make([]ranked, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		n := len(r.Shares)
		if n != len(in.periods) {
			return nil, fmt.Errorf("%d quarters of shares for %d periods", n, len(in.periods))
		}
		now, before := r.Shares[n-1], int64(notReported)
		if n > 1 {
			before = r.Shares[n-2]
		}
		if now <= 0 && before <= 0 {
			continue
		}
		h := holderDTO{Name: r.Name, History: make([]holderPoint, n)}
		for p, shares := range r.Shares {
			h.History[p].Period = in.periods[p].Format(time.DateOnly)
			if shares != notReported {
				h.History[p].Shares = &shares
			}
		}
		if now != notReported {
			h.Shares, h.PercentOfCompany = &now, shareOf(now, company)
		}
		if r.BookPercent != nil {
			book := float64(*r.BookPercent)
			h.BookPercent = percent(&book)
		}
		if newest.Added != nil {
			h.State, h.ChangeShares = moveOf(before, now, newest.SplitFactor)
		}
		list = append(list, ranked{h, max(now, 0), max(before, 0)})
	}
	slices.SortStableFunc(list, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.now, a.now), cmp.Compare(b.before, a.before), strings.Compare(a.Name, b.Name))
	})
	out := make([]holderDTO, len(list))
	for i := range list {
		out[i] = list[i].holderDTO
	}
	return out, nil
}

// moveOf names what a holder did between two quarters, both in the newest
// share units or notReported, and by how many shares. A manager that did not
// report the quarter before has no state: whether it held the stock is unknown.
func moveOf(before, now int64, split float64) (state string, change *int64) {
	if now == notReported {
		return stateDidNotReport, nil
	}
	if before == notReported {
		return "", nil
	}
	diff := now - before
	tolerance := 0.0
	if split != 1 {
		tolerance = max(1, cashTolerance*float64(before)) // as in Compare
	}
	switch {
	case before == 0:
		state = stateOpened
	case now == 0:
		state = stateExited
	case math.Abs(float64(diff)) <= tolerance:
		state, diff = stateUnchanged, 0
	case diff > 0:
		state = stateAdded
	default:
		state = stateReduced
	}
	return state, &diff
}
