package ownership

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar/thirteenf"
)

// minFilers is how many managers must hold a stock before it is covered, and a
// security before its median price is trusted.
const minFilers = 5

// dataset is what a run knows about its 13F files besides the positions: which
// filings count for which period, and the managers, keys and codes by number.
// Periods and files are numbered newest first, and file i is period i's own.
type dataset struct {
	files   []*thirteenf.File
	filings map[string]filing // the effective ones, by accession

	managerAt map[string]uint32 // by CIK
	managers  []uint32          // the key of each manager
	keys      []string          // group keys and CIKs
	names     []string          // of each key
	keyAt     map[string]uint32
	filed     [][]bool // whether a key filed, by period and key

	codes  []string
	codeAt map[string]uint32
	counts [][]codeCount // by period and code
}

type filing struct {
	period, file int
	manager      uint32
}

// codeCount is how often a code appears in one period. filers may count a
// manager twice whose holdings are spread over several filings, never too few.
type codeCount struct {
	filers, rows uint32
	last         uint32 // the manager counted last, plus one
}

// readError says which file could not be read.
type readError struct {
	file int
	err  error
}

func (e *readError) Error() string { return e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

// readFilings picks the filings that count for each period.
func readFilings(ctx context.Context, files []*thirteenf.File, periods []time.Time) (*dataset, error) {
	var all []thirteenf.Filing
	fileOf := map[string]int{}
	upTo := make([]int, len(files)) // all[:upTo[i]] is from file i and newer ones
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		filings, err := f.Filings()
		if err != nil {
			return nil, &readError{file: i, err: err}
		}
		for j := range filings {
			if _, seen := fileOf[filings[j].Accession]; !seen {
				fileOf[filings[j].Accession] = i
				all = append(all, filings[j])
			}
		}
		upTo[i] = len(all)
	}

	d := &dataset{
		files: files, filings: map[string]filing{},
		managerAt: map[string]uint32{}, keyAt: map[string]uint32{}, codeAt: map[string]uint32{},
	}
	named := []*thirteenf.Filing{} // the filing each key's name is from
	for p, period := range periods {
		// Only the files read for this period: a stray filing in an older one must
		// not replace the holdings that are read.
		own := all[:upTo[p]]
		effective := thirteenf.Effective(own, period)
		filed := make([]bool, len(d.keys), len(d.keys)+len(effective))
		// In file order, not the map's, so that every run numbers them the same.
		for i := range own {
			f := &own[i]
			if _, ok := effective[f.Accession]; !ok {
				continue
			}
			m, ok := d.managerAt[f.CIK]
			if !ok {
				m = number(d.managerAt, f.CIK)
				d.managers = append(d.managers, d.key(f.CIK))
			}
			k := d.managers[m]
			for int(k) >= len(filed) {
				filed = append(filed, false)
			}
			filed[k] = true
			d.filings[f.Accession] = filing{period: p, file: fileOf[f.Accession], manager: m}
			if int(k) == len(named) {
				named = append(named, f)
			}
			if n := named[k]; f.Manager != "" && (n.Manager == "" ||
				cmp.Or(f.Filed.Compare(n.Filed), strings.Compare(f.Accession, n.Accession)) > 0) {
				named[k] = f
			}
		}
		d.filed = append(d.filed, filed)
	}
	for p := range d.filed {
		d.filed[p] = append(d.filed[p], make([]bool, len(d.keys)-len(d.filed[p]))...)
	}
	for k, f := range named {
		_, name := GroupOf(f.CIK)
		d.names[k] = cmp.Or(name, strings.ToValidUTF8(f.Manager, ""), "CIK "+f.CIK)
	}
	return d, nil
}

// key numbers the group key or CIK a manager is counted under.
func (d *dataset) key(cik string) uint32 {
	name, _ := GroupOf(cik)
	name = cmp.Or(name, cik)
	k, ok := d.keyAt[name]
	if !ok {
		k = number(d.keyAt, name)
		d.keys, d.names = append(d.keys, name), append(d.names, "")
	}
	return k
}

// number gives a new name the next free number.
func number(at map[string]uint32, name string) uint32 {
	n := uint32(len(at)) //nolint:gosec // G115: tens of thousands at most
	at[name] = n
	return n
}

// count reads every file once and counts each code's filers and rows.
func (d *dataset) count(ctx context.Context) error {
	d.counts = make([][]codeCount, len(d.files))
	for i := range d.files {
		err := d.rows(ctx, i, func(filing) bool { return true }, func(f filing, r *thirteenf.Row) {
			code, ok := d.codeAt[r.CUSIP]
			if !ok {
				code = number(d.codeAt, r.CUSIP)
				d.codes = append(d.codes, r.CUSIP)
			}
			for int(code) >= len(d.counts[f.period]) {
				d.counts[f.period] = append(d.counts[f.period], codeCount{})
			}
			c := &d.counts[f.period][code]
			c.rows++
			if c.last != f.manager+1 {
				c.filers++
				c.last = f.manager + 1
			}
		})
		if err != nil {
			return err
		}
	}
	for p := range d.counts {
		d.counts[p] = append(d.counts[p], make([]codeCount, len(d.codes)-len(d.counts[p]))...)
	}
	return nil
}

// rows streams the holdings in one file of the effective filings keep asks for.
func (d *dataset) rows(ctx context.Context, file int, keep func(filing) bool, fn func(filing, *thirteenf.Row)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var current filing
	err := d.files[file].Rows(func(accession string) bool {
		f, ok := d.filings[accession]
		current = f
		return ok && f.file == file && keep(f)
	}, func(r thirteenf.Row) error {
		if r.Shares > 0 && r.CUSIP != "" {
			fn(current, &r)
		}
		return nil
	})
	if err != nil {
		return &readError{file: file, err: err}
	}
	return nil
}

// widelyHeld lists the codes with at least minFilers filers in some period,
// most held first.
func (d *dataset) widelyHeld() []string {
	type ranked struct {
		code   string
		filers uint32
	}
	var top []ranked
	for i, code := range d.codes {
		most := uint32(0)
		for p := range d.counts {
			most = max(most, d.counts[p][i].filers)
		}
		if most >= minFilers {
			top = append(top, ranked{code, most})
		}
	}
	slices.SortFunc(top, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.filers, a.filers), strings.Compare(a.code, b.code))
	})
	out := make([]string, len(top))
	for i := range top {
		out[i] = top[i].code
	}
	return out
}

// stock is one symbol, with all its security codes together.
type stock struct {
	symbol, name, kind string
	cik                int64
}

// stocksOf groups the codes by symbol, in symbol order. of gives each code's
// stock, or -1. The name is that of the code held most now among those of the
// stock's kind. The company is that code's too, or else the first one found
// among the others, those of the stock's kind before the rest.
func (d *dataset) stocksOf(found map[string]Security) (stocks []stock, of []int32) {
	kinds := []string{KindCommon, KindADR, KindETF} // a symbol under several is the first
	type match struct {
		code uint32
		kind int
		sec  Security
	}
	var matches []match
	for i, code := range d.codes {
		sec, ok := found[code]
		if kind := slices.Index(kinds, sec.Kind); ok && kind >= 0 && sec.Symbol != "" {
			matches = append(matches, match{uint32(i), kind, sec})
		}
	}
	slices.SortFunc(matches, func(a, b match) int {
		return cmp.Or(
			strings.Compare(a.sec.Symbol, b.sec.Symbol),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(d.counts[0][b.code].filers, d.counts[0][a.code].filers),
			strings.Compare(a.sec.CUSIP, b.sec.CUSIP),
		)
	})
	of = slices.Repeat([]int32{-1}, len(d.codes))
	for i := range matches {
		sec := &matches[i].sec
		if n := len(stocks); n == 0 || stocks[n-1].symbol != sec.Symbol {
			stocks = append(stocks, stock{symbol: sec.Symbol, name: sec.Name, kind: sec.Kind})
		}
		s := &stocks[len(stocks)-1]
		s.cik = cmp.Or(s.cik, sec.CIK)
		of[matches[i].code] = int32(len(stocks) - 1) //nolint:gosec // G115: see number
	}
	return stocks, of
}

// joinRetired gives a stock back the code it had before a change that OpenFIGI
// no longer knows, as after a reverse split, and counts the codes joined.
//
// It looks for an issuer whose filers went, between two periods, from a code
// OpenFIGI does not know to the one new code of a common stock. A few may be
// early or late. Any other code that could be the stock's old or new one blocks
// the join: one that is unknown, or an old one with the stock's own symbol. An
// old code known as another stock, or any code known as none, such as a warrant,
// does not.
func (d *dataset) joinRetired(found map[string]Security, of []int32) int {
	const issuer = 6 // the first characters of a code name the issuer
	byIssuer := map[string][]int{}
	for i, code := range d.codes {
		if len(code) > issuer {
			byIssuer[code[:issuer]] = append(byIssuer[code[:issuer]], i)
		}
	}
	joined := map[int]int32{}
	for p := range len(d.counts) - 1 {
		for _, codes := range byIssuer {
			before, after, ok := d.retired(codes, d.counts[p+1], d.counts[p], found, of)
			if _, done := joined[before]; ok && !done { // the newest change counts
				joined[before] = of[after]
			}
		}
	}
	for code, stock := range joined {
		of[code] = stock
	}
	return len(joined)
}

// few reports that a number of filers is at most a quarter of another.
func few[T int | uint32](filers, of T) bool { return filers*4 <= of }

// left reports that a code's filers, at least that many, are nearly all in one
// of two periods.
func left(in, out codeCount, least uint32) bool {
	return in.filers >= least && few(out.filers, in.filers)
}

// unknown reports that OpenFIGI does not know a code. One it refused, without
// an older answer, is missing.
func (d *dataset) unknown(code int, found map[string]Security) bool {
	sec, known := found[d.codes[code]]
	return !known || sec.Kind == KindUnknown
}

// retired finds the old and the new code of one stock among an issuer's codes,
// from the older and the newer period's counts.
func (d *dataset) retired(codes []int, older, newer []codeCount, found map[string]Security, of []int32) (before, after int, ok bool) {
	before, after = -1, -1
	for _, i := range codes {
		if !left(newer[i], older[i], minFilers) {
			continue
		}
		switch {
		case d.unknown(i, found):
			return 0, 0, false
		case of[i] >= 0 && found[d.codes[i]].Kind == KindCommon:
			if after >= 0 {
				return 0, 0, false
			}
			after = i
		}
	}
	if after < 0 {
		return 0, 0, false
	}
	for _, i := range codes {
		if i == after || older[i].filers < minFilers || (!d.unknown(i, found) && of[i] != of[after]) {
			continue
		}
		if before >= 0 {
			return 0, 0, false
		}
		before = i
	}
	ok = before >= 0 && d.unknown(before, found) && left(older[before], newer[before], minFilers) &&
		older[before].filers > older[after].filers && newer[before].filers < newer[after].filers
	return before, after, ok
}

// position is what one manager holds of one unit: a stock, or a code that is
// none and only counts towards the manager's book. Stocks have the first
// numbers.
type position struct {
	unit, manager uint32
	shares, value int64
}

// quarter is one period's positions, by unit and manager, each once.
type quarter struct {
	positions []position
	first     []int     // stock s has positions[first[s]:first[s+1]]
	price     []float64 // of each stock, 0 when unknown
	// worth is the value of each key's positions in units with a trusted price.
	// It is nil for a quarter loaded without books. Doubtful positions are not
	// in it unless confirmed.
	worth  []float64
	doubts map[int][]doubt // by stock
	// thousands says, by manager, who gives values in thousands.
	thousands []bool
}

// load reads a period's positions in the stocks, and with books also those in
// every other code that has enough filers.
func (d *dataset) load(ctx context.Context, period int, stocks int, of []int32, books bool) (*quarter, error) {
	const skip = math.MaxUint32
	units := make([]uint32, len(d.codes))
	rows := 0
	for code, c := range d.counts[period] {
		switch {
		case of[code] >= 0:
			units[code] = uint32(of[code])
		case books && c.filers >= minFilers:
			units[code] = uint32(stocks + code) //nolint:gosec // G115: see number
		default:
			units[code] = skip
			continue
		}
		rows += int(c.rows)
	}

	// Counted before, so the slice never grows, which would double the peak.
	positions := make([]position, 0, rows)
	for file := range period + 1 {
		err := d.rows(ctx, file, func(f filing) bool { return f.period == period }, func(f filing, r *thirteenf.Row) {
			if unit := units[d.codeAt[r.CUSIP]]; unit != skip {
				positions = append(positions, position{unit, f.manager, r.Shares, r.Value})
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return d.quarter(merge(positions), stocks, books), nil
}

// merge sorts the positions and adds up those of one manager in one unit.
func merge(positions []position) []position {
	slices.SortFunc(positions, func(a, b position) int {
		return cmp.Or(cmp.Compare(a.unit, b.unit), cmp.Compare(a.manager, b.manager))
	})
	n := 0
	for _, p := range positions {
		if n > 0 && positions[n-1].unit == p.unit && positions[n-1].manager == p.manager {
			positions[n-1].shares += p.shares
			positions[n-1].value += p.value
			continue
		}
		positions[n] = p
		n++
	}
	if n > cap(positions)*3/4 {
		return positions[:n]
	}
	return slices.Clone(positions[:n]) // lets the larger one go
}

// quarter finds where each stock is, and the prices.
func (d *dataset) quarter(positions []position, stocks int, books bool) *quarter {
	q := &quarter{positions: positions, first: make([]int, stocks+1), price: make([]float64, stocks), doubts: map[int][]doubt{}}
	if books {
		q.worth = make([]float64, len(d.keys))
	}
	next := 0 // the first stock without a start yet
	var points []PricePoint
	for start := 0; start < len(positions); {
		unit := positions[start].unit
		end := start
		points = points[:0]
		for ; end < len(positions) && positions[end].unit == unit; end++ {
			points = append(points, PricePoint{Value: positions[end].value, Shares: positions[end].shares})
		}
		for ; next < stocks && next <= int(unit); next++ {
			q.first[next] = start
		}
		price := MedianPrice(points)
		if int(unit) < stocks {
			q.price[unit] = price
			q.first[stocks] = end
		} else if books {
			d.addWorth(q, positions[start:end], price, nil)
		}
		start = end
	}
	for ; next < stocks; next++ {
		q.first[next] = q.first[stocks]
	}

	q.thousands = d.inThousands(q)
	for s := range stocks {
		doubts := doubtful(q.of(s), q.price[s], q.thousands)
		if len(doubts) > 0 {
			q.doubts[s] = doubts
		}
		if books {
			d.addWorth(q, q.of(s), q.price[s], doubts)
		}
	}
	return q
}

// addWorth adds the positions in one unit to what their keys hold in all, other
// than the doubtful ones. With few filers the price is not trusted.
func (d *dataset) addWorth(q *quarter, positions []position, price float64, doubts []doubt) {
	if len(positions) < minFilers {
		return
	}
	for _, p := range positions {
		if !amongDoubts(doubts, p.manager) {
			q.worth[d.managers[p.manager]] += float64(p.shares) * price
		}
	}
}

// of is the stock's positions, one for each manager.
func (q *quarter) of(stock int) []position {
	return q.positions[q.first[stock]:q.first[stock+1]]
}

// holdings fills into with the shares each key holds of the stock.
func (d *dataset) holdings(q *quarter, stock int, into map[string]int64) {
	clear(into)
	for _, p := range q.of(stock) {
		into[d.keys[d.managers[p.manager]]] += p.shares
	}
}

// hasFiled reports which keys filed for a period, other than those in except.
func (d *dataset) hasFiled(period int, except []string) func(key string) bool {
	return func(key string) bool { return d.filed[period][d.keyAt[key]] && !slices.Contains(except, key) }
}
