package ownership

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"slices"
	"strings"
)

const (
	// topHolders is how many holders are kept of the newest period, and again of
	// the one before.
	topHolders = 50
	// notReported marks a period for which a holder filed nothing.
	notReported = -1
	// A manager this large that comes or goes, or a group that loses this much,
	// more likely changed how it files.
	bigManager = 50e9
	bigDrop    = 0.20
)

// history is what an import stores, except the share counts.
type history struct {
	covered  []bool // by stock
	quarters []stockQuarter
	holders  []holder // of one stock together
	// split and filers are each stock's of the newest quarter.
	split  []float64
	filers []int
}

type stockQuarter struct {
	stock, period int
	shares        int64
	price         float64 // 0 when unknown
	filers        int
	change        *Change // nil for the oldest period, and for a new stock
	split         float64
}

type holder struct {
	stock int
	key   uint32
	// shares are in the newest period's units, by period, or notReported.
	shares []int64
	book   *float64 // percent of the holder's book
}

// history walks from the newest period to the oldest, with two in memory. Where
// ratios has one, it is the split.
func (d *dataset) history(ctx context.Context, stocks []stock, of []int32, ratios map[stockAtPeriod]float64, log *slog.Logger) (*history, error) {
	h := &history{covered: make([]bool, len(stocks)), split: make([]float64, len(stocks)), filers: make([]int, len(stocks))}
	first := make([]int, len(stocks)+1)               // stock s has holders[first[s]:first[s+1]]
	units := slices.Repeat([]float64{1}, len(stocks)) // newest shares for one of the period being filled in
	cur, err := d.load(ctx, 0, len(stocks), of, true)
	if err != nil {
		return nil, err
	}
	now, then := map[string]int64{}, map[string]int64{}
	for p := range d.files {
		var prev *quarter
		if p+1 < len(d.files) {
			if prev, err = d.load(ctx, p+1, len(stocks), of, p == 0); err != nil {
				return nil, err
			}
		}
		for s := range stocks {
			if p == 0 {
				h.filers[s] = len(cur.of(s))
				h.covered[s] = h.filers[s] >= minFilers
				first[s+1] = len(h.holders)
			}
			if !h.covered[s] {
				continue
			}
			d.holdings(cur, s, now)
			row := stockQuarter{stock: s, period: p, filers: len(cur.of(s)), price: cur.price[s], split: 1}
			for _, shares := range now {
				row.shares += shares
			}
			if prev != nil {
				d.holdings(prev, s, then)
				var joined bool
				if row.split, joined = ratios[stockAtPeriod{p, int32(s)}]; !joined {
					row.split = SplitFactor(then, now, prev.price[s], cur.price[s])
				}
				// A stock with few filers before is new, as after a spin-off, and has no
				// real quarter to compare with.
				if !few(len(prev.of(s)), row.filers) {
					change := Compare(then, now, d.hasFiled(p+1), d.hasFiled(p), row.split)
					row.change = &change
				}
			}
			if row.filers < minFilers {
				row.price = 0 // not to be trusted
			}
			if row.filers > 0 {
				h.quarters = append(h.quarters, row)
			}
			if p == 0 {
				h.split[s] = row.split
				h.holders = append(h.holders, d.topOf(s, cur, now, then)...)
				first[s+1] = len(h.holders)
			}
			if prev == nil {
				continue
			}
			units[s] *= row.split
			for i := first[s]; i < first[s+1]; i++ {
				h.holders[i].shares[p+1] = d.sharesOf(p+1, h.holders[i].key, then, units[s])
			}
		}
		if p == 0 && prev != nil {
			d.warnOfMoves(ctx, h, cur, prev, log)
		}
		cur = prev
	}
	return h, nil
}

// topOf picks a stock's holders: the largest now and the largest before, so
// that one that left is still there.
func (d *dataset) topOf(stock int, q *quarter, now, then map[string]int64) []holder {
	keys := largest(now)
	for _, key := range largest(then) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	out := make([]holder, len(keys))
	for i, key := range keys {
		k := d.keyAt[key]
		out[i] = holder{stock: stock, key: k, shares: make([]int64, len(d.files))}
		out[i].shares[0] = d.sharesOf(0, k, now, 1)
		if d.filed[0][k] && q.worth[k] > 0 && q.price[stock] > 0 {
			percent := float64(now[key]) * q.price[stock] / q.worth[k] * 100
			out[i].book = &percent
		}
	}
	return out
}

// largest is the keys with the most shares, equal ones in key order.
func largest(holdings map[string]int64) []string {
	keys := make([]string, 0, len(holdings))
	for key := range holdings {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(holdings[b], holdings[a]), strings.Compare(a, b))
	})
	return slices.Clone(keys[:min(len(keys), topHolders)])
}

// sharesOf is what a key held in a period, in the newest units. A holding never
// becomes 0, which would say the key had none.
func (d *dataset) sharesOf(period int, key uint32, holdings map[string]int64, units float64) int64 {
	if !d.filed[period][key] {
		return notReported
	}
	shares := holdings[d.keys[key]]
	return max(int64(math.Round(float64(shares)*units)), min(shares, 1))
}

// warnOfMoves logs what looks like a manager that changed its filing company,
// as Vanguard did, or a group with a member missing. GroupOf then needs a look.
func (d *dataset) warnOfMoves(ctx context.Context, h *history, cur, prev *quarter, log *slog.Logger) {
	for k, name := range d.names {
		switch {
		case !d.filed[1][k] && cur.worth[k] > bigManager:
			log.WarnContext(ctx, "ownership: a large manager appeared", "manager", name, "cik", d.keys[k], "usd", cur.worth[k])
		case !d.filed[0][k] && prev.worth[k] > bigManager:
			log.WarnContext(ctx, "ownership: a large manager vanished", "manager", name, "cik", d.keys[k], "usd", prev.worth[k])
		}
	}
	// On equal terms: both quarters in the newest share units and prices.
	groups := map[uint32]bool{}
	for cik, m := range d.managerAt {
		if key, _ := GroupOf(cik); key != "" {
			groups[d.managers[m]] = true
		}
	}
	before, after := map[uint32]float64{}, map[uint32]float64{}
	for s, covered := range h.covered {
		if !covered {
			continue
		}
		for _, p := range prev.of(s) {
			if k := d.managers[p.manager]; groups[k] {
				before[k] += float64(p.shares) * h.split[s] * cur.price[s]
			}
		}
		for _, p := range cur.of(s) {
			if k := d.managers[p.manager]; groups[k] {
				after[k] += float64(p.shares) * cur.price[s]
			}
		}
	}
	for k := range groups {
		if after[k] < before[k]*(1-bigDrop) {
			log.WarnContext(ctx, "ownership: a group fell sharply; is a member missing?", "manager", d.names[k],
				"percent", math.Round((after[k]/before[k]-1)*100))
		}
	}
}
