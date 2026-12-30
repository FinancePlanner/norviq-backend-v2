package filings

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
)

// The tags companies state these figures under, in order of preference.
var (
	revenueTags = []string{
		TagRevenues,
		TagNetOfInterest,
		"RevenueFromContractWithCustomerExcludingAssessedTax",
		"RevenueFromContractWithCustomerIncludingAssessedTax",
	}
	netIncomeTags = []string{
		"NetIncomeLoss",
		"NetIncomeLossAvailableToCommonStockholdersBasic",
		TagProfitLoss,
	}
	operatingTags = []string{"OperatingIncomeLoss"}
)

// TagRevenues is a company's stated total and TagNetOfInterest a bank's;
// TagProfitLoss includes the part
// of the profit that belongs to other owners.
const (
	TagRevenues      = "Revenues"
	TagNetOfInterest = "RevenuesNetOfInterestExpense"
	TagProfitLoss    = "ProfitLoss"
)

// fact is one amount of a companyfacts file. Start is empty for a balance.
type fact struct {
	Start string  `json:"start"`
	End   string  `json:"end"`
	Value float64 `json:"val"`
	Form  string  `json:"form"`
	Filed string  `json:"filed"`
}

type period struct{ start, end time.Time }

func (p period) days() int { return daysBetween(p.start, p.end) }

func (p period) isYear() bool { return p.days() >= 350 && p.days() <= 380 }

func daysBetween(a, b time.Time) int { return int(b.Sub(a).Hours() / 24) }

func near(a, b time.Time, days int) bool {
	d := daysBetween(a, b)
	return d >= -days && d <= days
}

// report is one filing's amount for a period.
type report struct {
	filed string // yyyy-MM-dd
	value float64
}

// history is a tag's amounts by period, each period's in the order they were
// filed; periods lists the newest first.
type history struct {
	by      map[period][]report
	periods []period
}

// value is the latest amount filed for p: an earlier one may be restated.
func (h history) value(p period) float64 { return h.by[p][len(h.by[p])-1].value }

// amounts are a tag's amounts by period, from quarterly and annual reports.
func amounts(facts []fact) history {
	facts = slices.Clone(facts)
	slices.SortStableFunc(facts, func(a, b fact) int { return cmp.Compare(a.Filed, b.Filed) })
	out := map[period][]report{}
	for i := range facts {
		f := &facts[i]
		if !strings.HasPrefix(f.Form, "10-Q") && !strings.HasPrefix(f.Form, "10-K") {
			continue
		}
		start, err1 := time.Parse(time.DateOnly, f.Start)
		end, err2 := time.Parse(time.DateOnly, f.End)
		if err1 != nil || err2 != nil || !end.After(start) {
			continue
		}
		p := period{start, end}
		out[p] = append(out[p], report{f.Filed, f.Value})
	}
	h := history{by: out}
	for p := range out {
		h.periods = append(h.periods, p)
	}
	slices.SortFunc(h.periods, func(a, b period) int { return cmp.Or(b.end.Compare(a.end), b.start.Compare(a.start)) })
	return h
}

// twelveMonths is the amount of the twelve months that end on end: a full
// year, or the last full year plus this year so far, less the same part of
// last year. ok is false when a piece is missing; nothing is estimated. It is
// also false when that part was restated after the year was filed, as after a
// spin-off: the year still counts what the part no longer does. Unless the year
// was filed on the new basis already: the report then restated the year before
// it the same way, and the parts only follow one by one.
func (h history) twelveMonths(end time.Time) (v float64, ok bool) {
	var soFar period
	for _, p := range h.periods {
		if !p.end.Equal(end) {
			continue
		}
		if p.isYear() {
			return h.value(p), true
		}
		// The longest one is the year so far; a shorter one is its last quarter.
		if p.days() < 350 && p.days() > soFar.days() {
			soFar = p
		}
	}
	if soFar.end.IsZero() {
		return 0, false
	}
	for _, year := range h.periods {
		if gap := daysBetween(year.end, soFar.start); !year.isYear() || gap < 0 || gap > 5 {
			continue
		}
		for _, before := range h.periods {
			if near(before.start, year.start, 5) && near(before.end, end.AddDate(-1, 0, 0), 10) &&
				before.days() >= soFar.days()-8 && before.days() <= soFar.days()+8 {
				if change := h.changeSince(before, h.filed(year)); change != 0 && change != h.changeIn(h.yearBefore(year), h.filed(year)) {
					return 0, false
				}
				return h.value(year) + h.value(soFar) - h.value(before), true
			}
		}
	}
	return 0, false
}

// filed is when p was last reported.
func (h history) filed(p period) string { return h.by[p][len(h.by[p])-1].filed }

// yearBefore is the full year that ends where year starts; its zero value has
// no amounts.
func (h history) yearBefore(year period) period {
	for _, p := range h.periods {
		if gap := daysBetween(p.end, year.start); p.isYear() && gap >= 0 && gap <= 5 {
			return p
		}
	}
	return period{}
}

// changeSince says how p was restated after the day: 1 up, -1 down, 0 not.
func (h history) changeSince(p period, day string) int {
	reports := h.by[p]
	if len(reports) == 0 {
		return 0
	}
	then := reports[0].value
	for _, r := range reports {
		if r.filed <= day {
			then = r.value
		}
	}
	return change(then, h.value(p))
}

// changeIn says how the report of the day restated p.
func (h history) changeIn(p period, day string) int {
	reports := h.by[p]
	for i := 1; i < len(reports); i++ {
		if reports[i].filed == day {
			return change(reports[i-1].value, reports[i].value)
		}
	}
	return 0
}

// change leaves out what rounding does.
func change(from, to float64) int {
	if math.Abs(to-from) <= 0.01*max(math.Abs(to), math.Abs(from)) {
		return 0
	}
	return cmp.Compare(to, from)
}

// Amount is what a company states under one tag for the twelve months to
// Company.End. Before is the same one quarter earlier, nil when unknown:
// other sources may still show that one just after a report.
type Amount struct {
	Tag    string   `json:"tag"`
	Value  float64  `json:"value"`
	Before *float64 `json:"before,omitempty"`
}

// Company is what a company reported for its last twelve months, in US
// dollars. Revenue and NetIncome list every tag it uses, preferred ones first:
// which one is the total differs by company, and the caller has to check.
type Company struct {
	End             string   `json:"end"`   // yyyy-MM-dd
	Filed           string   `json:"filed"` // when End was first reported
	Revenue         []Amount `json:"revenue"`
	NetIncome       []Amount `json:"netIncome"`
	OperatingIncome *float64 `json:"operatingIncome,omitempty"`
}

// maxAge is how old the newest report may be: a company that files on time is
// never further behind.
const maxAge = 190 * 24 * time.Hour

// annualize works out a company's last twelve months from its facts by tag. ok
// is false when revenue and net income are not both there for the newest
// period, or that period is too old.
func annualize(facts map[string][]fact, now time.Time) (c Company, ok bool) {
	byTag := map[string]history{}
	for tag, f := range facts {
		byTag[tag] = amounts(f)
	}
	var end time.Time
	for _, tags := range [][]string{revenueTags, netIncomeTags} {
		for _, tag := range tags {
			if p := byTag[tag].periods; len(p) > 0 && p[0].end.After(end) {
				end = p[0].end
			}
		}
	}
	if end.IsZero() || now.Sub(end) > maxAge {
		return Company{}, false
	}
	list := func(tags []string) (out []Amount) {
		for _, tag := range tags {
			v, ok := byTag[tag].twelveMonths(end)
			if !ok {
				continue
			}
			a := Amount{Tag: tag, Value: v}
			for _, p := range byTag[tag].periods {
				if gap := daysBetween(p.end, end); gap < 80 || gap > 100 {
					continue
				}
				if before, ok := byTag[tag].twelveMonths(p.end); ok {
					a.Before = &before
					break
				}
			}
			out = append(out, a)
		}
		return out
	}
	filed := ""
	for _, tags := range [][]string{revenueTags, netIncomeTags} {
		for _, tag := range tags {
			for p, reports := range byTag[tag].by {
				if p.end.Equal(end) && (filed == "" || reports[0].filed < filed) {
					filed = reports[0].filed
				}
			}
		}
	}
	c = Company{End: end.Format(time.DateOnly), Filed: filed, Revenue: list(revenueTags), NetIncome: list(netIncomeTags)}
	if op := list(operatingTags); len(op) > 0 {
		c.OperatingIncome = &op[0].Value
	}
	return c, len(c.Revenue) > 0 && len(c.NetIncome) > 0
}
