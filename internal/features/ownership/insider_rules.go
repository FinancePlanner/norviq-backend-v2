package ownership

import (
	"bytes"
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/platform/edgar/insiders"
)

// What a trade in a filing is worth to us. Only a counted one is in a total.
const (
	statusCounted = "counted"
	// statusReplaced is a trade that an amendment has corrected.
	statusReplaced = "replaced"
	// statusDuplicate is a trade that counts in another filing.
	statusDuplicate = "duplicate"
	// statusUnclear is a trade in an amendment that has fewer trades than its
	// original and none like this one.
	statusUnclear = "unclear"
	// statusNotCommon is a trade in notes, preferred shares and the like.
	statusNotCommon = "not_common"
	// statusContradictory is a sale marked as acquired or a purchase marked as
	// disposed of.
	statusContradictory = "contradictory"
)

// Whose trade it is.
const (
	roleInsider    = "insider"
	roleTenPercent = "ten_percent"
	roleOther      = "other"
)

// maxPriceTimes is how far a trade's price may be from the stock's, either way.
// Beyond that it is a mistake, such as the total in the place of the price. The
// bit more lets in a price of exactly 20 times, which binary numbers can miss.
const maxPriceTimes = 20 * (1 + 1e-9)

// quarterPrice is the price of a stock at the end of a quarter. A company with
// several classes has one for each.
type quarterPrice struct {
	Period time.Time
	Price  float64
}

// verdict is what the rules say about one trade of a filing.
type verdict struct {
	Accession    string
	Line         int
	Status, Role string
	// ValueOK says that the price is believable. It says nothing about whether
	// the trade counts.
	ValueOK bool
}

// insiderRow is a trade of a filing on its way to a verdict.
type insiderRow struct {
	insiders.Trade
	accession    string
	owners       []insiders.Owner
	status, role string
}

type insiderFiling struct {
	*insiders.Filing
	rows []*insiderRow
}

// insiderReport is a Form 4 or 5 as its amendments have left it. An amendment
// without a known original stands in for it.
type insiderReport struct {
	owners []insiders.Owner
	// filedOn is the day of the original, zero when that is not known.
	filedOn time.Time
	// alsoNamed are other days by which an amendment can mean this report.
	alsoNamed []time.Time
	// rows are the trades as they are now.
	rows []*insiderRow
}

// settle decides for every trade in the filings of one company whether it
// counts, whose it is and whether its price is believable. It needs all known
// filings of the company, as they correct and repeat each other. The verdicts
// are in the order of accession number and line, and do not depend on the order
// of the filings.
func settle(filings []insiders.Filing, prices []quarterPrice) []verdict {
	all := eachFilingOnce(filings)
	reports := applyAmendments(all)
	for _, rep := range reports {
		for _, r := range rep.rows {
			r.status = statusByItself(r.Trade)
		}
	}
	mergeSameTrades(reports)

	var out []verdict
	for _, f := range all {
		for _, r := range f.rows {
			out = append(out, verdict{r.accession, r.Line, r.status, r.role, believablePrice(r.Trade, prices)})
		}
	}
	return out
}

// eachFilingOnce lists the Forms 4 and 5 and their amendments by accession
// number. A Form 3 has no trades. Of two copies that differ it takes the same
// one each time.
func eachFilingOnce(filings []insiders.Filing) []*insiderFiling {
	content := func(f insiders.Filing) []byte {
		b, _ := json.Marshal(f) // fails only on NaN and infinity, which no reader lets in
		return b
	}
	sorted := slices.Clone(filings)
	for i := range sorted {
		f := &sorted[i]
		f.Trades = slices.SortedStableFunc(slices.Values(f.Trades), func(a, b insiders.Trade) int { return cmp.Compare(a.Line, b.Line) })
		f.Owners = slices.SortedStableFunc(slices.Values(f.Owners), func(a, b insiders.Owner) int { return cmp.Compare(a.CIK, b.CIK) })
	}
	slices.SortFunc(sorted, func(a, b insiders.Filing) int {
		if c := cmp.Compare(a.Accession, b.Accession); c != 0 {
			return c
		}
		return bytes.Compare(content(a), content(b))
	})

	var out []*insiderFiling
	for i := range sorted {
		f := &sorted[i]
		if i > 0 && f.Accession == sorted[i-1].Accession || f.Form == "3" || f.Form == "3/A" {
			continue
		}
		filing := &insiderFiling{Filing: f}
		for _, t := range f.Trades {
			filing.rows = append(filing.rows, &insiderRow{
				Trade: t, accession: f.Accession, owners: f.Owners, status: statusCounted, role: roleOf(f.Owners),
			})
		}
		out = append(out, filing)
	}
	return out
}

// applyAmendments goes through the amendments by the day they were filed. One
// with as many trades as the report has now, or more, is taken for the whole
// report. One with fewer corrects the trades it mentions and says nothing about
// the others. One without trades is about something else, such as derivatives.
func applyAmendments(filings []*insiderFiling) []*insiderReport {
	var reports []*insiderReport
	var amendments []*insiderFiling
	for _, f := range filings {
		if strings.HasSuffix(f.Form, "/A") {
			amendments = append(amendments, f)
		} else {
			reports = append(reports, &insiderReport{owners: f.Owners, filedOn: f.FiledOn, rows: f.rows})
		}
	}
	slices.SortStableFunc(amendments, func(a, b *insiderFiling) int { return a.FiledOn.Compare(b.FiledOn) })

	for _, a := range amendments {
		rep := amendedReport(a, reports)
		switch {
		case rep == nil && len(a.rows) == 0:
			continue
		case rep == nil:
			rep = &insiderReport{owners: a.Owners, rows: a.rows}
			if a.OriginalFiledOn != nil {
				rep.alsoNamed = append(rep.alsoNamed, *a.OriginalFiledOn)
			}
			reports = append(reports, rep)
		case len(a.rows) == 0:
		case len(a.rows) >= len(rep.rows):
			rep.replaceAll(a.rows)
		default:
			rep.replaceSome(a.rows)
		}
		rep.alsoNamed = append(rep.alsoNamed, a.FiledOn)
	}
	return reports
}

// amendedReport finds the report that an amendment is about. The amendment gives
// only the day its original was filed. The answer is nil when no report fits, or
// several do equally well.
//
// The day can be wrong, so an original that would be replaced as a whole must
// have a trade in common with the amendment. Some filers give the day of an
// earlier amendment, and an original can be older than all we have. So if the
// original does not fit, a report that is known by that day in another way is
// taken when a trade of equal day and code is in both. That is also where a
// second amendment goes if the first one did not fit the original. Otherwise the
// corrected trade would count beside the wrong one.
//
// Two known errors, where the old trades count beside the corrected ones: an
// amendment that corrects both the day and the number of shares, and one that
// fits two originals equally well, which replaces neither.
func amendedReport(a *insiderFiling, reports []*insiderReport) *insiderReport {
	if a.OriginalFiledOn == nil {
		return nil
	}
	var originals, others []*insiderReport
	for _, rep := range reports {
		switch {
		case !ownerInCommon(rep.owners, a.Owners):
		case rep.filedOn.Equal(*a.OriginalFiledOn):
			originals = append(originals, rep)
		case slices.ContainsFunc(rep.alsoNamed, a.OriginalFiledOn.Equal) && anyPair(rep.rows, a.rows, equalDayAndCode):
			others = append(others, rep)
		}
	}
	original := mostAlike(originals, a.rows)
	if original != nil && (len(a.rows) == 0 || anyPair(original.rows, a.rows, equalDayAndCode) || anyPair(original.rows, a.rows, equalShares)) {
		return original
	}
	if other := mostAlike(others, a.rows); other != nil {
		return other
	}
	if original != nil && len(a.rows) < len(original.rows) {
		return original
	}
	return nil
}

// mostAlike is the only report, or the one with most trades of equal day, code
// and shares. It is nil when two have as many.
func mostAlike(reports []*insiderReport, rows []*insiderRow) *insiderReport {
	if len(reports) == 1 {
		return reports[0]
	}
	var best *insiderReport
	most := -1
	for _, rep := range reports {
		switch n := equalTrades(rep.rows, rows); {
		case n > most:
			best, most = rep, n
		case n == most:
			best = nil
		}
	}
	return best
}

// equalTrades counts the pairs of equal day, code and shares, each row in one
// pair at most.
func equalTrades(a, b []*insiderRow) int {
	type trade struct{ day, code, shares string }
	of := func(r *insiderRow) trade { return trade{dayOf(r.Trade), r.Code, printed(r.Shares)} }
	left := map[trade]int{}
	for _, r := range a {
		left[of(r)]++
	}
	n := 0
	for _, r := range b {
		if left[of(r)] > 0 {
			left[of(r)]--
			n++
		}
	}
	return n
}

// anyPair says whether a row of a and one of b are alike.
func anyPair(a, b []*insiderRow, alike func(a, b insiders.Trade) bool) bool {
	return slices.ContainsFunc(a, func(x *insiderRow) bool {
		return slices.ContainsFunc(b, func(y *insiderRow) bool { return alike(x.Trade, y.Trade) })
	})
}

func equalDay(a, b insiders.Trade) bool { return dayOf(a) == dayOf(b) }

func equalDayAndCode(a, b insiders.Trade) bool { return equalDay(a, b) && a.Code == b.Code }

func equalShares(a, b insiders.Trade) bool { return printed(a.Shares) == printed(b.Shares) }

// equalPrice and equalAfter are false when a filing leaves the amount out.
func equalPrice(a, b insiders.Trade) bool {
	return a.Price != nil && b.Price != nil && printed(*a.Price) == printed(*b.Price)
}

func equalAfter(a, b insiders.Trade) bool {
	return a.After != nil && b.After != nil && printed(*a.After) == printed(*b.After)
}

func ownerInCommon(a, b []insiders.Owner) bool {
	return slices.ContainsFunc(a, func(x insiders.Owner) bool {
		return slices.ContainsFunc(b, func(y insiders.Owner) bool { return x.CIK == y.CIK })
	})
}

func (rep *insiderReport) replaceAll(rows []*insiderRow) {
	for _, old := range rep.rows {
		old.status = statusReplaced
	}
	rep.rows = rows
}

// replaceSome puts each row in the place of one of the same security. Day and
// code are equal, or else one of the two, the shares and the shares held
// afterwards, because then the other was corrected. The closest pairs are made
// first, so that a row with new shares does not take the place of a trade that
// another row repeats as it was.
func (rep *insiderReport) replaceSome(rows []*insiderRow) {
	now := slices.Clone(rep.rows)
	taken := make([]bool, len(rep.rows))
	for _, alike := range []func(a, b insiders.Trade) bool{
		func(a, b insiders.Trade) bool {
			return equalDayAndCode(a, b) && equalShares(a, b) && equalPrice(a, b)
		},
		func(a, b insiders.Trade) bool { return equalDayAndCode(a, b) && equalShares(a, b) },
		func(a, b insiders.Trade) bool { return equalDayAndCode(a, b) && equalPrice(a, b) },
		equalDayAndCode,
		func(a, b insiders.Trade) bool {
			return equalShares(a, b) && equalAfter(a, b) && (equalDay(a, b) || a.Code == b.Code)
		},
	} {
		var left []*insiderRow
		for _, r := range rows {
			place := -1
			for i, old := range rep.rows {
				if !taken[i] && old.Security == r.Security && alike(old.Trade, r.Trade) {
					place = i
					break
				}
			}
			if place < 0 {
				left = append(left, r)
				continue
			}
			taken[place], now[place] = true, r
			rep.rows[place].status = statusReplaced
		}
		rows = left
	}
	for _, r := range rows {
		r.status = statusUnclear
	}
	rep.rows = now
}

var (
	otherSecurity  = regexp.MustCompile(`(?i)\b(notes?|bonds?|debentures?|warrants?|preferred|preferences?|options?)\b`)
	commonSecurity = regexp.MustCompile(`(?i)\b(common|ordinary)\b`)
)

// statusByItself judges a trade without looking at any other.
func statusByItself(t insiders.Trade) string {
	switch {
	case otherSecurity.MatchString(t.Security) && !commonSecurity.MatchString(t.Security):
		return statusNotCommon
	case t.Code == "P" && !t.Acquired, t.Code == "S" && t.Acquired:
		return statusContradictory
	}
	return statusCounted
}

// tradeKey is what two filings have in common when they report the same trade.
// The title is not in it, because everyone writes their own.
type tradeKey struct {
	day, code            string
	acquired             bool
	shares, price, after string
}

// keyOf has no answer when the filing leaves out the price or the shares held
// afterwards: too little is left to tell two trades apart.
func keyOf(t insiders.Trade) (tradeKey, bool) {
	if t.Price == nil || t.After == nil {
		return tradeKey{}, false
	}
	return tradeKey{dayOf(t), t.Code, t.Acquired, printed(t.Shares), printed(*t.Price), printed(*t.After)}, true
}

// lot is one of the trades that have equal amounts. Those that count are kept
// apart from those that are not common.
type lot struct {
	tradeKey
	status string
	nth    int
}

// mergeSameTrades makes trades that stand in several reports count once, in the
// filing with the lowest accession number.
//
// If only one of two such filings is amended, the other still has the old
// amounts. They count beside the corrected ones.
func mergeSameTrades(reports []*insiderReport) {
	for _, rows := range sortIntoLots(reports) {
		for _, trade := range linkedRows(rows) {
			var owners []insiders.Owner
			for _, r := range trade {
				owners = append(owners, r.owners...)
			}
			first := slices.MinFunc(trade, func(a, b *insiderRow) int { return cmp.Compare(a.accession, b.accession) })
			for _, r := range trade {
				r.role = roleOf(owners)
				if r != first {
					r.status = statusDuplicate
				}
			}
		}
	}
}

// sortIntoLots puts rows together that can be the same trade. Equal rows of one
// report are separate lots: the first is compared with the first of another
// filer, the second with the second.
//
// A form has at most 30 rows, so a long report goes on in a second filing. The
// lots of a filer who has a trade more than once in a filing are therefore
// numbered through all filings of the same owners. Those that have the trade only
// once repeat each other and share a number.
//
// Accepted: an exact repeat of a filing that holds equal lots counts twice, and
// so does an amendment that stands alone and repeats them.
func sortIntoLots(reports []*insiderReport) map[lot][]*insiderRow {
	type trade struct {
		filer string
		lot
	}
	lots := map[lot][]*insiderRow{}
	last, shared := map[trade]int{}, map[trade]int{}
	for _, rep := range reports {
		filer := filerOf(rep.owners)
		equal := map[lot][]*insiderRow{}
		for _, r := range rep.rows {
			if key, ok := keyOf(r.Trade); ok && r.status != statusContradictory {
				l := lot{tradeKey: key, status: r.status}
				equal[l] = append(equal[l], r)
			}
		}
		for l, rows := range equal {
			t := trade{filer, l}
			if len(rows) == 1 {
				if shared[t] == 0 {
					last[t]++
					shared[t] = last[t]
				}
				l.nth = shared[t]
				lots[l] = append(lots[l], rows[0])
				continue
			}
			for _, r := range rows {
				last[t]++
				l.nth = last[t]
				lots[l] = append(lots[l], r)
			}
		}
	}
	return lots
}

// filerOf names the owners of a filing together. They are in the order of their
// numbers.
func filerOf(owners []insiders.Owner) string {
	var b strings.Builder
	for _, o := range owners {
		b.WriteString(strconv.FormatInt(o.CIK, 10) + " ")
	}
	return b.String()
}

// linkedRows splits rows with equal amounts into trades. Two rows that are not
// the same trade by themselves are when a third one links them.
func linkedRows(rows []*insiderRow) [][]*insiderRow {
	var trades [][]*insiderRow
	for _, r := range rows {
		linked := []*insiderRow{r}
		var others [][]*insiderRow
		for _, trade := range trades {
			if linksTo(r, trade) {
				linked = append(linked, trade...)
			} else {
				others = append(others, trade)
			}
		}
		others = append(others, linked)
		trades = others
	}
	return trades
}

func linksTo(r *insiderRow, trade []*insiderRow) bool {
	return slices.ContainsFunc(trade, func(other *insiderRow) bool { return !separatePeople(r, other) })
}

// separatePeople tells two trades with equal amounts apart: those of officers or
// directors who each hold the shares themselves. Two directors who buy the same
// number from nothing are an example. Anyone else with equal numbers reports the
// same shares, as a fund and its manager do.
func separatePeople(a, b *insiderRow) bool {
	return a.Direct && b.Direct && onlyInsiders(a.owners) && onlyInsiders(b.owners) && !ownerInCommon(a.owners, b.owners)
}

func onlyInsiders(owners []insiders.Owner) bool {
	return len(owners) > 0 && !slices.ContainsFunc(owners, func(o insiders.Owner) bool { return !isInsider(o) })
}

func isInsider(o insiders.Owner) bool { return o.Officer || o.Director }

// roleOf says whose trade it is. Beside an owner who is only a 10% owner, the
// shares are normally that owner's and not the insider's.
func roleOf(owners []insiders.Owner) string {
	switch {
	case slices.ContainsFunc(owners, func(o insiders.Owner) bool { return o.TenPercent && !isInsider(o) }):
		return roleTenPercent
	case slices.ContainsFunc(owners, isInsider):
		return roleInsider
	}
	return roleOther
}

// believablePrice compares a trade's price with those of the quarter nearest to
// it. The price of any class will do, because a filing's title does not say
// reliably which class it is. Without a quarter no price is believable.
func believablePrice(t insiders.Trade, prices []quarterPrice) bool {
	if t.Price == nil || *t.Price <= 0 {
		return false
	}
	quarter := nearestQuarter(t.On, prices)
	return slices.ContainsFunc(prices, func(q quarterPrice) bool {
		return q.Period.Equal(quarter) && *t.Price >= q.Price/maxPriceTimes && *t.Price <= q.Price*maxPriceTimes
	})
}

// nearestQuarter is the last one that ended by the given day, or the first one
// after it.
func nearestQuarter(on time.Time, prices []quarterPrice) time.Time {
	var before, after time.Time
	for _, q := range prices {
		switch {
		case !q.Period.After(on):
			if q.Period.After(before) {
				before = q.Period
			}
		case after.IsZero() || q.Period.Before(after):
			after = q.Period
		}
	}
	if before.IsZero() {
		return after
	}
	return before
}

func dayOf(t insiders.Trade) string { return t.On.Format(time.DateOnly) }

// printed is an amount with 2 decimals, as the quarterly file has it. Amounts
// are equal when they print the same.
func printed(amount float64) string { return strconv.FormatFloat(amount, 'f', 2, 64) }
