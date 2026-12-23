// Command cadence-backtest compares Cadence-sized monthly buying with plain
// DCA over a read-only dump of the staging database, and writes the tables
// the owner decides Gate G1 from.
//
//	go run ./cmd/cadence-backtest -dump dump.jsonl -out report.md [-now 2026-12-23]
//	go run ./cmd/cadence-backtest -dump dump.jsonl -trace AAPL@2019-03 [-trace-lens trend -trace-extended 0.5]
//
// Each dump line is one symbol, as dump.sql writes it:
//
//	{"symbol":"AAPL","type":"EQUITY","financials":{...},
//	 "bars":[[date,close,adjusted_close,provider],...],"anchors":[[date,close]],
//	 "stored":[[period_end,zone,basis,rule_version],...]}
//
// Keep the dump and the report outside the repository: they hold
// production-shaped data.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"norviq-api/internal/features/cadence"
)

func main() {
	dump := flag.String("dump", "", "dump.jsonl from dump.sql")
	out := flag.String("out", "", "markdown report to write")
	nowFlag := flag.String("now", "", "as-of date (YYYY-MM-DD); default: the day after the newest bar")
	traceSpec := flag.String("trace", "", "print one window month by month instead: SYMBOL@YYYY-MM")
	traceLens := flag.String("trace-lens", "valuation", "trace: trend or valuation")
	traceExt := flag.Float64("trace-extended", 0, "trace: Extended multiplier")
	traceSib := flag.Bool("trace-sibling", false, "trace: P/S-sibling rule")
	traceMonths := flag.Int("trace-months", 12, "trace: window length in months")
	flag.Parse()
	if *dump == "" || (*out == "" && *traceSpec == "") {
		flag.Usage()
		os.Exit(2)
	}
	if *traceSpec != "" {
		lens, ok := cadence.ParseLens(*traceLens)
		if !ok {
			log.Fatalf("unknown lens %q", *traceLens)
		}
		o := cadence.BacktestOptions{Lens: lens, ExtendedMultiplier: *traceExt, PSSiblingUndefined: *traceSib}
		if err := runTrace(*dump, *nowFlag, *traceSpec, o, *traceMonths); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(*dump, *out, *nowFlag); err != nil {
		log.Fatal(err)
	}
}

func runTrace(dumpPath, nowFlag, spec string, o cadence.BacktestOptions, length int) error {
	f, err := os.Open(dumpPath)
	if err != nil {
		return err
	}
	defer f.Close()
	lines, err := readDump(f)
	if err != nil {
		return err
	}
	now, err := asOf(lines, nowFlag)
	if err != nil {
		return err
	}
	return trace(os.Stdout, lines, now, spec, o, length)
}

func run(dumpPath, outPath, nowFlag string) error {
	f, err := os.Open(dumpPath)
	if err != nil {
		return err
	}
	defer f.Close()
	lines, err := readDump(f)
	if err != nil {
		return err
	}
	now, err := asOf(lines, nowFlag)
	if err != nil {
		return err
	}
	r, err := build(lines, now)
	if err != nil {
		return err
	}
	o, err := os.Create(outPath)
	if err != nil {
		return err
	}
	if err := writeReport(o, r); err != nil {
		_ = o.Close()
		return err
	}
	log.Printf("%d symbols: %d comparable, %d trend-only, %d skipped, %d without a zone; report %s",
		r.Symbols, r.ComparableNames, len(r.TrendOnlyNames), len(r.Skipped), len(r.NoZone), outPath)
	if r.CrossCheck.Rows == 0 {
		log.Print("WARNING: cross-check not run: no stored zone in the dump")
	} else if len(r.CrossCheck.Mismatches) > 0 {
		log.Printf("WARNING: %d of %d stored zones not reproduced; see Data notes", len(r.CrossCheck.Mismatches), r.CrossCheck.Rows)
	}
	return o.Close()
}

// readDump decodes a stream of JSON objects. A line can be megabytes (a full
// bar history plus the financials payload), so no line scanner is used.
func readDump(r io.Reader) ([]dumpLine, error) {
	dec := json.NewDecoder(r)
	var out []dumpLine
	for {
		var l dumpLine
		err := dec.Decode(&l)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("dump record %d: %w", len(out)+1, err)
		}
		if l.Symbol == "" {
			return nil, fmt.Errorf("dump record %d has no symbol", len(out)+1)
		}
		out = append(out, l)
	}
}

func asOf(lines []dumpLine, flagValue string) (time.Time, error) {
	if flagValue != "" {
		return time.Parse(time.DateOnly, flagValue)
	}
	var newest time.Time
	for i := range lines {
		for _, b := range lines[i].Bars {
			if b.Date.After(newest) {
				newest = b.Date
			}
		}
	}
	if newest.IsZero() {
		return time.Time{}, errors.New("no bars in the dump")
	}
	return newest.AddDate(0, 0, 1), nil
}

// build runs every variant. Comparable symbols have at least one
// valuation-led month and start their windows there under every variant;
// the rest run on trend from their first real zone.
func build(lines []dumpLine, now time.Time) (*report, error) {
	anchored := false
	for i := range lines {
		anchored = anchored || len(lines[i].Anchors) > 0
	}
	if !anchored {
		return nil, errors.New("no record carries anchors: was the dump made from an older dump.sql?")
	}
	r := &report{
		Now: now, Symbols: len(lines),
		Skipped: map[string]string{}, Notes: map[string][]string{}, Quarters: map[string]map[cadence.Metric]int{},
	}
	type lensKey struct {
		lens cadence.Lens
		sib  bool
	}
	comparable := map[lensKey][]series{}
	var trendOnly []series
	for i := range lines {
		in := prepare(&lines[i], now)
		if in.Skip != "" {
			r.Skipped[in.Symbol] = in.Skip
			continue
		}
		if len(in.Notes) > 0 {
			r.Notes[in.Symbol] = in.Notes
		}
		r.Quarters[in.Symbol] = in.Quarters
		r.Bars += len(in.Bars)
		r.AdjustedDiffers += in.AdjustedDiffers
		months := map[lensKey][]cadence.MonthZone{}
		for _, k := range []lensKey{{cadence.LensTrend, false}, {cadence.LensValuation, false}, {cadence.LensValuation, true}} {
			months[k] = cadence.MonthlyZones(in.Bars, in.Ratios, cadence.BacktestOptions{Lens: k.lens, PSSiblingUndefined: k.sib, IsETF: in.IsFund}, now)
		}
		trend := months[lensKey{cadence.LensTrend, false}]
		if len(lines[i].Stored) > 0 {
			jobMonths := cadence.MonthlyZones(jobWindow(in.Bars, now), in.Ratios, cadence.BacktestOptions{Lens: cadence.LensValuation, IsETF: in.IsFund}, now)
			r.CrossCheck.add(in.Symbol, lines[i].Stored, jobMonths)
		}
		for k, ms := range months {
			if !aligned(trend, ms) {
				return nil, fmt.Errorf("%s: %s months do not line up with trend", in.Symbol, k.lens)
			}
		}
		if start := firstValuationLed(months[lensKey{cadence.LensValuation, false}]); start >= 0 {
			for k, ms := range months {
				comparable[k] = append(comparable[k], series{Symbol: in.Symbol, Months: ms, Start: start})
			}
			r.ComparableNames++
			continue
		}
		start := firstZoned(trend)
		if start < 0 {
			r.NoZone = append(r.NoZone, in.Symbol)
			continue
		}
		trendOnly = append(trendOnly, series{Symbol: in.Symbol, Months: trend, Start: start})
		r.TrendOnlyNames = append(r.TrendOnlyNames, in.Symbol)
	}
	if r.ComparableNames == 0 {
		return nil, errors.New("no comparable symbols: no symbol has a valuation-led month")
	}
	for _, v := range variants() {
		k := lensKey{v.Opts.Lens, v.Opts.PSSiblingUndefined}
		r.Comparable = append(r.Comparable, runVariant(v, comparable[k]))
		if v.Opts.Lens == cadence.LensTrend {
			r.TrendOnly = append(r.TrendOnly, runVariant(v, trendOnly))
		}
	}
	return r, nil
}

func runVariant(v variant, all []series) variantResult {
	vr := variantResult{Variant: v, Mix: mixFor(all), Diag: diagnose(all, v.Opts)}
	for _, length := range windowLengths {
		vr.Stats = append(vr.Stats, statsFor(all, v.Opts, length))
	}
	return vr
}

func aligned(a, b []cadence.MonthZone) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].PeriodEnd.Equal(b[i].PeriodEnd) {
			return false
		}
	}
	return true
}

func firstValuationLed(ms []cadence.MonthZone) int {
	for i, m := range ms {
		if m.Basis == cadence.LensValuation {
			return i
		}
	}
	return -1
}

func firstZoned(ms []cadence.MonthZone) int {
	for i, m := range ms {
		if m.Zone != cadence.ZoneInsufficient {
			return i
		}
	}
	return -1
}

// add checks one symbol's stored rows of the current rule version.
func (c *crossCheck) add(symbol string, stored []storedRow, months []cadence.MonthZone) {
	byEnd := make(map[time.Time]cadence.MonthZone, len(months))
	for _, m := range months {
		byEnd[m.PeriodEnd] = m
	}
	for _, z := range stored {
		if z.RuleVersion != cadence.RuleVersion {
			continue
		}
		c.Rows++
		m, ok := byEnd[z.PeriodEnd]
		switch {
		case !ok:
			c.Mismatches = append(c.Mismatches, fmt.Sprintf("%s %s: stored %s/%s, not computed", symbol, z.PeriodEnd.Format(time.DateOnly), z.Zone, z.Basis))
		case m.Zone != z.Zone || m.Basis != z.Basis:
			c.Mismatches = append(c.Mismatches, fmt.Sprintf("%s %s: stored %s/%s, runner %s/%s", symbol, z.PeriodEnd.Format(time.DateOnly), z.Zone, z.Basis, m.Zone, m.Basis))
		default:
			c.Match++
		}
	}
}

// trace writes one symbol's window month by month: spec is SYMBOL@YYYY-MM,
// the window's first month end.
func trace(w io.Writer, lines []dumpLine, now time.Time, spec string, o cadence.BacktestOptions, length int) error {
	symbol, month, ok := strings.Cut(spec, "@")
	start, err := time.Parse("2006-01", month)
	if !ok || err != nil {
		return fmt.Errorf("trace %q: want SYMBOL@YYYY-MM", spec)
	}
	for i := range lines {
		if !strings.EqualFold(lines[i].Symbol, symbol) {
			continue
		}
		in := prepare(&lines[i], now)
		if in.Skip != "" {
			return fmt.Errorf("trace %s: skipped: %s", symbol, in.Skip)
		}
		o.IsETF = in.IsFund
		ms := cadence.MonthlyZones(in.Bars, in.Ratios, o, now)
		from := -1
		for j, m := range ms {
			if m.PeriodEnd.Year() == start.Year() && m.PeriodEnd.Month() == start.Month() {
				from = j
			}
		}
		if from < 0 || from+length >= len(ms) {
			return fmt.Errorf("trace %s: no %d-month window from %s", symbol, length, month)
		}
		res, steps := cadence.SimulateTrace(ms, from, from+length, o)
		if why := uncounted(in, ms, from, length, now); why != "" {
			fmt.Fprintf(w, "warning: this window is not counted in the report (%s)\n", why)
		}
		fmt.Fprintf(w, "window %s %s .. %s, lens %s, Extended %gx, P/S sibling %v, start zone %s/%s\n",
			in.Symbol, res.Start.Format(time.DateOnly), res.End.Format(time.DateOnly), o.Lens, o.ExtendedMultiplier, o.PSSiblingUndefined, ms[from].Zone, ms[from].Basis)
		fmt.Fprintln(w, "month_end\tclose\tsized_by\tsized_by_basis\twant\tspend\tbank\tshares\tplain_shares")
		for j, s := range steps {
			fmt.Fprintf(w, "%s\t%.4f\t%s\t%s\t%g\t%g\t%g\t%.6f\t%.6f\n",
				s.PeriodEnd.Format(time.DateOnly), s.Close, s.SizedBy, ms[from+j].Basis, s.Want, s.Spend, s.Bank, s.Shares, s.PlainShares)
		}
		fmt.Fprintf(w, "cadence end %.6f (spent %g, idle %g)  plain end %.6f  ratio %.4f\n",
			res.Cadence.EndValue, res.Cadence.Spent, res.Cadence.Contributed-res.Cadence.Spent, res.Plain.EndValue, res.Cadence.EndValue/res.Plain.EndValue)
		return nil
	}
	return fmt.Errorf("trace %s: not in the dump", symbol)
}

// uncounted says why the report leaves out the window from..from+length of
// ms, or "": it starts before the symbol's first counted month (the same for
// every variant), or spans a gap in the month-end samples.
func uncounted(in symbolInput, ms []cadence.MonthZone, from, length int, now time.Time) string {
	val := cadence.MonthlyZones(in.Bars, in.Ratios, cadence.BacktestOptions{Lens: cadence.LensValuation, IsETF: in.IsFund}, now)
	start, kind := firstValuationLed(val), "valuation-led"
	if start < 0 {
		trend := cadence.MonthlyZones(in.Bars, in.Ratios, cadence.BacktestOptions{Lens: cadence.LensTrend}, now)
		start, kind = firstZoned(trend), "zoned"
	}
	switch {
	case start < 0:
		return "the symbol has no confirmed zone"
	case from < start:
		return fmt.Sprintf("it starts before the first %s month, %s", kind, ms[start].PeriodEnd.Format(time.DateOnly))
	case monthIndex(ms[from+length].PeriodEnd)-monthIndex(ms[from].PeriodEnd) != length:
		return "it spans a gap in the month-end samples"
	}
	return ""
}

// jobHistoryYears is the zones job's window (zonesHistoryYears).
const jobHistoryYears = 21

// jobWindow is the bars the zones job reads on the dump date: 21 years back.
func jobWindow(bars []cadence.Bar, now time.Time) []cadence.Bar {
	from := now.AddDate(-jobHistoryYears, 0, 0)
	var out []cadence.Bar
	for _, b := range bars {
		if !b.Date.Before(from) {
			out = append(out, b)
		}
	}
	return out
}
