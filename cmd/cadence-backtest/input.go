package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/marketdata"
)

// jumpRatio flags a month-end close that moved by more than this factor from
// the previous one: an unadjusted split looks like this.
const jumpRatio = 2.0

// dumpLine is one line of dump.jsonl, as dump.sql writes it.
type dumpLine struct {
	Symbol     string          `json:"symbol"`
	Type       *string         `json:"type"`
	Financials json.RawMessage `json:"financials"`
	Bars       []barRow        `json:"bars"`
	Anchors    []anchorRow     `json:"anchors"`
	Stored     []storedRow     `json:"stored"`
}

// barRow is [date, close, adjusted_close, provider].
type barRow struct {
	Date            time.Time
	Close, Adjusted float64
	Provider        string
}

func (b *barRow) UnmarshalJSON(raw []byte) error {
	var row []json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil || len(row) != 4 {
		return fmt.Errorf("bar %s: want [date, close, adjusted_close, provider]", raw)
	}
	var date string
	if err := json.Unmarshal(row[0], &date); err != nil {
		return err
	}
	d, err := parseDay(date)
	if err != nil {
		return err
	}
	b.Date = d
	if err := json.Unmarshal(row[1], &b.Close); err != nil {
		return err
	}
	if err := json.Unmarshal(row[2], &b.Adjusted); err != nil {
		return err
	}
	return json.Unmarshal(row[3], &b.Provider)
}

// storedRow is a confirmed monthly zone the job stored:
// [period_end, zone, basis, rule_version].
type storedRow struct {
	PeriodEnd   time.Time
	Zone        cadence.Zone
	Basis       cadence.Lens
	RuleVersion int
}

func (z *storedRow) UnmarshalJSON(raw []byte) error {
	var row []json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil || len(row) != 4 {
		return fmt.Errorf("stored zone %s: want [period_end, zone, basis, rule_version]", raw)
	}
	var date string
	if err := json.Unmarshal(row[0], &date); err != nil {
		return err
	}
	d, err := parseDay(date)
	if err != nil {
		return err
	}
	z.PeriodEnd = d
	if err := json.Unmarshal(row[1], &z.Zone); err != nil {
		return err
	}
	if err := json.Unmarshal(row[2], &z.Basis); err != nil {
		return err
	}
	return json.Unmarshal(row[3], &z.RuleVersion)
}

// anchorRow is [anchor_date, anchor_close].
type anchorRow struct {
	Date  time.Time
	Close float64
}

func (a *anchorRow) UnmarshalJSON(raw []byte) error {
	var row []json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil || len(row) != 2 {
		return fmt.Errorf("anchor %s: want [date, close]", raw)
	}
	var date string
	if err := json.Unmarshal(row[0], &date); err != nil {
		return err
	}
	d, err := parseDay(date)
	if err != nil {
		return err
	}
	a.Date = d
	return json.Unmarshal(row[1], &a.Close)
}

func parseDay(s string) (time.Time, error) {
	if len(s) > 10 {
		s = s[:10]
	}
	return time.Parse(time.DateOnly, s)
}

// symbolInput is what the zones job would see for one symbol.
type symbolInput struct {
	Symbol   string
	IsFund   bool
	Bars     []cadence.Bar
	Ratios   map[cadence.Metric][]cadence.Ratio
	Quarters map[cadence.Metric]int
	// Skip is why the job would not compute zones, or "".
	Skip string
	// Notes are data warnings that do not stop the run.
	Notes []string
	// AdjustedDiffers counts kept bars whose adjusted close is not the close.
	AdjustedDiffers int
}

// prepare mirrors the zones job's inputs: adjusted closes, its anchor check,
// its fund test, and RatiosFrom on the cached payload. It keeps every bar up
// to now rather than the job's 21 years back from today: at a past month the
// job would have cut 21 years back from that month, and the engine's ranking
// windows (15 and 10 years) already keep each month to its own past.
func prepare(l *dumpLine, now time.Time) symbolInput {
	in := symbolInput{Symbol: l.Symbol, Quarters: map[cadence.Metric]int{}}
	in.IsFund = l.Type != nil && cadence.IsFundType(*l.Type)
	providers := map[string]bool{}
	var kept []barRow
	for _, b := range l.Bars {
		if b.Date.After(now) {
			continue
		}
		kept = append(kept, b)
		providers[b.Provider] = true
		in.Bars = append(in.Bars, cadence.Bar{Date: b.Date, Close: b.Adjusted})
		if math.Abs(b.Adjusted-b.Close) > 1e-9*math.Max(1, math.Abs(b.Close)) {
			in.AdjustedDiffers++
		}
	}
	if len(in.Bars) == 0 {
		in.Skip = "no bars"
		return in
	}
	if reason := anchorMismatch(kept, l.Anchors); reason != "" {
		in.Skip = reason
		return in
	}
	if len(providers) > 1 {
		names := make([]string, 0, len(providers))
		for p := range providers {
			names = append(names, p)
		}
		sort.Strings(names)
		in.Notes = append(in.Notes, "providers: "+strings.Join(names, ", "))
	}
	in.Notes = append(in.Notes, monthEndJumps(kept)...)

	if raw := bytes.TrimSpace(l.Financials); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var basic marketdata.BasicFinancialsResponse
		if err := json.Unmarshal(raw, &basic); err != nil {
			in.Notes = append(in.Notes, "financials unreadable: "+err.Error())
		} else {
			in.Ratios = cadence.RatiosFrom(basic)
		}
		total := 0
		for m, rs := range in.Ratios {
			in.Quarters[m] = len(rs)
			total += len(rs)
		}
		if total == 0 {
			in.Notes = append(in.Notes, "financials present but no quarterly ratio parsed")
		}
	}
	return in
}

// anchorMismatch is the job's historyInconsistent over the dumped rows.
func anchorMismatch(bars []barRow, anchors []anchorRow) string {
	if len(anchors) == 0 {
		return "no anchor"
	}
	a := anchors[0]
	for _, b := range bars {
		if !b.Date.Equal(a.Date) {
			continue
		}
		key := a.Date.Format(time.DateOnly)
		if market.HistoryDiverged(map[string]float64{key: a.Close}, map[string]float64{key: b.Adjusted}) {
			return "anchor close differs from stored close"
		}
		return ""
	}
	return "no stored bar on anchor date"
}

// monthEndJumps lists month-end closes that moved by more than jumpRatio.
func monthEndJumps(bars []barRow) []string {
	var notes []string
	var prev *barRow
	for i := range bars {
		b := &bars[i]
		last := i == len(bars)-1 || bars[i+1].Date.Month() != b.Date.Month() || bars[i+1].Date.Year() != b.Date.Year()
		if !last {
			continue
		}
		if prev != nil && prev.Adjusted > 0 {
			r := b.Adjusted / prev.Adjusted
			if r > jumpRatio || r < 1/jumpRatio {
				notes = append(notes, fmt.Sprintf("month-end jump x%.2f on %s", r, b.Date.Format(time.DateOnly)))
			}
		}
		prev = b
	}
	return notes
}
