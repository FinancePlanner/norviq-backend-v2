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
	// notReported marks a period for which a holder filed nothing, or a holding
	// that is not known.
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
	// doubtful counts the doubtful positions of all periods, and confirmed those
	// a neighboring quarter confirms.
	doubtful, confirmed int
}

type stockQuarter struct {
	stock, period int
	shares        int64
	price         float64 // 0 when unknown
	filers        int
	change        *Change // nil for the oldest period, and for a new stock
	split         float64
}

// holder is kept small, as there are hundreds of thousands.
type holder struct {
	stock int32
	key   uint32
	// shares are in the newest period's units, by period, or notReported.
	shares []int64
	book   float32 // percent of the holder's book, or below 0 when unknown
}

// builder fills in a history, one stock and period at a time.
type builder struct {
	*dataset
	h         *history
	ratios    map[stockAtPeriod]float64 // the splits already known
	units     []float64                 // by stock, newest shares for one of the period being filled in
	holdersAt [][2]int                  // by stock, where its holders start and end
	now, then map[string]int64          // of the stock at hand
}

// history walks from the newest period to the oldest, with two in memory. Where
// ratios has one, it is the split.
//
// A doubtful position in the older of the two may still be confirmed by the
// period before. Stocks with one wait for that, and only their positions are
// kept of a third period.
func (d *dataset) history(ctx context.Context, stocks []stock, of []int32, ratios map[stockAtPeriod]float64, log *slog.Logger) (*history, error) {
	h := &history{covered: make([]bool, len(stocks)), split: make([]float64, len(stocks)), filers: make([]int, len(stocks))}
	b := &builder{
		dataset: d, h: h, ratios: ratios, units: slices.Repeat([]float64{1}, len(stocks)),
		holdersAt: make([][2]int, len(stocks)), now: map[string]int64{}, then: map[string]int64{},
	}
	cur, err := d.load(ctx, 0, len(stocks), of, true)
	if err != nil {
		return nil, err
	}
	var newer *quarter // the period after cur, of the waiting stocks
	var waiting []int
	for p := range d.files {
		var prev *quarter
		if p+1 < len(d.files) {
			if prev, err = d.load(ctx, p+1, len(stocks), of, p == 0); err != nil {
				return nil, err
			}
			for s := range stocks {
				if len(cur.doubts[s])+len(prev.doubts[s]) > 0 {
					split := b.split(s, p, cur, prev)
					d.confirm(cur, prev, s, split)
					d.confirm(prev, cur, s, 1/split)
				}
			}
		}
		for _, doubts := range cur.doubts { // both neighbors had their say
			h.doubtful += len(doubts)
			for _, x := range doubts {
				if x.confirmed {
					h.confirmed++
				}
			}
		}
		for _, s := range waiting {
			b.add(s, p-1, newer, cur)
		}
		waiting = waiting[:0]
		for s := range stocks {
			if p+2 < len(d.files) && !prev.settled(s) {
				waiting = append(waiting, s)
				continue
			}
			b.add(s, p, cur, prev)
		}
		if p == 0 && prev != nil {
			d.warnOfMoves(ctx, h, cur, prev, log)
		}
		if newer = nil; len(waiting) > 0 {
			newer = cur.only(waiting)
		}
		cur = prev
	}
	return h, nil
}

// split reads a stock's holdings in two quarters, the newer one of period p, and
// is the split between them. It takes the doubtful positions as they are, as
// which ones count depends on it.
func (b *builder) split(s, p int, cur, prev *quarter) float64 {
	b.holdings(cur, s, b.now)
	b.holdings(prev, s, b.then)
	if ratio, ok := b.ratios[stockAtPeriod{p, int32(s)}]; ok { //nolint:gosec // G115: see number
		return ratio
	}
	return SplitFactor(b.then, b.now, prev.price[s], cur.price[s])
}

// add adds a stock's numbers for period p, which cur has, and what its holders
// had the period before, which prev has. prev is nil for the oldest period. A
// stock's periods are added newest first.
func (b *builder) add(s, p int, cur, prev *quarter) {
	h := b.h
	row := stockQuarter{stock: s, period: p, price: cur.price[s], split: 1}
	row.shares, row.filers = cur.totals(s)
	if p == 0 {
		h.filers[s], h.covered[s] = row.filers, row.filers >= minFilers
	}
	if !h.covered[s] {
		return
	}
	unknownNow := b.unknownKeys(cur, s)
	var unknownThen []string
	if prev != nil {
		row.split = b.split(s, p, cur, prev)
		for _, key := range unknownNow {
			delete(b.now, key)
		}
		unknownThen = b.unknownKeys(prev, s)
		for _, key := range unknownThen {
			delete(b.then, key)
		}
		// A stock with few filers before is new, as after a spin-off, and has no
		// real quarter to compare with.
		if _, before := prev.totals(s); !few(before, row.filers) {
			change := Compare(b.then, b.now, b.hasFiled(p+1, unknownThen), b.hasFiled(p, unknownNow), row.split)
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
		start := len(h.holders)
		h.holders = append(h.holders, b.topOf(s, cur, unknownNow)...)
		b.holdersAt[s] = [2]int{start, len(h.holders)}
	}
	if prev == nil {
		return
	}
	b.units[s] *= row.split
	for i := b.holdersAt[s][0]; i < b.holdersAt[s][1]; i++ {
		h.holders[i].shares[p+1] = b.sharesOf(p+1, h.holders[i].key, b.then, unknownThen, b.units[s])
	}
}

// topOf picks a stock's holders: the largest now and the largest before, so
// that one that left is still there. unknown has the keys not known now.
func (b *builder) topOf(stock int, q *quarter, unknown []string) []holder {
	keys := largest(b.now)
	for _, key := range largest(b.then) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	out := make([]holder, len(keys))
	for i, key := range keys {
		k := b.keyAt[key]
		out[i] = holder{stock: int32(stock), key: k, shares: make([]int64, len(b.files)), book: -1} //nolint:gosec // G115: see number
		out[i].shares[0] = b.sharesOf(0, k, b.now, unknown, 1)
		if out[i].shares[0] != notReported && q.worth[k] > 0 && q.price[stock] > 0 {
			out[i].book = float32(float64(b.now[key]) * q.price[stock] / q.worth[k] * 100)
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
// becomes 0, which would say the key had none. unknown has the keys not known.
func (d *dataset) sharesOf(period int, key uint32, holdings map[string]int64, unknown []string, units float64) int64 {
	if !d.filed[period][key] || slices.Contains(unknown, d.keys[key]) {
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
			if k := d.managers[p.manager]; groups[k] && !amongDoubts(prev.doubts[s], p.manager) {
				before[k] += float64(p.shares) * h.split[s] * cur.price[s]
			}
		}
		for _, p := range cur.of(s) {
			if k := d.managers[p.manager]; groups[k] && !amongDoubts(cur.doubts[s], p.manager) {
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
