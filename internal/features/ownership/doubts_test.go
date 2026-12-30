package ownership

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// odd is a holding of AAA at a price that is neither right nor in thousands,
// where all others report $10.
func odd(shares int64) held { return held{code: aaa, shares: shares, value: shares * 3 / 10} }

// wantTotals checks AAA's shares and filers, oldest period first.
func (w *world) wantTotals(want ...string) {
	w.t.Helper()
	w.want("AAA in all", `SELECT concat_ws(' ', shares, filers) FROM own_stock_quarters WHERE symbol = 'AAA' ORDER BY period`, want...)
}

func (w *world) wantDoubts(doubtful, confirmed int) {
	w.t.Helper()
	want := fmt.Sprintf("doubtful_positions=%d confirmed_positions=%d", doubtful, confirmed)
	if !strings.Contains(w.logs.String(), want) {
		w.t.Errorf("no %q in the log: %s", want, w.logs)
	}
}

// Berkshire's class A in September 2026: one manager reports 231,595 shares
// after 8,523, and another 144,772 after none, at a price far from the others'.
func TestImpossibleHoldingIsUnknown(t *testing.T) {
	w := newWorld(t)
	brk := func(shares int64) held { return held{code: aaa, shares: shares, value: shares * 750_000} }
	w.publish(fileQ3, crowd(20, q3, brk(5000)), []filed{
		hr("1132699", q3, held{code: aaa, shares: 231_595, value: 3_000_000_000}, own(bbb, 10)),
		hr("1504492", q3, held{code: aaa, shares: 144_772, value: 0}),
	})
	w.publish(fileQ2, crowd(20, q2, brk(5000)), []filed{hr("1132699", q2, brk(8523)), hr("1504492", q2, own(bbb, 10))})
	w.mustRun(ImportOptions{})
	w.wantTotals("108523 21", "100000 20")
	w.wantChange(q3, "0.00 0 0 0 0 1 1")
	w.wantHistory("1132699", "{8523,NULL}")
	w.want("the other", `SELECT manager_id FROM own_holders WHERE symbol = 'AAA' AND manager_id = '1504492'`)
	w.want("book of an unknown holding", `SELECT coalesce(book_percent::text, '-') FROM own_holders WHERE manager_id = '1132699'`, "-")
	w.wantDoubts(2, 0)
}

// What is doubtful in itself, for one manager among 19 others with 100 shares at
// $10 each. It held 10 shares before.
func TestDoubtfulHoldings(t *testing.T) {
	const others = 19 * 100
	for name, c := range map[string]struct {
		shares, value int64
		others        int // 19 if zero
		doubtful      bool
	}{
		"right":                          {shares: 5000, value: 50_000},
		"a fifth of the price":           {shares: 5000, value: 10_000},
		"under a fifth":                  {shares: 5000, value: 9_900, doubtful: true},
		"five times the price":           {shares: 5000, value: 250_000},
		"over five times":                {shares: 5000, value: 251_000, doubtful: true},
		"in thousands":                   {shares: 5000, value: 50},
		"in thousands, 0.7":              {shares: 5000, value: 35},
		"in thousands, under 0.7":        {shares: 5000, value: 34, doubtful: true},
		"in thousands, 1.4":              {shares: 5000, value: 70},
		"in thousands, over 1.4":         {shares: 5000, value: 71, doubtful: true},
		"times a thousand":               {shares: 5000, value: 50_000_000},
		"times 700":                      {shares: 5000, value: 35_000_000},
		"times 690":                      {shares: 5000, value: 34_500_000, doubtful: true},
		"times 1400":                     {shares: 5000, value: 70_000_000},
		"times 1410":                     {shares: 5000, value: 70_500_000, doubtful: true},
		"value is the shares":            {shares: 5000, value: 5000},
		"nearly the shares":              {shares: 5000, value: 5001, doubtful: true},
		"no value":                       {shares: 5000, value: 0, doubtful: true},
		"1% of all shares":               {shares: 20, value: 1, doubtful: true},
		"under 1%":                       {shares: 19, value: 1},
		"1% to the share":                {shares: 100, value: 150, others: 99, doubtful: true},
		"a share less":                   {shares: 99, value: 150, others: 99},
		"10 with a price":                {shares: 5000, value: 9_900, others: 9, doubtful: true},
		"9 with a price":                 {shares: 5000, value: 9_900, others: 8},
		"9 with a price and one without": {shares: 5000, value: 0, others: 9},
	} {
		t.Run(name, func(t *testing.T) {
			if c.others == 0 {
				c.others = others / 100
			}
			w := newWorld(t)
			w.publish(fileQ3, crowd(c.others, q3, own(aaa, 100)), []filed{hr("900", q3, held{code: aaa, shares: c.shares, value: c.value})})
			w.publish(fileQ2, crowd(c.others, q2, own(aaa, 100)), []filed{hr("900", q2, own(aaa, 1))})
			w.mustRun(ImportOptions{})
			history, doubts := fmt.Sprintf("{1,%d}", c.shares), 0
			if c.doubtful {
				history, doubts = "{1,NULL}", 1
			}
			w.wantDoubts(doubts, 0)
			if c.others < topHolders { // else it is too small to be listed
				w.wantHistory("900", history)
			}
		})
	}
}

// A price a thousand times too small says "value in thousands" only for a manager
// that does so in at least half of its holdings. Here it is manager 900's, which
// has up to three stocks. Its AAA is large.
func TestDoubtfulInThousands(t *testing.T) {
	const ccc = "000000042"
	thousands := func(code string, shares int64) held { return held{code: code, shares: shares, value: shares / 100} }
	for name, c := range map[string]struct {
		q3, q2              []held
		ccc                 int // other managers with CCC, 20 if zero
		history             string
		doubtful, confirmed int
	}{
		"in dollars otherwise": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100), own(ccc, 100)}, q2: []held{own(aaa, 1)},
			history: "{1,NULL}", doubtful: 1,
		},
		"confirmed": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100), own(ccc, 100)}, q2: []held{own(aaa, 4000)},
			history: "{4000,5000}", doubtful: 1, confirmed: 1,
		},
		"all in thousands": {
			q3: []held{thousands(aaa, 5000), thousands(bbb, 5000), thousands(ccc, 100)}, q2: []held{own(aaa, 1)},
			history: "{1,5000}",
		},
		"the only one": {
			q3: []held{thousands(aaa, 5000)}, q2: []held{own(aaa, 1)},
			history: "{1,5000}",
		},
		"half": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100)}, q2: []held{own(aaa, 1)},
			history: "{1,5000}",
		},
		"half of those with a value": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100), {code: ccc, shares: 10}}, q2: []held{own(aaa, 1)},
			history: "{1,5000}",
		},
		"half where the price is known": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100), own(ccc, 100)}, q2: []held{own(aaa, 1)}, ccc: 8,
			history: "{1,5000}",
		},
		"in thousands only the quarter before": {
			q3: []held{thousands(aaa, 5000), own(bbb, 100), own(ccc, 100)}, q2: []held{thousands(aaa, 100), thousands(bbb, 100)},
			history: "{100,NULL}", doubtful: 1,
		},
		"a thousand times too large": {
			q3: []held{{code: aaa, shares: 5000, value: 50_000_000}, own(bbb, 100), own(ccc, 100)}, q2: []held{own(aaa, 1)},
			history: "{1,5000}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.figi.answers[ccc] = match("CCC", "Common Stock")
			others := crowd(20, q3, own(aaa, 100), own(bbb, 100), own(ccc, 100))
			if c.ccc > 0 {
				for i := range others[c.ccc:] {
					others[c.ccc+i].rows = others[c.ccc+i].rows[:2]
				}
			}
			w.publish(fileQ3, others, []filed{hr("900", q3, c.q3...)})
			w.publish(fileQ2, crowd(20, q2, own(aaa, 100), own(bbb, 100), own(ccc, 100)), []filed{hr("900", q2, c.q2...)})
			w.mustRun(ImportOptions{})
			w.wantHistory("900", c.history)
			w.wantDoubts(c.doubtful, c.confirmed)
		})
	}
}

// TestDoubtfulInAQuarter has the holding of one manager in three quarters.
// Twenty others keep 100 shares each.
func TestDoubtfulInAQuarter(t *testing.T) {
	for name, c := range map[string]struct {
		q1, q2, q3 held
		totals     []string
		toQ2, toQ3 string
		history    string // empty when it is not listed, being unknown in both newest
		confirmed  int
	}{
		"in the newest": {
			own(aaa, 100), own(aaa, 100), odd(9000),
			[]string{"2100 21", "2100 21", "2000 20"},
			"0.00 0 0 0 0 0 1", "0.00 0 0 0 0 1 1", "{100,100,NULL}", 0,
		},
		"in the middle": {
			own(aaa, 100), odd(9000), own(aaa, 300),
			[]string{"2100 21", "2000 20", "2300 21"},
			"0.00 0 0 0 0 1 1", "0.00 0 0 0 0 0 1", "{100,NULL,300}", 0,
		},
		"in the oldest": {
			odd(9000), own(aaa, 100), own(aaa, 100),
			[]string{"2000 20", "2100 21", "2100 21"},
			"0.00 0 0 0 0 0 1", "0.00 0 0 0 0 0 1", "{NULL,100,100}", 0,
		},
		// As one manager of IVV, with 15.4 million shares in both quarters.
		"the newest confirmed": {
			own(aaa, 100), own(aaa, 9000), odd(9000),
			[]string{"2100 21", "11000 21", "11000 21"},
			"423.81 1 0 0 0 0 1", "0.00 0 0 0 0 0 1", "{100,9000,9000}", 1,
		},
		"the middle confirmed by the newer": {
			own(aaa, 100), odd(6000), own(aaa, 9000),
			[]string{"2100 21", "8000 21", "11000 21"},
			"280.95 1 0 0 0 0 1", "37.50 1 0 0 0 0 1", "{100,6000,9000}", 1,
		},
		"the middle confirmed by the older": {
			own(aaa, 6000), odd(9000), own(aaa, 100),
			[]string{"8000 21", "11000 21", "2100 21"},
			"37.50 1 0 0 0 0 1", "-80.91 0 1 0 0 0 1", "{6000,9000,100}", 1,
		},
		"the oldest confirmed": {
			odd(9000), own(aaa, 9000), own(aaa, 100),
			[]string{"11000 21", "11000 21", "2100 21"},
			"0.00 0 0 0 0 0 1", "-80.91 0 1 0 0 0 1", "{9000,9000,100}", 1,
		},
		"more than 1.5 times": {
			own(aaa, 5990), odd(9000), own(aaa, 13510),
			[]string{"7990 21", "2000 20", "15510 21"},
			"0.00 0 0 0 0 1 1", "0.00 0 0 0 0 0 1", "{5990,NULL,13510}", 0,
		},
		"two doubtful do not confirm each other": {
			own(aaa, 100), odd(9000), odd(9000),
			[]string{"2100 21", "2000 20", "2000 20"},
			"0.00 0 0 0 0 1 1", "0.00 0 0 0 0 0 1", "", 0,
		},
		"a chain is confirmed only next to a sure one": {
			own(aaa, 9000), odd(9000), odd(9000),
			[]string{"11000 21", "11000 21", "2000 20"},
			"0.00 0 0 0 0 0 1", "0.00 0 0 0 0 1 1", "{9000,9000,NULL}", 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			for _, q := range []struct {
				file, period string
				one          held
			}{{fileQ3, q3, c.q3}, {fileQ2, q2, c.q2}, {fileQ1, q1, c.q1}} {
				w.publish(q.file, crowd(20, q.period, own(aaa, 100)), []filed{hr("900", q.period, q.one)})
			}
			w.mustRun(ImportOptions{Quarters: 3})
			w.wantTotals(c.totals...)
			w.wantChange(q2, c.toQ2)
			w.wantChange(q3, c.toQ3)
			if c.history == "" {
				w.want("the manager", `SELECT shares::text FROM own_holders WHERE manager_id = '900'`)
			} else {
				w.wantHistory("900", c.history)
			}
			doubtful := 0
			for _, h := range []held{c.q1, c.q2, c.q3} {
				if h.value != h.shares*10 {
					doubtful++
				}
			}
			w.wantDoubts(doubtful, c.confirmed)
		})
	}
}

// Only a holding with a believable price confirms one, not one that was let
// through because it is small or the price is not known well enough.
func TestWhatConfirmsADoubtfulHolding(t *testing.T) {
	const ccc = "000000042"
	thousands := func(code string, shares int64) held { return held{code: code, shares: shares, value: shares / 100} }
	for name, c := range map[string]struct {
		before    []held // manager 900's in the older quarter
		others    int    // that hold AAA there, 20 if zero
		each      int64  // what they hold, 100 if zero
		price     int64  // and at what price, $10 if zero
		confirmed bool
	}{
		"the right price":                  {before: []held{own(aaa, 9000)}, confirmed: true},
		"a thousand times too large":       {before: []held{{code: aaa, shares: 9000, value: 90_000_000}}, confirmed: true},
		"value is the shares":              {before: []held{{code: aaa, shares: 9000, value: 9000}}, confirmed: true},
		"in thousands":                     {before: []held{thousands(aaa, 9000)}, confirmed: true},
		"small, the right price":           {before: []held{own(aaa, 9000)}, each: 100_000, confirmed: true},
		"small, a wrong price":             {before: []held{odd(9000)}, each: 100_000},
		"small, no value":                  {before: []held{{code: aaa, shares: 9000}}, each: 100_000},
		"small, dollars otherwise":         {before: []held{thousands(aaa, 9000), own(bbb, 10), own(ccc, 10)}, each: 100_000},
		"the right price of the quarter":   {before: []held{at(aaa, 100, 9000)}, price: 100, confirmed: true},
		"right only for the other quarter": {before: []held{own(aaa, 9000)}, each: 100_000, price: 100},
		"few prices, the right one":        {before: []held{own(aaa, 9000)}, others: 8, confirmed: true},
		"few prices, a wrong one":          {before: []held{odd(9000)}, others: 8},
		"few prices, thousands":            {before: []held{thousands(aaa, 9000), thousands(bbb, 1000)}, others: 8, confirmed: true},
		"few prices, thousands only now":   {before: []held{thousands(aaa, 9000)}, others: 8},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.figi.answers[ccc] = match("CCC", "Common Stock")
			others := crowd(20, q2, at(aaa, max(c.price, 10), max(c.each, 100)), own(bbb, 100), own(ccc, 100))
			if c.others > 0 {
				for i := range others[c.others:] {
					others[c.others+i].rows = others[c.others+i].rows[1:]
				}
			}
			w.publish(fileQ3, crowd(20, q3, own(aaa, 100)), []filed{hr("900", q3, odd(9000))})
			w.publish(fileQ2, others, []filed{hr("900", q2, c.before...)})
			w.mustRun(ImportOptions{})
			if c.confirmed {
				w.wantHistory("900", "{9000,9000}")
				w.wantDoubts(1, 1)
			} else {
				w.wantHistory("900", "{9000,NULL}")
				w.wantDoubts(1, 0)
			}
		})
	}
}

// A group that fell sharply is told from all it holds, also in a stock that
// waits for an older quarter, and with its confirmed holdings.
func TestWarnsOfAGroupThatFell(t *testing.T) {
	const vanguard = "102909"
	for name, c := range map[string]struct {
		q1, q2, q3 held // the group's
		other      held // another manager's in q2; a doubtful one makes the stock wait
		warns      bool
	}{
		"fell":                         {own(aaa, 9000), own(aaa, 9000), own(aaa, 100), own(aaa, 100), true},
		"did not":                      {own(aaa, 9000), own(aaa, 9000), own(aaa, 9000), own(aaa, 100), false},
		"fell in a stock that waits":   {own(aaa, 9000), own(aaa, 9000), own(aaa, 100), odd(9000), true},
		"did not in one that waits":    {own(aaa, 9000), own(aaa, 9000), own(aaa, 9000), odd(9000), false},
		"confirmed now":                {own(aaa, 9000), own(aaa, 9000), odd(9000), own(aaa, 100), false},
		"confirmed before":             {own(aaa, 9000), odd(9000), own(aaa, 100), own(aaa, 100), true},
		"not confirmed, so not a fall": {own(aaa, 100), odd(9000), own(aaa, 100), own(aaa, 100), false},
		// What it holds is not known, which is worth a look as well.
		"not confirmed now": {own(aaa, 9000), own(aaa, 9000), odd(90_000), own(aaa, 100), true},
		// Two shares now for one before.
		"half, after a split": {at(aaa, 20, 9000), at(aaa, 20, 9000), own(aaa, 9000), at(aaa, 20, 100), true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.publish(fileQ3, crowd(20, q3, own(aaa, 100), own(bbb, 100)), []filed{hr(vanguard, q3, c.q3)})
			before := own(aaa, 100)
			if c.q2.value == c.q2.shares*20 {
				before = at(aaa, 20, 50)
			}
			w.publish(fileQ2, crowd(20, q2, before, own(bbb, 100)), []filed{hr(vanguard, q2, c.q2), hr("900", q2, c.other)})
			w.publish(fileQ1, crowd(20, q1, before, own(bbb, 100)), []filed{hr(vanguard, q1, c.q1)})
			w.mustRun(ImportOptions{Quarters: 3})
			if got := strings.Contains(w.logs.String(), "a group fell sharply"); got != c.warns {
				t.Errorf("warned: %v, want %v: %s", got, c.warns, w.logs)
			}
		})
	}
}

// The factor of 1.5 is on top of a split, here 4:1 to June and 1:2 to September.
func TestDoubtfulAcrossASplit(t *testing.T) {
	w := newWorld(t)
	oddAt := func(price, shares int64) held {
		return held{code: aaa, shares: shares, value: shares * price * 3 / 100}
	}
	w.publish(fileQ3, crowd(20, q3, at(aaa, 20, 200)), []filed{
		hr("900", q3, at(aaa, 20, 10)), hr("901", q3, oddAt(20, 2000)), hr("902", q3, oddAt(20, 4000)),
		hr("904", q3, at(aaa, 20, 2000)),
	})
	w.publish(fileQ2, crowd(20, q2, at(aaa, 10, 400)), []filed{
		hr("900", q2, oddAt(10, 4000)), hr("901", q2, at(aaa, 10, 4000)), hr("902", q2, at(aaa, 10, 4000)), hr("903", q2, oddAt(10, 1000)),
		hr("904", q2, oddAt(10, 4000)),
	})
	w.publish(fileQ1, crowd(20, q1, at(aaa, 40, 100)), []filed{hr("900", q1, at(aaa, 40, 1000)), hr("903", q1, at(aaa, 40, 1000))})
	w.mustRun(ImportOptions{Quarters: 3})
	w.wantHistory("900", "{2000,2000,10}")
	w.wantHistory("901", "{NULL,2000,2000}")
	w.wantHistory("902", "{NULL,2000,NULL}")
	w.wantHistory("904", "{NULL,2000,2000}")
	w.want("the fourth", `SELECT shares::text FROM own_holders WHERE manager_id = '903'`)
	w.wantDoubts(5, 3)
}

// A split needs ten managers with the stock in both quarters. A doubtful one is
// still one of them.
func TestSplitCountsTheDoubtful(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(9, q3, at(aaa, 40, 100)), []filed{hr("900", q3, held{code: aaa, shares: 9000, value: 9001}), hr("901", q3, at(aaa, 40, 10))})
	w.publish(fileQ2, crowd(9, q2, at(aaa, 10, 400)), []filed{hr("900", q2, at(aaa, 10, 400)), hr("901", q2, own(bbb, 1))})
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "1.11 0 0 1 0 1 0.25")
	w.wantDoubts(1, 0)
}

// Of a group with one unknown member the rest is not the whole. It stays in the
// totals, and says nothing about what the group did.
func TestDoubtfulMemberOfAGroup(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(20, q3, own(aaa, 100)), []filed{hr("2100119", q3, own(aaa, 300)), hr("2100121", q3, odd(90_000))})
	w.publish(fileQ2, crowd(20, q2, own(aaa, 100)), []filed{hr("2100119", q2, own(aaa, 300)), hr("2100121", q2, own(aaa, 500))})
	w.mustRun(ImportOptions{})
	w.wantTotals("2800 22", "2300 21")
	w.wantChange(q3, "0.00 0 0 0 0 1 1")
	w.wantHistory("vanguard", "{800,NULL}")
	w.wantDoubts(1, 0)
}

// A member may also confirm another's holding: a group moves them around.
func TestDoubtfulConfirmedByTheGroup(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(20, q3, own(aaa, 100)), []filed{hr("2100121", q3, odd(9000))})
	w.publish(fileQ2, crowd(20, q2, own(aaa, 100)), []filed{hr("102909", q2, own(aaa, 9000))})
	w.mustRun(ImportOptions{})
	w.wantChange(q3, "0.00 0 0 0 0 0 1")
	w.wantHistory("vanguard", "{9000,9000}")
	w.wantDoubts(1, 1)
}

// An unknown holding is not in what the manager holds in all, and a confirmed
// one is.
func TestBooksWithDoubtfulHoldings(t *testing.T) {
	w := newWorld(t)
	w.publish(fileQ3, crowd(20, q3, own(aaa, 100), own(bbb, 100)), []filed{
		hr("900", q3, odd(9000), own(bbb, 1000)), hr("901", q3, odd(3000), own(bbb, 1000)),
	})
	w.publish(fileQ2, crowd(20, q2, own(aaa, 100), own(bbb, 100)), []filed{hr("901", q2, own(aaa, 3000))})
	w.mustRun(ImportOptions{})
	w.want("books", `SELECT concat_ws(' ', symbol, manager_id, book_percent) FROM own_holders
		WHERE manager_id IN ('900', '901') ORDER BY 1`, "AAA 901 75", "BBB 900 100", "BBB 901 25")
}

// The order in which stocks are finished must not show.
func TestDoubtfulImportTwiceIsTheSame(t *testing.T) {
	w := newWorld(t)
	for file, period := range map[string]string{fileQ3: q3, fileQ2: q2, fileQ1: q1} {
		var last []filed
		for i := range 9 {
			last = append(last, hr(fmt.Sprint(900+i), period, odd(int64(1000+i*700)), own(bbb, int64(5+i))))
		}
		w.publish(file, crowd(30, period, own(aaa, 100), own(bbb, 7)), last)
	}
	w.mustRun(ImportOptions{Quarters: 3})
	first := w.dump()
	w.mustRun(ImportOptions{Quarters: 3, Force: true})
	for table, rows := range w.dump() {
		if !slices.Equal(rows, first[table]) {
			t.Errorf("%s differs", table)
		}
	}
}
