package ownership

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

// gone is another issuer's code than those in newWorld. OpenFIGI no longer
// knows it.
const (
	gone    = "57142C102"
	goneToo = "57142D100"
)

// block is a code held by the managers from, up to but not including to.
type block struct {
	code     string
	from, to int
	shares   func(i int) int64
}

func each(shares int64) func(int) int64 { return func(int) int64 { return shares } }

// blocks is 260 managers with these holdings at $10, less those absent.
func blocks(period string, absent [2]int, list ...block) []filed {
	all := crowd(260, period)
	for _, b := range list {
		for i := b.from; i < b.to; i++ {
			all[i].rows = append(all[i].rows, own(b.code, b.shares(i)))
		}
	}
	return slices.Delete(all, absent[0], absent[1])
}

func TestSuccessorOfAnotherIssuer(t *testing.T) {
	w := newWorld(t)
	seller := hr("901", q3)
	w.publish(fileQ3, crowd(60, q3, at(aaa, 10, 400)), []filed{seller, hr("902", q3, at(aaa, 10, 50))})
	w.publish(fileQ2, crowd(60, q2, at(gone, 40, 100)), []filed{hr("901", q2, at(gone, 40, 500)), hr("902", q2)})
	w.publish(fileQ1, crowd(60, q1, at(gone, 40, 50)), []filed{hr("901", q1, at(gone, 40, 100))})
	w.mustRun(ImportOptions{Quarters: 3})
	w.wantChange(q3, "-7.50 0 0 1 1 0 4")
	w.wantChange(q2, "109.68 61 0 0 0 0 1")
	w.wantHistory("101", "{200,400,400}")
	w.wantHistory("901", "{400,2000,0}")
	if got := w.logs.String(); !strings.Contains(got, "joined_codes=0 joined_successors=1") || strings.Contains(got, gone) {
		t.Errorf("logs = %s", got)
	}
}

// The stock had two parents in a row, and both are its past.
func TestSuccessorOfASuccessor(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(60, q3, own(aaa, 90)))
	w.publish(fileQ2, crowd(60, q2, own(gone, 90)))
	w.publish(fileQ1, crowd(60, q1, own(gone, 80)))
	w.publish("01dec2025-28feb2026_form13f.zip", crowd(60, "2025-12-31", own(goneToo, 80)))
	w.mustRun(ImportOptions{Quarters: 4})
	w.wantHistory("101", "{80,80,90,90}")
}

// Vanguard files through another company now. Without it, under half of the old
// code's holders hold the new one.
func TestSuccessorCountsAGroupOnce(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, blocks(q3, [2]int{}, block{aaa, 50, 99, each(100)}), []filed{hr("2100119", q3, own(aaa, 100))})
	w.publish(fileQ2, blocks(q2, [2]int{}, block{gone, 0, 99, each(100)}), []filed{hr("102909", q2, own(gone, 100))})
	w.mustRun(ImportOptions{})
	if got := w.logs.String(); !strings.Contains(got, "joined_successors=1") {
		t.Errorf("logs = %s", got)
	}
}

// TestSuccessorRule has who held which codes before and after. AAA has code aaa.
func TestSuccessorRule(t *testing.T) {
	// ratios has 60 managers whose shares moved by very different ratios, but
	// for those from 22 up to end, near the median within off.
	ratios := func(end int, off int64) func(int) int64 {
		return func(i int) int64 {
			switch {
			case i < 22:
				return int64(100 + 10*i)
			case i >= end:
				return int64(2000 + 100*i)
			case i < 29:
				return 1000 - off
			case i > 30:
				return 1000 + off
			}
			return 1000
		}
	}
	k := each(1000)
	common := match("AAA", "Common Stock")
	for name, c := range map[string]struct {
		then, now            []block
		notThen, notNow      [2]int // managers that did not file
		oldAnswer, newAnswer string // nothing and common if empty
		join                 bool
	}{
		"1:1":                       {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, join: true},
		"an ADR":                    {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, newAnswer: match("AAA", "ADR"), join: true},
		"a fund":                    {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, newAnswer: match("AAA", "ETP"), join: true},
		"a warrant":                 {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, newAnswer: match("AAAW", "Equity WRT")},
		"an unknown new code":       {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, newAnswer: "-"},
		"a refused old code":        {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, oldAnswer: `{"error":"refused"}`, join: true},
		"the old is another stock":  {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, oldAnswer: match("BBB", "Common Stock")},
		"the old is a warrant":      {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}, oldAnswer: match("BBBW", "Equity WRT")},
		"50 filers":                 {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 50, k}}, join: true},
		"49 filers before":          {then: []block{{gone, 0, 49, k}}, now: []block{{aaa, 0, 50, k}}},
		"49 filers now":             {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 49, k}}},
		"a quarter early and late":  {then: []block{{gone, 0, 60, k}, {aaa, 0, 15, k}}, now: []block{{aaa, 0, 60, k}, {gone, 0, 15, k}}, join: true},
		"too many early":            {then: []block{{gone, 0, 60, k}, {aaa, 0, 16, k}}, now: []block{{aaa, 0, 60, k}}},
		"too many late":             {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}, {gone, 0, 16, k}}},
		"half of the old holders":   {then: []block{{gone, 0, 100, k}}, now: []block{{aaa, 50, 100, k}}, join: true},
		"under half of the old":     {then: []block{{gone, 0, 101, k}}, now: []block{{aaa, 51, 101, k}}},
		"half of the new holders":   {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 100, k}}, join: true},
		"under half of the new":     {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 101, k}}},
		"other holders":             {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 100, 160, k}}},
		"a quarter near the median": {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, ratios(37, 49)}}, join: true},
		"under a quarter near it":   {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, ratios(36, 49)}}},
		"not near enough":           {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, ratios(37, 51)}}},
		"two new codes":             {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}, {bbb, 0, 60, k}}},
		"two old codes":             {then: []block{{gone, 0, 60, k}, {goneToo, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}},
		"several rows each": {
			then: []block{{gone, 0, 60, func(i int) int64 { return int64(990 - 10*i) }}, {gone, 0, 60, func(i int) int64 { return int64(10 + 10*i) }}},
			now:  []block{{aaa, 0, 60, k}}, join: true,
		},
		"a new code of others":  {then: []block{{gone, 0, 60, k}}, now: []block{{aaa, 0, 60, k}, {bbb, 100, 160, k}}, join: true},
		"an old code of others": {then: []block{{gone, 0, 60, k}, {goneToo, 100, 160, k}}, now: []block{{aaa, 0, 60, k}}, join: true},
		"the stock has a past":  {then: []block{{gone, 0, 60, k}, {aaaNew, 0, 60, k}}, now: []block{{aaa, 0, 60, k}}},

		// Of 110 holders 60 filed only once, and the other 50 are the same.
		"holders that filed only then": {then: []block{{gone, 0, 110, k}}, now: []block{{aaa, 0, 50, k}}, notNow: [2]int{50, 110}, join: true},
		"holders that filed only now":  {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 110, k}}, notThen: [2]int{50, 110}, join: true},
		"holders that left":            {then: []block{{gone, 0, 110, k}}, now: []block{{aaa, 0, 50, k}}},
		"holders that came":            {then: []block{{gone, 0, 50, k}}, now: []block{{aaa, 0, 110, k}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.figi.answers[aaa] = common
			if c.newAnswer != "" {
				w.figi.answers[aaa] = strings.TrimPrefix(c.newAnswer, "-")
			}
			w.figi.answers[gone] = c.oldAnswer
			w.publish(fileQ3, blocks(q3, c.notNow, c.now...))
			w.publish(fileQ2, blocks(q2, c.notThen, c.then...))
			w.mustRun(ImportOptions{})
			want := "joined_successors=0"
			if c.join {
				want = "joined_successors=1"
			}
			if got := w.logs.String(); !strings.Contains(got, want) || !strings.Contains(got, "joined_codes=0") {
				t.Errorf("no %s in the log: %s", want, got)
			}
		})
	}
}

// Two new codes of one stock are not two companies: it gets one past.
func TestSuccessorGivesAStockOnePast(t *testing.T) {
	w := newWorld(t)
	k := each(100)
	w.publish(fileQ3, blocks(q3, [2]int{}, block{aaa, 0, 50, k}, block{aaaNew, 50, 250, k}))
	w.publish(fileQ2, blocks(q2, [2]int{}, block{gone, 0, 50, k}, block{goneToo, 50, 250, k}))
	w.mustRun(ImportOptions{})
	if got := w.logs.String(); !strings.Contains(got, "joined_successors=1") {
		t.Errorf("logs = %s", got)
	}
	w.want("filers", `SELECT filers::text FROM own_stock_quarters ORDER BY period`, "50", "250")
}

// The new shares can be worth any part of the old ones. The price here stays the
// same, so SplitFactor would see no split.
func TestSuccessorAtAnyRatio(t *testing.T) {
	then := func(i int) int64 { return int64(1000 * (i + 1)) }
	times := func(ratio float64) func(int) int64 {
		return func(i int) int64 { return int64(math.Round(float64(then(i)) * ratio)) }
	}
	for name, c := range map[string]struct {
		now           func(int) int64
		change, older string // of q3, and of the first holder
	}{
		"0.35": {times(0.35), "0.00 0 0 0 0 0 0.35", "{700,350,350}"},
		"0.8":  {times(0.8), "0.00 0 0 0 0 0 0.8", "{1600,800,800}"},
		"1.25": {times(1.25), "0.00 0 0 0 0 0 1.25", "{2500,1250,1250}"},
		"0.25": {times(0.25), "0.00 0 0 0 0 0 0.25", "{500,250,250}"},
		// 30 did nothing, and 70 bought 2% to 6%, about 4%.
		"1:1, most bought": {func(i int) int64 {
			if i < 30 {
				return then(i)
			}
			return then(i) * int64(10200+(i-30)*400/69) / 10000
		}, "3.95 70 0 0 0 0 1", "{2000,1000,1031}"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.publish(fileQ3, blocks(q3, [2]int{}, block{aaa, 0, 100, c.now}))
			w.publish(fileQ2, blocks(q2, [2]int{}, block{gone, 0, 100, then}))
			w.publish(fileQ1, blocks(q1, [2]int{}, block{gone, 0, 100, times(2)}))
			w.mustRun(ImportOptions{Quarters: 3})
			w.wantChange(q3, c.change)
			w.wantChange(q2, "-50.00 0 100 0 0 0 1")
			w.want("the smallest listed holder, per 1000 of old", `SELECT ARRAY(SELECT s/51 FROM unnest(shares) s)::text
				FROM own_holders WHERE symbol = 'AAA' AND manager_id = '151'`, c.older)
		})
	}
}

// 20 of 50 did nothing, and the others bought 0.15% to 0.45%.
func TestSuccessorFindsThoseWhoDidNothing(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, blocks(q3, [2]int{}, block{aaa, 0, 50, func(i int) int64 {
		if i < 20 {
			return int64(35_000 * (i + 1))
		}
		return int64(35 * (i + 1) * (100_150 + (i-20)*300/29) / 100)
	}}))
	w.publish(fileQ2, blocks(q2, [2]int{}, block{gone, 0, 50, func(i int) int64 { return int64(100_000 * (i + 1)) }}))
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "0.27 30 0 0 0 0 0.35")
}

func TestCommonRatio(t *testing.T) {
	some := func(n int, ratio float64) []float64 { return slices.Repeat([]float64{ratio}, n) }
	for name, c := range map[string]struct {
		ratios []float64
		want   float64
	}{
		"the most common":      {slices.Concat(some(4, 0.35), some(5, 0.5), some(3, 0.8)), 0.5},
		"a tie":                {slices.Concat(some(5, 0.35), some(5, 0.8), some(5, 1.6)), 0.8},
		"together the most":    {slices.Concat(some(3, 0.6985), some(4, 0.7), some(3, 0.7015), some(5, 1)), 0.7},
		"too far apart":        {slices.Concat(some(3, 0.69), some(3, 0.7), some(3, 0.71), some(5, 1)), 1},
		"near 1":               {some(5, 1.0009), 1},
		"not near 1":           {some(5, 1.004), 1.004},
		"near a known one":     {some(5, 0.2502), 0.25},
		"near 3:2":             {some(5, 1.4987), 1.5},
		"not near a known one": {some(5, 0.2512), 0.2512},
		"not near 2:3":         {some(5, 0.665), 0.665},
		// The large holdings say what the ratio is, not the one nearest 1.
		"rounded small holdings": {slices.Concat(some(2, 71.0/203), some(50, 0.35), some(3, 72.0/205)), 0.35},
	} {
		slices.Sort(c.ratios)
		if got := commonRatio(c.ratios); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// From the filings to the answer: nobody traded, and the count is from before
// the change.
func TestHoldersAfterAnOddRatio(t *testing.T) {
	a := newAPI(t)
	w := newWorldOn(t, a.Deps.DB)
	w.sec.files[framesQ3] = `{"data":[{"cik":1,"entityName":"A Inc","end":"2026-06-20","val":1000000}]}`
	w.publish(fileQ3, blocks(q3, [2]int{}, block{aaa, 0, 60, func(i int) int64 { return int64(35 * (i + 1)) }}))
	w.publish(fileQ2, blocks(q2, [2]int{}, block{gone, 0, 60, func(i int) int64 { return int64(100 * (i + 1)) }}))
	w.mustRun(ImportOptions{})
	in := a.stock("AAA")
	if in.Company == nil || in.Company.SharesOutstanding != 350_000 || in.Institutions == nil ||
		show(in.Institutions.ChangePercent) != "0" || show(in.Institutions.PercentOfCompany) != "18.3" ||
		!slices.Equal(in.Institutions.History, []periodShares{{q2, 64_050}, {q3, 64_050}}) {
		t.Errorf("stock = %+v %+v", in.Company, in.Institutions)
	}
	var got holdersDTO
	a.get(stockPath+"AAA/holders", &got)
	if len(got.Holders) != 50 {
		t.Fatalf("%d holders", len(got.Holders))
	}
	for i, h := range got.Holders {
		shares := int64(35 * (60 - i))
		if want := fmt.Sprintf("MANAGER %d %d unchanged 0", 160-i, shares); h.String() != want || *h.History[0].Shares != shares {
			t.Errorf("%s, before %d, want %s", h, *h.History[0].Shares, want)
		}
	}
}

// The same issuer's old code is found first, and is then the stock's only past.
func TestRetiredCodeIsJoinedFirst(t *testing.T) {
	w := newWorld(t)
	w.figi.answers[newCode] = match("AAA", "Common Stock")
	w.publish(fileQ3, crowd(60, q3, own(newCode, 100)))
	w.publish(fileQ2, crowd(60, q2, own(oldCode, 100), own(gone, 100)))
	w.mustRun(ImportOptions{})
	if got := w.logs.String(); !strings.Contains(got, "joined_codes=1 joined_successors=0") {
		t.Errorf("logs = %s", got)
	}
	w.wantHistory("101", "{100,100}")
}
