package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/features/cadence"
)

// tieBand is how close to plain DCA a window must end to count as tied.
const tieBand = 0.005

// windowLengths are 1, 5 and 10 years, in months.
var windowLengths = []int{12, 60, 120}

// series is one symbol's confirmed months under one lens; windows start at
// Start or later.
type series struct {
	Symbol string
	Months []cadence.MonthZone
	Start  int
}

// windowStats summarizes every window of one length for one variant.
type windowStats struct {
	Length, Windows, Stocks int
	// Skipped counts symbols with no clean window of this length.
	Skipped                         int
	Ahead, Behind, Tied             float64 // shares of windows
	MedianRatio, P10Ratio, P90Ratio float64 // cadence end value / plain end value
	MedianStockMedian               float64
	MedianMaxIdle                   float64 // in monthly contributions
	FirstStart, LastEnd             time.Time
}

func monthIndex(t time.Time) int { return t.Year()*12 + int(t.Month()) - 1 }

// statsFor runs every window of length months that starts at or after a
// series' Start and spans exactly length calendar months (a gap in the
// month-end samples drops the windows across it).
func statsFor(all []series, o cadence.BacktestOptions, length int) windowStats {
	st := windowStats{Length: length}
	var ratios, idle, stockMedians []float64
	ahead, behind := 0, 0
	for _, s := range all {
		var mine []float64
		for from := s.Start; from+length < len(s.Months); from++ {
			to := from + length
			if monthIndex(s.Months[to].PeriodEnd)-monthIndex(s.Months[from].PeriodEnd) != length {
				continue
			}
			w := cadence.Simulate(s.Months, from, to, o)
			r := w.Cadence.EndValue / w.Plain.EndValue
			switch {
			case r > 1+tieBand:
				ahead++
			case r < 1-tieBand:
				behind++
			}
			mine = append(mine, r)
			idle = append(idle, w.Cadence.MaxIdle)
			if st.FirstStart.IsZero() || w.Start.Before(st.FirstStart) {
				st.FirstStart = w.Start
			}
			if w.End.After(st.LastEnd) {
				st.LastEnd = w.End
			}
		}
		if len(mine) == 0 {
			st.Skipped++
			continue
		}
		ratios = append(ratios, mine...)
		stockMedians = append(stockMedians, median(mine))
	}
	st.Windows, st.Stocks = len(ratios), len(stockMedians)
	if st.Windows == 0 {
		return st
	}
	n := float64(st.Windows)
	st.Ahead, st.Behind = float64(ahead)/n, float64(behind)/n
	st.Tied = float64(st.Windows-ahead-behind) / n
	st.MedianRatio = median(ratios)
	st.P10Ratio = quantile(ratios, 0.10)
	st.P90Ratio = quantileUpper(ratios, 0.90)
	st.MedianStockMedian = median(stockMedians)
	st.MedianMaxIdle = median(idle)
	return st
}

// quantileUpper is the upper nearest rank: at least 1-q of the values lie at
// or below it. With quantile it brackets the same share from each end.
func quantileUpper(v []float64, q float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[int(math.Ceil(q*float64(len(s)-1)))]
}

// median of a non-empty slice; the mean of the middle two when even.
func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// quantile is the lower nearest rank: at least 1-q of the values lie at or
// above it.
func quantile(v []float64, q float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[int(math.Floor(q*float64(len(s)-1)))]
}

// basisMix counts the months from each series' Start by what sized them.
type basisMix struct{ Valuation, Trend, Insufficient int }

func mixFor(all []series) basisMix {
	var m basisMix
	for _, s := range all {
		for _, mz := range s.Months[s.Start:] {
			switch {
			case mz.Zone == cadence.ZoneInsufficient:
				m.Insufficient++
			case mz.Basis == cadence.LensValuation:
				m.Valuation++
			default:
				m.Trend++
			}
		}
	}
	return m
}

// diag says what the zones asked for, from each series' Start: how many
// months were Extended or Very extended, how many asked above 1x, and how
// many buys above 1x the saved cash fully funded, over one run per symbol.
type diag struct {
	Months, Extended, AboveOne int
	BigBuys, BigBuysFunded     int
}

func diagnose(all []series, o cadence.BacktestOptions) diag {
	var d diag
	for _, s := range all {
		for _, m := range s.Months[s.Start:] {
			d.Months++
			switch m.Zone {
			case cadence.ZoneExtended, cadence.ZoneVeryExtended:
				d.Extended++
			case cadence.ZoneX2, cadence.ZoneX3, cadence.ZoneX4:
				d.AboveOne++
			}
		}
		if len(s.Months)-s.Start < 2 {
			continue
		}
		_, steps := cadence.SimulateTrace(s.Months, s.Start, len(s.Months)-1, o)
		for _, st := range steps {
			if st.Want > 1 {
				d.BigBuys++
				if st.Spend >= st.Want {
					d.BigBuysFunded++
				}
			}
		}
	}
	return d
}

// variant is one row of the G1 tables.
type variant struct {
	Name string
	Opts cadence.BacktestOptions
}

// variants is the plan's grid: lens × Extended 0, 0.5, 1 × the P/S-sibling
// rule (valuation only).
func variants() []variant {
	var out []variant
	for _, em := range []float64{0, 0.5, 1} {
		out = append(out, variant{fmt.Sprintf("trend, Extended %gx", em), cadence.BacktestOptions{Lens: cadence.LensTrend, ExtendedMultiplier: em}})
	}
	for _, sib := range []bool{false, true} {
		for _, em := range []float64{0, 0.5, 1} {
			name := fmt.Sprintf("valuation, Extended %gx", em)
			if sib {
				name += ", P/S sibling"
			}
			out = append(out, variant{name, cadence.BacktestOptions{Lens: cadence.LensValuation, ExtendedMultiplier: em, PSSiblingUndefined: sib}})
		}
	}
	return out
}

// variantResult is one variant over one universe.
type variantResult struct {
	Variant variant
	Mix     basisMix
	Diag    diag
	Stats   []windowStats // per windowLengths
}

// crossCheck compares the runner's valuation-lens months with the confirmed
// monthly zones the job stored under the current rule version.
type crossCheck struct {
	Rows, Match int
	Mismatches  []string
}

// report is everything the markdown needs.
type report struct {
	Now             time.Time
	Symbols         int
	Comparable      []variantResult // symbols with a valuation-led month
	ComparableNames int
	TrendOnly       []variantResult // funds and symbols never valuation-led
	TrendOnlyNames  []string
	Skipped         map[string]string // symbol → reason
	Notes           map[string][]string
	Quarters        map[string]map[cadence.Metric]int
	Bars            int // kept bars, all symbols
	AdjustedDiffers int // of those, adjusted close is not the close
	CrossCheck      crossCheck
	// NoZone are symbols with bars but no confirmed zone yet.
	NoZone []string
}

func writeReport(w io.Writer, r *report) error {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	p("# Cadence backtest for Gate G1\n\n")
	p("Generated from a read-only staging dump, as of %s.\n\n", r.Now.Format(time.DateOnly))
	p("## Read this first\n\n")
	if r.AdjustedDiffers == 0 {
		p("- **Price only.** In all %d bars the adjusted close equals the close, so nothing is dividend-adjusted: dividends are left out on both sides. Month-end jumps that could be unadjusted splits are listed under Data notes.\n", r.Bars)
	} else {
		p("- **Adjusted closes.** %d of %d bars have an adjusted close different from the close; the job and this run use the adjusted one. Whether that adjustment includes dividends depends on the provider.\n", r.AdjustedDiffers, r.Bars)
	}
	p("- **Survivors.** The universe is today's US large caps. Stocks that fell out of it are missing, which flatters buying dips; the ones that stayed mostly trended up, which punishes pausing at Extended. The net bias for Cadence against plain DCA can go either way.\n")
	p("- **No guards.** The fundamentals guard has no point-in-time history, and the bull-range guard is per user.\n")
	p("- **Overlapping windows.** A window starts every month, so neighboring windows share most of their months. The shares are not independent samples.\n")
	p("- **Restated ratios.** The quarterly multiples are today's cached Finnhub series; past values may have been restated since.\n")
	p("- **Model.** One unit of cash a month to both sides. Plain DCA buys it at the month-end close. Cadence sizes the buy from the zone confirmed at the previous month end and spends only cash it has; the rest waits, earning nothing. End value is shares at the last close plus idle cash. Tied means within %.1f%%.\n", tieBand*100)
	p("- **Equal cash.** A buy above 1x can only spend cash saved in paused (Extended) months. With Extended at 1x nothing is ever saved, so Cadence is plain DCA by construction and that row is always tied.\n\n")

	p("## Universe\n\n")
	p("- %d symbols in the dump; %d skipped (below).\n", r.Symbols, len(r.Skipped))
	p("- **%d comparable symbols**: at least one month led by valuation. Every variant starts each symbol's windows at its first valuation-led month, so the lenses are compared on the same months.\n", r.ComparableNames)
	p("- **%d trend-only symbols** (funds, or never valuation-led): %s. They are reported separately, trend variants only.\n", len(r.TrendOnlyNames), joinOrNone(r.TrendOnlyNames))
	if r.CrossCheck.Rows == 0 {
		p("- **Cross-check not run: the dump holds no stored zone** of rule version %d to compare with.\n\n", cadence.RuleVersion)
	} else {
		p("- **Cross-check:** %d of %d confirmed monthly zones stored by the staging job (rule version %d) match this run's valuation lens, recomputed on the job's own window (%d years back from the dump date). The backtest itself uses the full history.\n\n", r.CrossCheck.Match, r.CrossCheck.Rows, cadence.RuleVersion, jobHistoryYears)
	}

	p("## Comparable symbols\n\n")
	writeTables(&b, r.Comparable)
	p("## Trend-only symbols\n\n")
	if len(r.TrendOnlyNames) == 0 {
		p("None.\n\n")
	} else {
		writeTables(&b, r.TrendOnly)
	}

	p("## Data notes\n\n")
	if len(r.CrossCheck.Mismatches) > 0 {
		p("Stored zones this run does not reproduce:\n\n")
		for _, m := range r.CrossCheck.Mismatches {
			p("- %s\n", m)
		}
		p("\n")
	}
	if len(r.NoZone) > 0 {
		p("No confirmed zone (the job writes only insufficient rows): %s\n\n", strings.Join(r.NoZone, ", "))
	}
	if len(r.Skipped) > 0 {
		p("Skipped (the zones job skips them too):\n\n")
		for _, s := range sortedKeys(r.Skipped) {
			p("- %s: %s\n", s, r.Skipped[s])
		}
		p("\n")
	}
	if len(r.Notes) > 0 {
		p("Warnings:\n\n")
		for _, s := range sortedKeys(r.Notes) {
			p("- %s: %s\n", s, strings.Join(r.Notes[s], "; "))
		}
		p("\n")
	}
	p("Quarterly ratios per symbol:\n\n| Symbol | P/E | P/S | P/FCF | EV/EBITDA |\n|---|---:|---:|---:|---:|\n")
	for _, s := range sortedKeys(r.Quarters) {
		q := r.Quarters[s]
		p("| %s | %d | %d | %d | %d |\n", s, q[cadence.MetricPE], q[cadence.MetricPS], q[cadence.MetricPFCF], q[cadence.MetricEVEBITDA])
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeTables(b *strings.Builder, results []variantResult) {
	for li, length := range windowLengths {
		fmt.Fprintf(b, "### %d-year windows\n\n", length/12)
		if len(results) > 0 && results[0].Stats[li].Windows > 0 {
			s := results[0].Stats[li]
			fmt.Fprintf(b, "Window starts from %s; the last window ends %s.\n\n", s.FirstStart.Format(time.DateOnly), s.LastEnd.Format(time.DateOnly))
		}
		b.WriteString("| Variant | Windows | Stocks | Skipped | Ahead | Behind | Tied | Median ratio | 10th pct ratio | 90th pct ratio | Median of stock medians | Median largest idle (months) |\n")
		b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
		for i := range results {
			vr := &results[i]
			s := vr.Stats[li]
			if s.Windows == 0 {
				fmt.Fprintf(b, "| %s | 0 | 0 | %d | | | | | | | | |\n", vr.Variant.Name, s.Skipped)
				continue
			}
			fmt.Fprintf(b, "| %s | %d | %d | %d | %.0f%% | %.0f%% | %.0f%% | %.3f | %.3f | %.3f | %.3f | %.1f |\n",
				vr.Variant.Name, s.Windows, s.Stocks, s.Skipped, s.Ahead*100, s.Behind*100, s.Tied*100,
				s.MedianRatio, s.P10Ratio, s.P90Ratio, s.MedianStockMedian, s.MedianMaxIdle)
		}
		b.WriteString("\n")
	}
	b.WriteString("Zones from each symbol's first window start, and buys above 1x over one run per symbol:\n\n| Variant | Extended or Very extended | 2x to 4x | Buys above 1x | Fully funded |\n|---|---:|---:|---:|---:|\n")
	for i := range results {
		vr := &results[i]
		d := vr.Diag
		months, big := float64(max(d.Months, 1)), float64(max(d.BigBuys, 1))
		fmt.Fprintf(b, "| %s | %.0f%% | %.0f%% | %d | %.0f%% |\n", vr.Variant.Name,
			float64(d.Extended)/months*100, float64(d.AboveOne)/months*100, d.BigBuys, float64(d.BigBuysFunded)/big*100)
	}
	b.WriteString("\n")
	b.WriteString("What sized each month (from each symbol's first window start):\n\n| Variant | Valuation | Trend | Insufficient (1x) |\n|---|---:|---:|---:|\n")
	for i := range results {
		vr := &results[i]
		m := vr.Mix
		total := float64(m.Valuation + m.Trend + m.Insufficient)
		if total == 0 {
			total = 1
		}
		fmt.Fprintf(b, "| %s | %.0f%% | %.0f%% | %.0f%% |\n", vr.Variant.Name,
			float64(m.Valuation)/total*100, float64(m.Trend)/total*100, float64(m.Insufficient)/total*100)
	}
	b.WriteString("\n")
}

func joinOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
