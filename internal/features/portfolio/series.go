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
	// FxMissing is the currencies, sorted, left out of Value for want of a
	// rate: rows left out here, and holdings their capture left out.
	FxMissing []string
	// CostBasis is Σ cost_basis of the same rows, converted the same way.
	CostBasis float64
	// Backfilled is true when any row in Value is a backfilled one.
	Backfilled bool
}

// Series is CrossSeries' result: the points, and every currency that had no
// rate anywhere in the history evaluated, dropped days included, so a series
// emptied by a missing rate still says why.
type Series struct {
	Points []SeriesPoint
	// FxMissing is sorted and unique.
	FxMissing []string
}

// CrossSeries is the history of the user's actual portfolios (the
// all-portfolios set) in display, one point per day in [from, to]. Days are
// those PerformanceDays keeps, by the same rule over the whole history; each
// row converts from its own currency into display at its own day's rate. A row
// with no rate is left out of Value and CostBasis (never 1:1) and a day whose
// every row is left out is dropped. The currency named missing is display when
// its own leg (EUR→display) has no rate that day, as ValueAcross names it,
// else the row's currency; it is listed on the point and in the Series, as are
// the currencies a row's capture itself left out (its stored fx_missing).
func CrossSeries(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, display string, rates fx.Rates, from, to time.Time) (Series, error) {
	if rates == nil {
		rates = fx.Passthrough{}
	}
	out := Series{Points: []SeriesPoint{}}
	ids, err := portfoliocoredb.New(db).ActualPortfolioListIDs(ctx, userID)
	if err != nil {
		return Series{}, err
	}
	if len(ids) == 0 {
		return out, nil
	}
	snapshots, err := portfoliodb.New(db).SnapshotsForUserLists(ctx, portfoliodb.SnapshotsForUserListsParams{UserID: userID, ListIds: ids})
	if err != nil {
		return Series{}, err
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
			return Series{}, err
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
	// missingName is the currency to report for a row in ccy with no rate on
	// day: display when EUR→display itself is missing (EUR→EUR never is).
	missingName := func(ccy string, day time.Time) (string, error) {
		_, ok, err := rateOn("EUR", day)
		if err != nil {
			return "", err
		}
		if !ok {
			return display, nil
		}
		return ccy, nil
	}

	allMissing := map[string]bool{}
	for _, d := range days {
		var total, cost float64
		counted, converted, backfilled := false, true, false
		missing := map[string]bool{}
		for i := range d.rows {
			r := &d.rows[i]
			// Holdings the capture itself left out for want of a rate.
			for _, ccy := range r.FxMissing {
				missing[ccy], allMissing[ccy] = true, true
			}
			rate, ok, err := rateOn(r.Currency, d.day)
			if err != nil {
				return Series{}, err
			}
			if !ok {
				name, err := missingName(r.Currency, d.day)
				if err != nil {
					return Series{}, err
				}
				missing[name], allMissing[name] = true, true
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
		out.Points = append(out.Points, SeriesPoint{
			Day: d.day, Value: round2(total), Converted: converted, FxMissing: sortedKeys(missing),
			CostBasis: round2(cost), Backfilled: backfilled,
		})
	}
	out.FxMissing = sortedKeys(allMissing)
	return out, nil
}

// sortedKeys is set's keys, sorted; nil when it is empty.
func sortedKeys(set map[string]bool) []string {
	var keys []string
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
