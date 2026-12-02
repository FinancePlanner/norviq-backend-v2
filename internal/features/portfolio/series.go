package portfolio

import (
	"context"
	"errors"
	"sort"
	"time"

	"norviq-api/internal/platform/fx"
	"norviq-api/internal/store/portfoliocoredb"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
)

// SeriesPoint is one day of the user's actual portfolios, in a display
// currency.
type SeriesPoint struct {
	Day time.Time
	// Value is Σ (market_value + cash_balance) of the day's rows, each
	// converted at that day's rate, rounded to the cent.
	Value float64
	// Converted is true when every row in Value was captured with converting
	// rates (fx_converted). A day mixing converted and unconverted rows is not.
	Converted bool
	// FxMissing is the currencies, sorted, of rows left out for want of a rate.
	FxMissing []string
	// CostBasis is Σ cost_basis of the same rows, converted the same way.
	CostBasis float64
	// Backfilled is true when any row in Value is a backfilled one.
	Backfilled bool
}

// CrossSeries is the history of the user's actual portfolios (the
// all-portfolios set) in display, one point per day in [from, to]. Days are
// those PerformanceDays keeps, by the same rule over the whole history; each
// row converts from its own currency into display at its own day's rate. A row
// with no rate is left out of Value and CostBasis (never 1:1) and its currency
// is listed in FxMissing; a day whose every row is left out is dropped.
func CrossSeries(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, display string, rates fx.Rates, from, to time.Time) ([]SeriesPoint, error) {
	if rates == nil {
		rates = fx.Passthrough{}
	}
	out := []SeriesPoint{}
	ids, err := portfoliocoredb.New(db).ActualPortfolioListIDs(ctx, userID)
	if err != nil || len(ids) == 0 {
		return out, err
	}
	snapshots, err := portfoliodb.New(db).SnapshotsForUserLists(ctx, portfoliodb.SnapshotsForUserListsParams{UserID: userID, ListIds: ids})
	if err != nil {
		return nil, err
	}
	from, to = StartOfDay(from), StartOfDay(to)
	var days []completeDay
	for _, d := range completeDays(snapshots, ids) {
		if !d.day.Before(from) && !d.day.After(to) {
			days = append(days, d)
		}
	}
	if len(days) == 0 {
		return out, nil
	}

	// One query for the window instead of one per currency and day.
	if store, ok := rates.(*fx.Store); ok {
		quotes := []string{display}
		for _, d := range days {
			for i := range d.rows {
				quotes = append(quotes, d.rows[i].Currency)
			}
		}
		if err := store.Preload(ctx, quotes, days[0].day, days[len(days)-1].day); err != nil {
			return nil, err
		}
	}
	type key struct {
		ccy string
		day time.Time
	}
	cache := map[key]lookedRate{}
	rateOn := func(ccy string, day time.Time) (float64, bool, error) {
		k := key{ccy, day}
		if l, hit := cache[k]; hit {
			return l.rate.Value, l.ok, nil
		}
		r, err := rates.Rate(ctx, ccy, display, day)
		switch {
		case err == nil:
			cache[k] = lookedRate{r, true}
			return r.Value, true, nil
		case errors.Is(err, fx.ErrMissing):
			cache[k] = lookedRate{}
			return 0, false, nil
		}
		return 0, false, err
	}

	for _, d := range days {
		var total, cost float64
		counted, converted, backfilled := false, true, false
		missing := map[string]bool{}
		for i := range d.rows {
			r := &d.rows[i]
			rate, ok, err := rateOn(r.Currency, d.day)
			if err != nil {
				return nil, err
			}
			if !ok {
				missing[r.Currency] = true
				continue
			}
			counted = true
			total += (r.MarketValue + r.CashBalance) * rate
			cost += r.CostBasis * rate
			converted = converted && r.FxConverted
			backfilled = backfilled || r.Source == SourceBackfill
		}
		if !counted {
			continue
		}
		p := SeriesPoint{Day: d.day, Value: round2(total), Converted: converted, CostBasis: round2(cost), Backfilled: backfilled}
		for ccy := range missing {
			p.FxMissing = append(p.FxMissing, ccy)
		}
		sort.Strings(p.FxMissing)
		out = append(out, p)
	}
	return out, nil
}
