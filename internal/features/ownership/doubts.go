package ownership

import "slices"

// Some filings have an impossible number of shares, and one large enough
// distorts the stock's total. Its value then does not match, but that alone is
// no proof, as the value can be the wrong one. So a doubtful position is
// unknown, unless the manager held about as much a quarter earlier or later.
const (
	minPriced       = 10   // positions with a value, to know the right price
	minDoubtShare   = 0.01 // of all shares reported; a smaller position does no harm
	minPriceRatio   = 0.2  // a position's price over the stock's
	maxPriceRatio   = 5
	maxConfirmRatio = 1.5 // shares over those of the other quarter, or the reverse
)

// doubt is a doubtful position of a stock. It counts once confirmed.
type doubt struct {
	manager   uint32
	shares    int64
	confirmed bool
}

// priceRatio is a position's price over the stock's.
func (p position) priceRatio(price float64) float64 {
	return float64(p.value) / float64(p.shares) / price
}

// thousandth reports whether the value looks as if in thousands, as it once was.
func thousandth(ratio float64) bool { return ratio >= 0.0007 && ratio <= 0.0014 }

// believable reports whether a position's price, against the stock's, is one
// that comes with the right shares. The value can also be in thousands, if that
// is how the manager reports, a thousand times too large, or by mistake the
// shares.
func (p position) believable(price float64, thousands bool) bool {
	ratio := p.priceRatio(price)
	switch {
	case p.value == p.shares, ratio >= minPriceRatio && ratio <= maxPriceRatio, thousands && thousandth(ratio), ratio >= 700 && ratio <= 1400:
		return true
	}
	return false
}

// priced reports whether enough of a stock's positions have a value to know the
// right price.
func priced(positions []position) bool {
	n := 0
	for _, p := range positions {
		if p.value > 0 {
			n++
		}
	}
	return n >= minPriced
}

// inThousands reports, by manager, who gives values in thousands: those who seem
// to in at least half of their positions. For others a price that small comes
// from wrong shares.
func (d *dataset) inThousands(q *quarter) []bool {
	small, all := make([]int32, len(d.managers)), make([]int32, len(d.managers))
	for s, price := range q.price {
		if !priced(q.of(s)) {
			continue
		}
		for _, p := range q.of(s) {
			if p.value > 0 {
				all[p.manager]++
				if thousandth(p.priceRatio(price)) {
					small[p.manager]++
				}
			}
		}
	}
	out := make([]bool, len(d.managers))
	for m := range out {
		out[m] = all[m] > 0 && 2*small[m] >= all[m]
	}
	return out
}

// doubtful lists the doubtful ones of a stock's positions. price is the stock's,
// and thousands is by manager.
func doubtful(positions []position, price float64, thousands []bool) []doubt {
	if !priced(positions) {
		return nil
	}
	var total int64
	for _, p := range positions {
		total += p.shares
	}
	var out []doubt
	for _, p := range positions {
		if float64(p.shares) >= minDoubtShare*float64(total) && !p.believable(price, thousands[p.manager]) {
			out = append(out, doubt{manager: p.manager, shares: p.shares})
		}
	}
	return out
}

// amongDoubts reports whether a manager's position is a doubtful one.
func amongDoubts(doubts []doubt, manager uint32) bool {
	return slices.ContainsFunc(doubts, func(x doubt) bool { return x.manager == manager })
}

// isUnknown reports whether a manager's position is doubtful and not confirmed.
func isUnknown(doubts []doubt, manager uint32) bool {
	return slices.ContainsFunc(doubts, func(x doubt) bool { return x.manager == manager && !x.confirmed })
}

// confirm looks for a stock's doubtful positions of q in a neighboring quarter,
// where a position with a believable price confirms one. That it is not among
// the doubtful is not enough: a small one never is, nor is one in a stock with
// few prices. split is how many shares of q one of the neighbor's is.
func (d *dataset) confirm(q, neighbor *quarter, stock int, split float64) {
	doubts := q.doubts[stock]
	for i := range doubts {
		x := &doubts[i]
		if x.confirmed {
			continue
		}
		key := d.managers[x.manager]
		x.confirmed = slices.ContainsFunc(neighbor.of(stock), func(p position) bool {
			ratio := float64(x.shares) / (float64(p.shares) * split)
			return d.managers[p.manager] == key && ratio <= maxConfirmRatio && ratio >= 1/maxConfirmRatio &&
				p.believable(neighbor.price[stock], neighbor.thousands[p.manager])
		})
		if x.confirmed && q.worth != nil {
			q.worth[key] += float64(x.shares) * q.price[stock]
		}
	}
}

// settled reports whether all of a stock's doubtful positions are confirmed.
func (q *quarter) settled(stock int) bool {
	return !slices.ContainsFunc(q.doubts[stock], func(x doubt) bool { return !x.confirmed })
}

// unknownKeys is the keys with a position in a stock that is doubtful and not
// confirmed. What such a key holds in all is not known, also when it is a group
// with other positions.
func (d *dataset) unknownKeys(q *quarter, stock int) (keys []string) {
	for _, x := range q.doubts[stock] {
		if !x.confirmed {
			keys = append(keys, d.keys[d.managers[x.manager]])
		}
	}
	return keys
}

// totals is a stock's shares and filers, without the unknown positions.
func (q *quarter) totals(stock int) (shares int64, filers int) {
	filers = len(q.of(stock))
	for _, p := range q.of(stock) {
		shares += p.shares
	}
	for _, x := range q.doubts[stock] {
		if !x.confirmed {
			shares -= x.shares
			filers--
		}
	}
	return shares, filers
}

// only is the quarter with no other positions than those in some stocks, given
// in ascending order. It shares the rest with q.
func (q *quarter) only(stocks []int) *quarter {
	n := 0
	for _, s := range stocks {
		n += len(q.of(s))
	}
	small := *q
	small.positions, small.first = make([]position, 0, n), make([]int, len(q.first))
	next := 0
	for _, s := range stocks {
		for ; next <= s; next++ {
			small.first[next] = len(small.positions)
		}
		small.positions = append(small.positions, q.of(s)...)
	}
	for ; next < len(small.first); next++ {
		small.first[next] = n
	}
	return &small
}
