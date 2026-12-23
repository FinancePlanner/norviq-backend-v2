// Command cadence-backtest compares Cadence-sized monthly buying with plain
// DCA over a read-only dump of the staging database, and writes the tables
// the owner decides Gate G1 from.
//
//	go run ./cmd/cadence-backtest -dump dump.jsonl -out report.md [-now 2026-12-23]
//
// Each dump line is one symbol, as dump.sql writes it:
//
//	{"symbol":"AAPL","type":"EQUITY","financials":{...},"bars":[[date,adjusted_close,provider],...],"anchors":[[date,close]]}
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
	"time"

	"norviq-api/internal/features/cadence"
)

func main() {
	dump := flag.String("dump", "", "dump.jsonl from dump.sql")
	out := flag.String("out", "", "markdown report to write")
	nowFlag := flag.String("now", "", "as-of date (YYYY-MM-DD); default: the day after the newest bar")
	flag.Parse()
	if *dump == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*dump, *out, *nowFlag); err != nil {
		log.Fatal(err)
	}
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
	log.Printf("%d symbols: %d comparable, %d trend-only, %d skipped; report %s",
		r.Symbols, r.ComparableNames, len(r.TrendOnlyNames), len(r.Skipped), outPath)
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
		months := map[lensKey][]cadence.MonthZone{}
		for _, k := range []lensKey{{cadence.LensTrend, false}, {cadence.LensValuation, false}, {cadence.LensValuation, true}} {
			months[k] = cadence.MonthlyZones(in.Bars, in.Ratios, cadence.BacktestOptions{Lens: k.lens, PSSiblingUndefined: k.sib, IsETF: in.IsFund}, now)
		}
		trend := months[lensKey{cadence.LensTrend, false}]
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
			r.Skipped[in.Symbol] = "no confirmed zone"
			continue
		}
		trendOnly = append(trendOnly, series{Symbol: in.Symbol, Months: trend, Start: start})
		r.TrendOnlyNames = append(r.TrendOnlyNames, in.Symbol)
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
	vr := variantResult{Variant: v, Mix: mixFor(all)}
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
