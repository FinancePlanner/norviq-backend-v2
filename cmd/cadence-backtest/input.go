package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"norviq-api/internal/features/cadence"
	"norviq-api/internal/features/market"
	"norviq-api/internal/platform/marketdata"
)

// historyYears is the zones job's window (zonesHistoryYears).
const historyYears = 21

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
}

// barRow is [date, adjusted_close, provider].
type barRow struct {
	Date     time.Time
	Close    float64
	Provider string
}

func (b *barRow) UnmarshalJSON(raw []byte) error {
	var row []json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil || len(row) != 3 {
		return fmt.Errorf("bar %s: want [date, close, provider]", raw)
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
	return json.Unmarshal(row[2], &b.Provider)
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
}

// prepare mirrors the zones job's inputs: adjusted closes over its 21 years,
// its anchor check, its fund test, and RatiosFrom on the cached payload.
func prepare(l *dumpLine, now time.Time) symbolInput {
	in := symbolInput{Symbol: l.Symbol, Quarters: map[cadence.Metric]int{}}
	in.IsFund = l.Type != nil && cadence.IsFundType(*l.Type)
	from := now.AddDate(-historyYears, 0, 0)
	providers := map[string]bool{}
	var kept []barRow
	for _, b := range l.Bars {
		if b.Date.Before(from) || b.Date.After(now) {
			continue
		}
		kept = append(kept, b)
		providers[b.Provider] = true
		in.Bars = append(in.Bars, cadence.Bar{Date: b.Date, Close: b.Close})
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
		if market.HistoryDiverged(map[string]float64{key: a.Close}, map[string]float64{key: b.Close}) {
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
		if prev != nil && prev.Close > 0 {
			r := b.Close / prev.Close
			if r > jumpRatio || r < 1/jumpRatio {
				notes = append(notes, fmt.Sprintf("month-end jump x%.2f on %s", r, b.Date.Format(time.DateOnly)))
			}
		}
		prev = b
	}
	return notes
}
