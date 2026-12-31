package ownership

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"norviq-api/internal/platform/edgar/insiders"
)

// The owners in these tests are invented, and so are all accession numbers.
func officer(n int64) insiders.Owner { return insiders.Owner{CIK: 9000000000 + n, Officer: true} }

func director(n int64) insiders.Owner { return insiders.Owner{CIK: 9000000000 + n, Director: true} }

func tenPercent(n int64) insiders.Owner {
	return insiders.Owner{CIK: 9000000000 + n, TenPercent: true}
}

func outsider(n int64) insiders.Owner { return insiders.Owner{CIK: 9000000000 + n} }

func by(owners ...insiders.Owner) []insiders.Owner { return owners }

func accession(n int) string { return fmt.Sprintf("9000000001-26-%06d", n) }

// form4 is Form 4 number n.
func form4(n int, filedOn string, owners []insiders.Owner, trades ...insiders.Trade) insiders.Filing {
	for i := range trades {
		trades[i].Line = i + 1
	}
	return insiders.Filing{Accession: accession(n), Form: "4", FiledOn: day(filedOn), Owners: owners, Trades: trades}
}

// form4A is a Form 4/A, which names the day its original was filed.
func form4A(n int, filedOn, original string, owners []insiders.Owner, trades ...insiders.Trade) insiders.Filing {
	f := form4(n, filedOn, owners, trades...)
	f.Form, f.OriginalFiledOn = "4/A", new(day(original))
	return f
}

const commonStock = "Common Stock"

// sold is a sale of common stock held directly, and bought a purchase.
func sold(on string, shares, price, after float64) insiders.Trade {
	return insiders.Trade{On: day(on), Code: "S", Security: commonStock, Shares: shares, Price: &price, After: &after, Direct: true}
}

func bought(on string, shares, price, after float64) insiders.Trade {
	t := sold(on, shares, price, after)
	t.Code, t.Acquired = "P", true
	return t
}

// other is shares received in another way, code J.
func other(on string, shares, price, after float64) insiders.Trade {
	return changed(bought(on, shares, price, after), func(t *insiders.Trade) { t.Code = "J" })
}

func changed(t insiders.Trade, change func(*insiders.Trade)) insiders.Trade {
	change(&t)
	return t
}

func noAfter(t insiders.Trade) insiders.Trade {
	return changed(t, func(t *insiders.Trade) { t.After = nil })
}

func indirect(t insiders.Trade) insiders.Trade {
	return changed(t, func(t *insiders.Trade) { t.Direct = false })
}

func titled(security string, t insiders.Trade) insiders.Trade {
	return changed(t, func(t *insiders.Trade) { t.Security = security })
}

type insiderCase struct {
	filings []insiders.Filing
	// want has a line for every trade: number of the filing, line, status, role.
	want []string
}

func linesOfVerdicts(verdicts []verdict) []string {
	lines := make([]string, len(verdicts))
	for i, v := range verdicts {
		lines[i] = fmt.Sprintf("%s.%d %s %s", v.Accession[len(v.Accession)-3:], v.Line, v.Status, v.Role)
	}
	return lines
}

// Days that most cases use: a trade, the day it is filed, and later ones.
const (
	traded  = "2026-08-03"
	filing1 = "2026-08-05"
	filing2 = "2026-08-12"
	filing3 = "2026-08-19"
)

var amendmentCases = map[string]insiderCase{
	"as many rows": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 11, 850)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 900), sold(traded, 50, 11, 850)),
		},
		[]string{"001.1 replaced insider", "001.2 replaced insider", "002.1 counted insider", "002.2 counted insider"},
	},
	"more rows": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 11, 850)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider", "002.2 counted insider"},
	},
	"original without rows": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1))),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
		},
		[]string{"002.1 counted insider"},
	},
	// The first of these rows would take the place of any, and must leave the
	// others theirs.
	"fewer rows": {
		[]insiders.Filing{
			form4(
				1, filing1, by(officer(1)),
				sold(traded, 100, 10, 900), sold(traded, 200, 11, 700), sold(traded, 200, 12, 500), sold(traded, 300, 13, 200), sold(traded, 10, 14, 190),
			),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 7, 7, 893), sold(traded, 301, 13, 199), sold(traded, 200, 12, 501)),
		},
		[]string{
			"001.1 replaced insider", "001.2 counted insider", "001.3 replaced insider", "001.4 replaced insider", "001.5 counted insider",
			"002.1 counted insider", "002.2 counted insider", "002.3 counted insider",
		},
	},
	"fewer rows, equal shares before equal price": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 200, 11, 700), sold(traded, 300, 12, 400)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 200, 12, 700)),
		},
		[]string{"001.1 counted insider", "001.2 replaced insider", "001.3 counted insider", "002.1 counted insider"},
	},
	"fewer rows, another day, code or security": {
		[]insiders.Filing{
			form4(
				1, filing1, by(officer(1)),
				sold(traded, 100, 10, 900), sold(traded, 200, 11, 700), sold(traded, 300, 12, 400), sold(traded, 400, 13, 0),
			),
			form4A(
				2, filing2, filing1, by(officer(1)),
				sold("2026-08-04", 101, 10, 900), bought(traded, 201, 11, 700), titled("Class B Common Stock", sold(traded, 300, 12, 400)),
			),
		},
		[]string{
			"001.1 counted insider", "001.2 counted insider", "001.3 counted insider", "001.4 counted insider",
			"002.1 unclear insider", "002.2 unclear insider", "002.3 unclear insider",
		},
	},
	// The day or the code can be what was wrong, but not both.
	"fewer rows, the day or the code corrected": {
		[]insiders.Filing{
			form4(
				1, filing1, by(officer(1)),
				sold(traded, 100, 10, 900), sold(traded, 200, 11, 700), sold(traded, 300, 12, 400), sold(traded, 400, 13, 0),
			),
			form4A(
				2, filing2, filing1, by(officer(1)),
				sold("2026-08-04", 100, 10.5, 900), bought(traded, 200, 11, 700), bought("2026-08-04", 300, 12, 400),
			),
		},
		[]string{
			"001.1 replaced insider", "001.2 replaced insider", "001.3 counted insider", "001.4 counted insider",
			"002.1 counted insider", "002.2 counted insider", "002.3 unclear insider",
		},
	},
	"fewer rows, another day and no shares afterwards": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), noAfter(sold(traded, 100, 10, 0)), sold(traded, 200, 11, 700)),
			form4A(2, filing2, filing1, by(officer(1)), noAfter(sold("2026-08-04", 100, 10, 0))),
		},
		[]string{"001.1 counted insider", "001.2 counted insider", "002.1 unclear insider"},
	},
	// The first row would also fit the trade that the second one repeats.
	"fewer rows, a corrected day after closer pairs": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold("2026-08-04", 50, 10, 850), sold("2026-08-04", 60, 10, 790)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-01", 100, 10, 900), sold(traded, 100, 11, 900)),
		},
		[]string{
			"001.1 replaced insider", "001.2 counted insider", "001.3 counted insider",
			"002.1 unclear insider", "002.2 counted insider",
		},
	},
	"as many rows, another day but equal shares": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), bought("2026-08-04", 100, 10, 1100)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider"},
	},
	"as many rows, nothing in common": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), bought("2026-08-04", 70, 10, 970)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-04", 80, 10, 890), bought(traded, 90, 10, 980)),
		},
		[]string{"001.1 counted insider", "001.2 counted insider", "002.1 counted insider", "002.2 counted insider"},
	},
	"fewer rows, nothing in common": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 10, 850)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-04", 80, 10, 770)),
		},
		[]string{"001.1 counted insider", "001.2 counted insider", "002.1 unclear insider"},
	},
	// The first amendment has nothing of the original and stands alone.
	"a second amendment, about the first": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 10, 850)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-04", 80, 10, 770), sold("2026-08-04", 90, 10, 680)),
			form4A(3, filing3, filing1, by(officer(1)), sold("2026-08-04", 80, 12, 770)),
		},
		[]string{
			"001.1 counted insider", "001.2 counted insider", "002.1 replaced insider", "002.2 counted insider",
			"003.1 counted insider",
		},
	},
	"a second amendment, about the original": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-04", 80, 10, 820)),
			form4A(3, filing3, filing1, by(officer(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider", "003.1 counted insider"},
	},
	"a second amendment, about neither": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), sold("2026-08-04", 80, 10, 820)),
			form4A(3, filing2, filing1, by(officer(1)), sold("2026-08-01", 70, 10, 750)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider", "003.1 counted insider"},
	},
	"a second amendment after a tie": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 800)),
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 11, 800)),
			form4A(4, filing3, filing1, by(officer(1)), sold(traded, 100, 12, 800)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider", "003.1 replaced insider", "004.1 counted insider"},
	},
	// The original has two equal lots and one is mentioned: still two trades,
	// though they now stand in two filings.
	"fewer rows, one of two equal lots": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 replaced insider", "001.2 counted insider", "002.1 counted insider"},
	},
	"no rows": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1))),
		},
		[]string{"001.1 counted insider"},
	},
	"several originals, one fits best": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 11, 850)),
			form4(2, filing1, by(officer(1)), sold(traded, 70, 10, 780), sold(traded, 80, 10, 700)),
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 70, 12, 780), sold(traded, 80, 12, 700)),
		},
		[]string{
			"001.1 counted insider", "001.2 counted insider", "002.1 replaced insider", "002.2 replaced insider",
			"003.1 counted insider", "003.2 counted insider",
		},
	},
	"several originals, a tie": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 800)),
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 800)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider", "003.1 duplicate insider"},
	},
	"no original": {
		[]insiders.Filing{form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900))},
		[]string{"002.1 counted insider"},
	},
	"no original, a repeat": {
		[]insiders.Filing{
			form4(1, "2026-08-04", by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider"},
	},
	"original of another owner": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(2)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	"one owner in common": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1), tenPercent(2)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(tenPercent(2), tenPercent(3)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced ten_percent", "002.1 counted ten_percent"},
	},
	"Form 5": {
		[]insiders.Filing{
			formed("5", form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900))),
			formed("5/A", form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 900))),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider"},
	},
	"Form 3 changes nothing": {
		[]insiders.Filing{
			formed("3", form4(1, filing1, by(officer(1)))),
			formed("3/A", form4A(2, filing2, filing1, by(officer(1)))),
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
		},
		[]string{"003.1 counted insider"},
	},
	"filed on the day of the original": {
		[]insiders.Filing{
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(1, filing1, filing1, by(officer(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 counted insider", "002.1 replaced insider"},
	},
	"naming no day": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			unnamed(form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 900))),
			unnamed(form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 13, 900))),
		},
		[]string{"001.1 counted insider", "002.1 counted insider", "003.1 counted insider"},
	},
	// Each names the day the other was filed. The first has no original.
	"naming each other": {
		[]insiders.Filing{
			form4A(1, filing1, filing2, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider"},
	},
	"naming their own day": {
		[]insiders.Filing{
			form4A(1, filing2, filing2, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing2, by(officer(1)), sold(traded, 100, 12, 900)),
			form4A(3, filing2, filing2, by(officer(1)), sold("2026-08-10", 100, 12, 800)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider", "003.1 counted insider"},
	},
	"same original, not known": {
		[]insiders.Filing{
			form4A(1, filing2, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing3, filing1, by(officer(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider"},
	},
	// LVWR in 2026q3: the second amendment names the day of the first.
	"naming an earlier amendment": {
		[]insiders.Filing{
			form4A(1, "2026-09-08", "2026-07-31", by(officer(1)), sold("2026-09-03", 10732, 2.38, 110608)),
			form4A(2, "2026-09-15", "2026-09-08", by(officer(1)), sold("2026-09-03", 10732, 1.15, 110608)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider"},
	},
	"naming an earlier amendment without rows": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)),
			form4A(2, filing2, filing1, by(officer(1))),
			form4A(3, filing3, filing2, by(officer(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced insider", "003.1 counted insider"},
	},
}

func formed(form string, f insiders.Filing) insiders.Filing {
	f.Form = form
	return f
}

func unnamed(f insiders.Filing) insiders.Filing {
	f.OriginalFiledOn = nil
	return f
}

func filed4(trade insiders.Trade) insiderCase {
	return insiderCase{filings: []insiders.Filing{form4(1, filing1, by(officer(1)), trade)}}
}

func (c insiderCase) expect(want ...string) insiderCase {
	c.want = want
	return c
}

var securityCases = map[string]insiderCase{
	"notes":             filed4(titled("3.00% Series B Senior Secured Notes Due July 22, 2026", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"bond":              filed4(titled("Convertible Bond", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"debentures":        filed4(titled("8% debentures", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"warrants":          filed4(titled("Public Warrants", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"preferred":         filed4(titled("7.875% Series D Preferred Stock", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"preference":        filed4(titled("Series A Preference Shares", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"option":            filed4(titled("Stock Option (Right to Buy)", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"capitals":          filed4(titled("PREFERRED", bought(traded, 5, 10, 5))).expect("001.1 not_common insider"),
	"part of a word":    filed4(titled("Notesco Bondholder Shares", bought(traded, 5, 10, 5))).expect("001.1 counted insider"),
	"common":            filed4(titled("Common Stock Option", bought(traded, 5, 10, 5))).expect("001.1 counted insider"),
	"ordinary":          filed4(titled("Ordinary Shares (Preferred listing)", bought(traded, 5, 10, 5))).expect("001.1 counted insider"),
	"units":             filed4(titled("Depositary Units", bought(traded, 5, 10, 5))).expect("001.1 counted insider"),
	"no title":          filed4(titled("", bought(traded, 5, 10, 5))).expect("001.1 counted insider"),
	"purchase disposed": filed4(changed(bought(traded, 5, 10, 5), func(t *insiders.Trade) { t.Acquired = false })).expect("001.1 contradictory insider"),
	"sale acquired":     filed4(acquired(sold(traded, 5, 10, 5))).expect("001.1 contradictory insider"),
	"note sale acquired": filed4(titled("Notes", acquired(sold(traded, 5, 10, 5)))).
		expect("001.1 not_common insider"),
	// Other codes go either way.
	"gift received": filed4(changed(bought(traded, 5, 0, 5), func(t *insiders.Trade) { t.Code = "G" })).expect("001.1 counted insider"),
	"gift given":    filed4(changed(sold(traded, 5, 0, 5), func(t *insiders.Trade) { t.Code = "G" })).expect("001.1 counted insider"),
	"replaced notes": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), titled("Notes", bought(traded, 5, 10, 5))),
			form4A(2, filing2, filing1, by(officer(1)), titled("Notes", bought(traded, 6, 10, 6))),
		},
		[]string{"001.1 replaced insider", "002.1 not_common insider"},
	},
}

func acquired(t insiders.Trade) insiders.Trade {
	return changed(t, func(t *insiders.Trade) { t.Acquired = true })
}

// twoFilings is one trade of two 10% owners, reported by each, where the second
// differs in something.
func twoFilings(change func(*insiders.Trade)) []insiders.Filing {
	return []insiders.Filing{
		form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 900)),
		form4(2, filing1, by(tenPercent(2)), changed(sold(traded, 100, 10, 900), change)),
	}
}

var twoTrades = []string{"001.1 counted ten_percent", "002.1 counted ten_percent"}

var sameTradeCases = map[string]insiderCase{
	"equal": {
		twoFilings(func(*insiders.Trade) {}),
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	// The title is free text, and both filers write their own.
	"another title": {
		twoFilings(func(t *insiders.Trade) { t.Security = "Common Shares" }),
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	"equal in print": {
		twoFilings(func(t *insiders.Trade) { t.Shares, *t.Price, *t.After = 100.0001, 10.004, 900.001 }),
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	"another day":              {twoFilings(func(t *insiders.Trade) { t.On = day("2026-08-04") }), twoTrades},
	"another code":             {twoFilings(func(t *insiders.Trade) { t.Code = "J" }), twoTrades},
	"another mark":             {twoGifts(), twoTrades},
	"other shares":             {twoFilings(func(t *insiders.Trade) { t.Shares = 100.01 }), twoTrades},
	"another price":            {twoFilings(func(t *insiders.Trade) { *t.Price = 10.01 }), twoTrades},
	"other shares afterwards":  {twoFilings(func(t *insiders.Trade) { *t.After = 900.01 }), twoTrades},
	"no price in one":          {twoFilings(func(t *insiders.Trade) { t.Price = nil }), twoTrades},
	"no shares after in one":   {twoFilings(func(t *insiders.Trade) { t.After = nil }), twoTrades},
	"no price in both":         {without(func(t *insiders.Trade) { t.Price = nil }), twoTrades},
	"no shares after in both":  {without(func(t *insiders.Trade) { t.After = nil }), twoTrades},
	"contradictory in another": {twoFilings(func(t *insiders.Trade) { t.Acquired = true }), []string{"001.1 counted ten_percent", "002.1 contradictory ten_percent"}},
	"contradictory in both": {
		without(func(t *insiders.Trade) { t.Acquired = true }),
		[]string{"001.1 contradictory ten_percent", "002.1 contradictory ten_percent"},
	},
	"not common in both": {
		without(func(t *insiders.Trade) { t.Security = "Series D Preferred" }),
		[]string{"001.1 not_common ten_percent", "002.1 duplicate ten_percent"},
	},
	// Counted once, whichever filing has the lower number.
	"not common in one": {
		twoFilings(func(t *insiders.Trade) { t.Security = "Series D Preferred" }),
		[]string{"001.1 counted ten_percent", "002.1 not_common ten_percent"},
	},
	"two insiders": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(director(2)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	"two insiders, one holds indirectly": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(director(2)), indirect(sold(traded, 100, 10, 0))),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider"},
	},
	"two insiders, one owner in common": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(1), director(2)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider"},
	},
	"an insider and a joint filing with an outsider": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(director(2), outsider(3)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider"},
	},
	// Nothing says that these are two people.
	"no owners": {
		[]insiders.Filing{
			form4(1, filing1, nil, sold(traded, 100, 10, 0)),
			form4(2, filing1, nil, sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted other", "002.1 duplicate other"},
	},
	"linked by a third filing": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(2)), sold(traded, 100, 10, 0)),
			form4(3, filing1, by(officer(1), officer(2)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider", "003.1 duplicate insider"},
	},
	"two equal lots in one filing": {
		[]insiders.Filing{form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0))},
		[]string{"001.1 counted insider", "001.2 counted insider"},
	},
	"two equal lots in two filings": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(tenPercent(2)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted ten_percent", "001.2 counted ten_percent", "002.1 duplicate ten_percent", "002.2 duplicate ten_percent"},
	},
	// A long report goes on in a second filing. The owners are the same, in any
	// order.
	"one report over two filings": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1), tenPercent(2)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(tenPercent(2), tenPercent(1)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted ten_percent", "001.2 counted ten_percent", "002.1 counted ten_percent"},
	},
	"one report over two filings, the lots in the second": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider", "002.2 counted insider"},
	},
	"one filer reports a trade twice": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1), tenPercent(2)), sold(traded, 100, 10, 900), sold(traded, 50, 11, 850)),
			form4(2, filing1, by(tenPercent(2), tenPercent(1)), sold(traded, 100, 10, 900)),
		},
		[]string{"001.1 counted ten_percent", "001.2 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	// The filings that have the trade once repeat each other.
	"one report over filings, and a repeat": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(3, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted insider", "001.2 counted insider", "002.1 counted insider", "003.1 duplicate insider"},
	},
	// Another filer has all lots. They must not link those of the first two.
	"one report over two filings, and another filer": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(1)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(3, filing1, by(tenPercent(2)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
			form4(4, filing1, by(tenPercent(2)), sold(traded, 100, 10, 0)),
		},
		[]string{
			"001.1 counted ten_percent", "001.2 counted ten_percent", "002.1 counted ten_percent", "002.2 counted ten_percent",
			"003.1 duplicate ten_percent", "003.2 duplicate ten_percent", "003.3 duplicate ten_percent", "004.1 duplicate ten_percent",
		},
	},
	"two equal lots and one": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(tenPercent(2)), sold(traded, 100, 10, 0), sold(traded, 100, 10, 0)),
		},
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent", "002.2 counted ten_percent"},
	},
	// The rows that count after an amendment are compared, not the first ones.
	"both amended": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(tenPercent(2)), sold(traded, 100, 10, 900)),
			form4A(3, filing2, filing1, by(tenPercent(1)), sold(traded, 100, 12, 900)),
			form4A(4, filing2, filing1, by(tenPercent(2)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced ten_percent", "002.1 replaced ten_percent", "003.1 counted ten_percent", "004.1 duplicate ten_percent"},
	},
	"one amended, the trade unchanged": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(tenPercent(2)), sold(traded, 100, 10, 900)),
			form4A(3, filing2, filing1, by(tenPercent(1)), sold(traded, 100, 10, 900)),
		},
		[]string{"001.1 replaced ten_percent", "002.1 counted ten_percent", "003.1 duplicate ten_percent"},
	},
	// The second filing still has the amounts that the first one corrected, and
	// counts beside them.
	"one amended, the trade changed": {
		[]insiders.Filing{
			form4(1, filing1, by(tenPercent(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(tenPercent(2)), sold(traded, 100, 10, 900)),
			form4A(3, filing2, filing1, by(tenPercent(1)), sold(traded, 100, 12, 900)),
		},
		[]string{"001.1 replaced ten_percent", "002.1 counted ten_percent", "003.1 counted ten_percent"},
	},
	"one amended, another person's equal trade": {
		[]insiders.Filing{
			form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 0)),
			form4(2, filing1, by(officer(2)), sold(traded, 100, 10, 0)),
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 0)),
		},
		[]string{"001.1 replaced insider", "002.1 counted insider", "003.1 counted insider"},
	},
}

func twoGifts() []insiders.Filing {
	gift := func(t *insiders.Trade) { t.Code = "G" }
	filings := without(gift)
	filings[1].Trades[0].Acquired = true
	return filings
}

// without is twoFilings with the change made to both.
func without(change func(*insiders.Trade)) []insiders.Filing {
	filings := twoFilings(change)
	change(&filings[0].Trades[0])
	return filings
}

func ownedBy(owners ...insiders.Owner) []insiders.Filing {
	return []insiders.Filing{form4(1, filing1, owners, sold(traded, 100, 10, 900))}
}

var roleCases = map[string]insiderCase{
	"officer":                      {ownedBy(officer(1)), []string{"001.1 counted insider"}},
	"director":                     {ownedBy(director(1)), []string{"001.1 counted insider"}},
	"10% owner":                    {ownedBy(tenPercent(1)), []string{"001.1 counted ten_percent"}},
	"neither":                      {ownedBy(outsider(1)), []string{"001.1 counted other"}},
	"director with 10%":            {ownedBy(insiders.Owner{CIK: 9000000001, Director: true, TenPercent: true}), []string{"001.1 counted insider"}},
	"officer beside a 10% owner":   {ownedBy(officer(1), tenPercent(2)), []string{"001.1 counted ten_percent"}},
	"director beside someone else": {ownedBy(outsider(1), director(2)), []string{"001.1 counted insider"}},
	"over merged filings": {
		[]insiders.Filing{
			form4(1, filing1, by(outsider(1)), sold(traded, 100, 10, 900)),
			form4(2, filing1, by(director(2)), sold(traded, 100, 10, 900)),
			form4(3, filing1, by(tenPercent(3)), sold(traded, 100, 10, 900), sold(traded, 5, 11, 895)),
		},
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent", "003.1 duplicate ten_percent", "003.2 counted ten_percent"},
	},
}

// Trades of 2026q3 as filed, one row of each filing. The people are invented.
var realCases = map[string]insiderCase{
	"ADRX": {
		[]insiders.Filing{
			form4(1, "2026-09-30", by(insider10(1)), indirect(bought("2026-09-28", 61516, 17, 9292025))),
			form4(2, "2026-09-30", by(director(2)), indirect(bought("2026-09-28", 61516, 17, 9292025))),
			form4(3, "2026-09-30", by(insider10(3), insider10(4)), indirect(bought("2026-09-28", 61516, 17, 9292025))),
		},
		[]string{"001.1 counted insider", "002.1 duplicate insider", "003.1 duplicate insider"},
	},
	// A director, and the funds the shares belong to.
	"FIG": {
		[]insiders.Filing{
			form4(1, "2026-08-12", by(director(1)), titled("Class A Common Stock", indirect(sold("2026-08-10", 12475, 25.39, 786700)))),
			form4(2, "2026-08-12", by(tenPercent(2), tenPercent(3)), titled("Class A Common Stock", indirect(sold("2026-08-10", 12475, 25.39, 786700)))),
		},
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	// Reported twice and then amended twice.
	"ATTO": {
		[]insiders.Filing{
			form4(1, "2026-08-13", by(director(1)), indirect(bought("2026-08-05", 85000, 21, 85000))),
			form4(2, "2026-08-13", by(outsider(2), outsider(3)), indirect(bought("2026-08-05", 85000, 21, 85000))),
			form4A(3, "2026-08-28", "2026-08-13", by(outsider(2), outsider(3)), indirect(bought("2026-08-05", 85000, 21, 85000))),
			form4A(4, "2026-08-28", "2026-08-13", by(director(1)), indirect(bought("2026-08-05", 85000, 21, 85000))),
		},
		[]string{"001.1 replaced insider", "002.1 replaced other", "003.1 counted insider", "004.1 duplicate insider"},
	},
	"AMAL": {
		[]insiders.Filing{
			form4(1, "2026-09-15", by(tenPercent(1), tenPercent(2)), sold("2026-09-14", 82412, 47.69, 6906314.93)),
			form4(2, "2026-09-15", by(tenPercent(3), tenPercent(4)), sold("2026-09-14", 82412, 47.69, 6906314.93)),
		},
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	// Shares from three option grants, each sold at once. The third is in a
	// second filing.
	"WSBC": {
		[]insiders.Filing{
			form4(1, "2026-08-12", by(officer(1)), sold("2026-08-11", 1000, 42.06, 17361.44), sold("2026-08-11", 1000, 42.06, 17361.44)),
			form4(2, "2026-08-12", by(officer(1)), sold("2026-08-11", 1000, 42.06, 17361.44), sold("2026-08-11", 787, 42.05, 17574.44)),
		},
		[]string{"001.1 counted insider", "001.2 counted insider", "002.1 counted insider", "002.2 counted insider"},
	},
	// The same two funds reported the same sale twice.
	"FANG": {
		[]insiders.Filing{
			form4(1, "2026-09-17", by(tenPercent(1), tenPercent(2)), sold("2026-09-16", 9079675, 205.26, 64957047)),
			form4(2, "2026-09-17", by(tenPercent(1), tenPercent(2)), sold("2026-09-16", 9079675, 205.26, 64957047)),
		},
		[]string{"001.1 counted ten_percent", "002.1 duplicate ten_percent"},
	},
	// Two people each, who keep different numbers of shares.
	"OKLO": {
		[]insiders.Filing{
			form4(1, "2026-09-29", by(officer(1)), titled("Class A Common Stock", sold("2026-09-28", 1100, 37.39, 477595))),
			form4(2, "2026-09-29", by(officer(2)), titled("Class A Common Stock", sold("2026-09-28", 1100, 37.39, 361350))),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	"BKKT": {
		[]insiders.Filing{
			form4(1, "2026-09-25", by(officer(1)), titled("Class A Common Stock", sold("2026-09-23", 1272, 8.61, 107006))),
			form4(2, "2026-09-25", by(officer(2)), titled("Class A Common Stock", sold("2026-09-23", 1272, 8.61, 104103))),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	// Two people, though all numbers are equal. BBD's are preference shares.
	"AEO": {
		[]insiders.Filing{
			form4(1, "2026-07-09", by(officer(1)), titled("Common Stock, without par value", sold("2026-07-07", 2892, 16.78, 0))),
			form4(2, "2026-07-09", by(officer(2)), titled("Common Stock, without par value", sold("2026-07-07", 2892, 16.78, 0))),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	// The amendment names the day of a Form 4 with earlier sales.
	"NEXN": {
		[]insiders.Filing{
			form4(1, "2026-07-01", by(officer(1)), sold("2026-06-29", 42786, 9.06, 381856), sold("2026-06-29", 26100, 9.12, 381856), sold("2026-06-30", 6183, 9.13, 381856)),
			form4A(2, "2026-07-22", "2026-07-01", by(officer(1)), sold("2026-07-01", 12717, 9.13, 369066), sold("2026-07-01", 23391, 9.44, 345675), sold("2026-07-01", 6584, 9.52, 339091)),
		},
		[]string{
			"001.1 counted insider", "001.2 counted insider", "001.3 counted insider",
			"002.1 counted insider", "002.2 counted insider", "002.3 counted insider",
		},
	},
	// The amendment adds purchases of the next day. One is as large as an
	// earlier one, but the shares held afterwards go on from there.
	"JCTC": {
		[]insiders.Filing{
			form4(
				1, "2026-07-01", by(tenPercent(1)),
				indirect(bought("2026-06-26", 82, 2.21, 353306)), indirect(bought("2026-06-30", 5000, 2.38, 358507)), indirect(bought("2026-06-30", 12500, 2.38, 371007)),
			),
			form4A(
				2, "2026-07-02", "2026-07-01", by(tenPercent(1)),
				indirect(bought("2026-07-01", 5000, 2.35, 376007)), indirect(bought("2026-07-01", 6009, 2.35, 382016)),
			),
		},
		[]string{
			"001.1 counted ten_percent", "001.2 counted ten_percent", "001.3 counted ten_percent",
			"002.1 unclear ten_percent", "002.2 unclear ten_percent",
		},
	},
	// A known error: this is one sale, corrected in day, shares and price, and
	// it counts twice. Nothing in the filings tells it from NEXN's case safely.
	"MRAM": {
		[]insiders.Filing{
			form4(1, "2026-07-06", by(officer(1)), sold("2026-07-01", 1549, 22.34, 149481)),
			form4A(2, "2026-07-08", "2026-07-06", by(officer(1)), sold("2026-07-06", 1821, 19.65, 149131)),
		},
		[]string{"001.1 counted insider", "002.1 counted insider"},
	},
	// Filed as J and corrected to P, without the rows held directly.
	"BPRE": {
		[]insiders.Filing{
			form4(
				1, "2026-09-23", by(director(1)),
				indirect(other("2026-09-21", 67878, 11.96, 67878)), other("2026-09-21", 67878, 11.96, 1935),
				indirect(other("2026-09-22", 111885, 12.02, 179763)), other("2026-09-22", 111885, 12.02, 1935),
			),
			form4A(
				2, "2026-09-29", "2026-09-23", by(director(1)),
				indirect(bought("2026-09-21", 67878, 11.96, 67878)), indirect(bought("2026-09-22", 111885, 12.02, 179763)),
			),
		},
		[]string{
			"001.1 replaced insider", "001.2 counted insider", "001.3 replaced insider", "001.4 counted insider",
			"002.1 counted insider", "002.2 counted insider",
		},
	},
	"BBD": {
		[]insiders.Filing{
			form4(1, "2026-09-22", by(director(1)), titled("Preference shares - BBDC4", bought("2026-09-18", 31266, 17.98, 31266))),
			form4(2, "2026-09-22", by(director(2)), titled("Preference shares - BBDC4", bought("2026-09-18", 31266, 17.98, 31266))),
		},
		[]string{"001.1 not_common insider", "002.1 not_common insider"},
	},
}

func insider10(n int64) insiders.Owner {
	return insiders.Owner{CIK: 9000000000 + n, Director: true, TenPercent: true}
}

func TestSettle(t *testing.T) {
	for rule, cases := range map[string]map[string]insiderCase{
		"amendment": amendmentCases, "security": securityCases, "same trade": sameTradeCases, "role": roleCases, "real": realCases,
	} {
		for name, c := range cases {
			t.Run(rule+"/"+name, func(t *testing.T) {
				if got := linesOfVerdicts(settle(c.filings, nil)); !slices.Equal(got, c.want) {
					t.Errorf("got\n%q\nwant\n%q", got, c.want)
				}
			})
		}
	}
	if got := settle(nil, nil); len(got) != 0 {
		t.Errorf("no filings: %+v", got)
	}
}

// TestSettleTwice: a second amendment is about the filing as the first left it.
func TestSettleTwice(t *testing.T) {
	original := form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 200, 11, 700), sold(traded, 300, 12, 400))
	one := form4A(2, filing2, filing1, by(officer(1)), sold(traded, 200, 11.5, 700))
	for name, c := range map[string]struct {
		second insiders.Filing
		want   []string
	}{
		"the same row": {
			form4A(3, filing3, filing1, by(officer(1)), sold(traded, 200, 11.75, 700)),
			[]string{"001.1 counted insider", "001.2 replaced insider", "001.3 counted insider", "002.1 replaced insider", "003.1 counted insider"},
		},
		"another row": {
			form4A(3, filing3, filing1, by(officer(1)), sold(traded, 300, 12.5, 400)),
			[]string{"001.1 counted insider", "001.2 replaced insider", "001.3 replaced insider", "002.1 counted insider", "003.1 counted insider"},
		},
		"all rows": {
			form4A(3, filing3, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 201, 11, 699), sold(traded, 300, 12, 399)),
			[]string{
				"001.1 replaced insider", "001.2 replaced insider", "001.3 replaced insider", "002.1 replaced insider",
				"003.1 counted insider", "003.2 counted insider", "003.3 counted insider",
			},
		},
		"the same day": {
			form4A(3, filing2, filing1, by(officer(1)), sold(traded, 200, 11.75, 700)),
			[]string{"001.1 counted insider", "001.2 replaced insider", "001.3 counted insider", "002.1 replaced insider", "003.1 counted insider"},
		},
	} {
		if got := linesOfVerdicts(settle([]insiders.Filing{c.second, one, original}, nil)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got\n%q\nwant\n%q", name, got, c.want)
		}
	}
	// The order is that of the filing dates, not of the accession numbers.
	late, early := form4A(2, filing3, filing1, by(officer(1)), sold(traded, 100, 12, 900)), form4A(3, filing2, filing1, by(officer(1)), sold(traded, 100, 11, 900))
	got := linesOfVerdicts(settle([]insiders.Filing{form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900)), late, early}, nil))
	if want := []string{"001.1 replaced insider", "002.1 counted insider", "003.1 replaced insider"}; !slices.Equal(got, want) {
		t.Errorf("by date: got %q, want %q", got, want)
	}
}

func TestSettleValue(t *testing.T) {
	q := func(period string, price float64) quarterPrice {
		return quarterPrice{Period: day(period), Price: price}
	}
	// The price at the end of a quarter, 100 up to June and 10 from September.
	falling := []quarterPrice{q("2026-03-31", 100), q("2026-06-30", 100), q("2026-09-30", 10), q("2026-12-31", 10)}
	// Berkshire's two classes, as two entries of one quarter.
	berkshire := []quarterPrice{q("2026-06-30", 742_000), q("2026-06-30", 495)}
	for name, c := range map[string]struct {
		prices []quarterPrice
		trade  insiders.Trade
		want   bool
	}{
		"near":          {falling, sold(traded, 10, 90, 0), true},
		"20 times":      {falling, sold(traded, 10, 2000, 0), true},
		"over 20 times": {falling, sold(traded, 10, 2000.01, 0), false},
		"a 20th":        {falling, sold(traded, 10, 5, 0), true},
		"under a 20th":  {falling, sold(traded, 10, 4.99, 0), false},
		"zero":          {falling, sold(traded, 10, 0, 0), false},
		"no price":      {falling, changed(sold(traded, 10, 0, 0), func(t *insiders.Trade) { t.Price = nil }), false},
		// 20 times 0.09 is a little under 1.80 in binary, and 2.20/20 over 0.11.
		"20 times, rounded": {[]quarterPrice{q("2026-06-30", 0.09)}, sold(traded, 10, 1.80, 0), true},
		"a 20th, rounded":   {[]quarterPrice{q("2026-06-30", 2.20)}, sold(traded, 10, 0.11, 0), true},
		"quarter before":    {falling, sold("2026-09-29", 10, 1000, 0), true},
		"on the last day":   {falling, sold("2026-09-30", 10, 1000, 0), false},
		"before all":        {falling, sold("2025-01-15", 10, 1000, 0), true},
		"after all":         {falling, sold("2027-06-01", 10, 1000, 0), false},
		"no reference":      {nil, sold(traded, 10, 90, 0), false},
		"reference of zero": {[]quarterPrice{q("2026-06-30", 0)}, sold(traded, 10, 0, 0), false},
		// A total stands where the price belongs.
		"PSX":              {[]quarterPrice{q("2026-06-30", 120)}, sold("2026-07-21", 3523, 2_110_482, 27537), false},
		"Berkshire B":      {berkshire, titled("Class B Common Stock", bought("2026-08-12", 400, 512.52, 1108)), true},
		"Berkshire A":      {berkshire, titled("Class A Common Stock", bought("2026-08-12", 1, 768_000, 3)), true},
		"Berkshire, wrong": {berkshire, titled("Class B Common Stock", bought("2026-08-12", 400, 15_000, 1108)), false},
	} {
		for range 2 {
			got := settle([]insiders.Filing{form4(1, filing1, by(officer(1)), c.trade)}, c.prices)
			if len(got) != 1 || got[0].ValueOK != c.want {
				t.Errorf("%s: %+v, want %v", name, got, c.want)
			}
			// The order of the prices does not matter.
			c.prices = slices.Clone(c.prices)
			slices.Reverse(c.prices)
		}
	}
}

// TestSettleOrder puts the filings of all cases together, as those of one
// company, and shuffles them with their owners and trades.
func TestSettleOrder(t *testing.T) {
	var filings []insiders.Filing
	people := int64(0)
	for _, cases := range []map[string]insiderCase{amendmentCases, securityCases, sameTradeCases, roleCases, realCases} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			// Each case has its own people, or amendments would find the
			// originals of another.
			people += 100
			for _, f := range cases[name].filings {
				f.Owners = slices.Clone(f.Owners)
				for i := range f.Owners {
					f.Owners[i].CIK += people
				}
				filings = append(filings, f)
			}
		}
	}
	slices.SortStableFunc(filings, func(a, b insiders.Filing) int { return a.FiledOn.Compare(b.FiledOn) })
	for i := range filings {
		filings[i].Accession = accession(i + 1)
	}
	// One filing comes twice, and the copies differ, as when the quarterly file
	// has the roles wrong.
	again := filings[0]
	again.Owners = by(outsider(1), outsider(99999))
	filings = append(filings, again)
	prices := []quarterPrice{{day("2026-06-30"), 100}, {day("2026-06-30"), 9000}, {day("2026-09-30"), 0.5}}

	want := settle(filings, prices)
	trades := -len(again.Trades)
	statuses := map[string]bool{}
	for _, f := range filings {
		trades += len(f.Trades)
	}
	for i, v := range want {
		statuses[v.Status] = true
		if i > 0 && (v.Accession < want[i-1].Accession || v.Accession == want[i-1].Accession && v.Line <= want[i-1].Line) {
			t.Errorf("%v comes after %v", v, want[i-1])
		}
	}
	if len(want) != trades || len(statuses) != 6 {
		t.Fatalf("%d verdicts for %d trades, statuses %v", len(want), trades, statuses)
	}

	r := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		shuffled := slices.Clone(filings)
		r.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		for i := range shuffled {
			f := &shuffled[i]
			f.Owners, f.Trades = slices.Clone(f.Owners), slices.Clone(f.Trades)
			r.Shuffle(len(f.Owners), func(i, j int) { f.Owners[i], f.Owners[j] = f.Owners[j], f.Owners[i] })
			r.Shuffle(len(f.Trades), func(i, j int) { f.Trades[i], f.Trades[j] = f.Trades[j], f.Trades[i] })
		}
		before := slices.Clone(shuffled)
		for i := range before {
			before[i].Owners, before[i].Trades = slices.Clone(before[i].Owners), slices.Clone(before[i].Trades)
		}
		if got := settle(shuffled, prices); !slices.Equal(got, want) {
			t.Fatal("another order gives other verdicts")
		}
		for i := range shuffled {
			if shuffled[i].Accession != before[i].Accession || !slices.Equal(shuffled[i].Owners, before[i].Owners) || !slices.Equal(shuffled[i].Trades, before[i].Trades) {
				t.Fatal("the filings were changed")
			}
		}
	}
}

// TestSettleSameFilingTwice: a filing can be in the quarterly file and in the
// daily index.
func TestSettleSameFilingTwice(t *testing.T) {
	f := form4(1, filing1, by(officer(1)), sold(traded, 100, 10, 900), sold(traded, 50, 11, 850))
	a := form4A(2, filing2, filing1, by(officer(1)), sold(traded, 100, 12, 900))
	got := linesOfVerdicts(settle([]insiders.Filing{f, a, f, a}, nil))
	if want := []string{"001.1 replaced insider", "001.2 counted insider", "002.1 counted insider"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
