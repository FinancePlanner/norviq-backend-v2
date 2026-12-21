package cadence

import (
	"encoding/json"
	"time"

	"norviq-api/internal/store/cadencedb"
)

const dateLayout = "2006-01-02"

// ZoneDTO is one stored reading as the API returns it. Zone is the engine's
// zone, CappedZone the zone after the guards, and Multiplier the multiplier
// of CappedZone.
type ZoneDTO struct {
	Zone         string   `json:"zone"`
	CappedZone   string   `json:"cappedZone"`
	Multiplier   float64  `json:"multiplier"`
	GuardReason  *string  `json:"guardReason"`
	GuardChecked bool     `json:"guardChecked"`
	PeriodEnd    string   `json:"periodEnd"`
	AsOf         string   `json:"asOf"`
	Close        float64  `json:"close"`
	Trend        *float64 `json:"trend"`
	Distance     *float64 `json:"distance"`
	Percentile   *float64 `json:"percentile"`
	SampleCount  int32    `json:"sampleCount"`
	TouchZone    *string  `json:"touchZone"`
	RuleVersion  int32    `json:"ruleVersion"`
	// Basis is the lens that leads: zone, percentile and sampleCount come
	// from it. The trend and valuation fields are each lens's own result,
	// before the guards; the valuation ones are null without a reading.
	Basis               string   `json:"basis"`
	TrendZone           *string  `json:"trendZone"`
	TrendPercentile     *float64 `json:"trendPercentile"`
	ValuationZone       *string  `json:"valuationZone"`
	ValuationPercentile *float64 `json:"valuationPercentile"`
	// ShortHistory is true when the zone is ranked on 15 to 59 earlier months
	// (monthly, trend basis only): it then never shows x4 or very_extended.
	ShortHistory bool `json:"shortHistory"`
	// HistoryMonths is the months of price history up to this reading's
	// period end, also on a reading with no zone. 0 on a row the zones job
	// has not rewritten since the field was added.
	HistoryMonths int32 `json:"historyMonths"`
}

// ListItemDTO is one symbol of the zone list: its monthly confirmed and
// forming readings.
type ListItemDTO struct {
	Symbol    string   `json:"symbol"`
	Status    string   `json:"status"`
	Confirmed *ZoneDTO `json:"confirmed"`
	Forming   *ZoneDTO `json:"forming"`
}

// HistoryPointDTO is one point of a timeframe's chart history.
type HistoryPointDTO struct {
	PeriodEnd string   `json:"periodEnd"`
	Close     float64  `json:"close"`
	Trend     *float64 `json:"trend"`
	Zone      string   `json:"zone"`
	TouchZone *string  `json:"touchZone"`
	Basis     string   `json:"basis"`
}

// TimeframeDTO is an unlocked timeframe of the detail response.
type TimeframeDTO struct {
	Locked    bool              `json:"locked"`
	Confirmed *ZoneDTO          `json:"confirmed"`
	Forming   *ZoneDTO          `json:"forming"`
	History   []HistoryPointDTO `json:"history"`
	// Valuation explains the newest reading; monthly only, null without one.
	Valuation *ValuationDTO `json:"valuation"`
	// PriceLevels is the price where each zone starts for the current reading
	// (forming, else confirmed), under the lens that leads it. Null when that
	// reading has no zone.
	PriceLevels *PriceLevelsDTO `json:"priceLevels"`
}

// LockedTimeframeDTO is a timeframe the user's plan does not include.
type LockedTimeframeDTO struct {
	Locked bool `json:"locked"`
}

// RulesDTO is the rule set the zones were computed with. It must keep the
// field order and types of RuleSet (converted directly).
type RulesDTO struct {
	Version      int     `json:"version"`
	X4           float64 `json:"x4"`
	X3           float64 `json:"x3"`
	X2           float64 `json:"x2"`
	Extended     float64 `json:"extended"`
	VeryExtended float64 `json:"veryExtended"`
	Lens         Lens    `json:"lens"`
}

// ValuationDTO explains a valuation reading: each multiple, and the price
// where each zone starts. The zones job stores it as JSON on the rows the API
// serves, so reading it calls no provider.
type ValuationDTO struct {
	AsOf        string         `json:"asOf"`
	Disagree    bool           `json:"disagree"`
	Multiples   []MultipleDTO  `json:"multiples"`
	PriceLevels PriceLevelsDTO `json:"priceLevels"`
}

// MultipleDTO is one multiple. Percentile is 1 when the status is
// "undefined"; value is then null.
type MultipleDTO struct {
	Metric     Metric         `json:"metric"`
	Status     MultipleStatus `json:"status"`
	Value      *float64       `json:"value"`
	Median     *float64       `json:"median"`
	Percentile *float64       `json:"percentile"`
	QuarterEnd *string        `json:"quarterEnd"`
}

// PriceLevelsDTO must keep the field order and types of PriceLevels
// (converted directly). A null level is one no price reaches.
type PriceLevelsDTO struct {
	X4           *float64 `json:"x4"`
	X3           *float64 `json:"x3"`
	X2           *float64 `json:"x2"`
	Extended     *float64 `json:"extended"`
	VeryExtended *float64 `json:"veryExtended"`
}

func valuationDTO(v Valuation, r RuleSet, price float64) ValuationDTO {
	out := ValuationDTO{
		AsOf:        v.AsOf.Format(dateLayout),
		Disagree:    v.Disagree,
		Multiples:   make([]MultipleDTO, 0, len(v.Multiples)),
		PriceLevels: PriceLevelsDTO(v.PriceLevels(r, price)),
	}
	for _, m := range v.Multiples {
		d := MultipleDTO{Metric: m.Metric, Status: m.Status, Value: m.Value, Median: m.Median, Percentile: m.Percentile}
		if m.QuarterEnd != nil {
			q := m.QuarterEnd.Format(dateLayout)
			d.QuarterEnd = &q
		}
		out.Multiples = append(out.Multiples, d)
	}
	return out
}

// DetailDTO is GET /v1/cadence/zones/:symbol.
type DetailDTO struct {
	Symbol     string         `json:"symbol"`
	Status     string         `json:"status"`
	Timeframes map[string]any `json:"timeframes"`
	Rules      RulesDTO       `json:"rules"`
}

func rulesDTO(r RuleSet) RulesDTO {
	return RulesDTO(r)
}

// zoneDTO renders a stored row. The bull range guard runs here, per user, on
// the newest readings only (the caller passes a bull high for those rows). A
// fundamentals reason stored on the row wins over the bull range reason.
func zoneDTO(row cadencedb.CadenceZone, bullHigh *float64) *ZoneDTO {
	reason := ""
	if row.GuardReason != nil {
		reason = *row.GuardReason
	}
	bull := BullRangeGuard(row.Close, bullHigh)
	capped := Capped(Zone(row.CappedZone), bull)
	var guard *string
	switch {
	case reason != "":
		guard = &reason
	case bull != "":
		guard = &bull
	}
	trendZone, trendPercentile := row.TrendZone, row.TrendPercentile
	if trendZone == nil { // written before the valuation columns existed
		trendZone, trendPercentile = &row.Zone, row.Percentile
	}
	return &ZoneDTO{
		Zone:         row.Zone,
		CappedZone:   string(capped),
		Multiplier:   capped.Multiplier(),
		GuardReason:  guard,
		GuardChecked: row.GuardChecked,
		PeriodEnd:    row.PeriodEnd.Format(dateLayout),
		AsOf:         row.AsOf.Format(dateLayout),
		Close:        row.Close,
		Trend:        row.Trend,
		Distance:     row.Distance,
		Percentile:   row.Percentile,
		SampleCount:  row.SampleCount,
		TouchZone:    row.TouchZone,
		RuleVersion:  row.RuleVersion,

		Basis:               row.Basis,
		TrendZone:           trendZone,
		TrendPercentile:     trendPercentile,
		ValuationZone:       row.ValuationZone,
		ValuationPercentile: row.ValuationPercentile,

		ShortHistory:  row.ShortHistory,
		HistoryMonths: row.HistoryMonths,
	}
}

// storedPriceLevelsOf reads the price levels of the current reading: the
// forming one, else the confirmed one. A valuation-led reading has them in its
// stored explanation, a trend-led one in price_levels. Nil when the reading
// has no zone, or was written before the levels existed.
func storedPriceLevelsOf(forming, confirmed *cadencedb.CadenceZone) (*PriceLevelsDTO, error) {
	row := forming
	if row == nil {
		row = confirmed
	}
	if row == nil {
		return nil, nil
	}
	if row.Basis == string(LensValuation) {
		if len(row.ValuationDetail) == 0 {
			return nil, nil
		}
		var v ValuationDTO
		if err := json.Unmarshal(row.ValuationDetail, &v); err != nil {
			return nil, err
		}
		return &v.PriceLevels, nil
	}
	if len(row.PriceLevels) == 0 {
		return nil, nil
	}
	var l PriceLevelsDTO
	if err := json.Unmarshal(row.PriceLevels, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// storedValuationOf reads the stored explanation of the forming reading, else of
// the confirmed one.
func storedValuationOf(forming, confirmed *cadencedb.CadenceZone) (*ValuationDTO, error) {
	for _, row := range []*cadencedb.CadenceZone{forming, confirmed} {
		if row == nil || len(row.ValuationDetail) == 0 {
			continue
		}
		var v ValuationDTO
		if err := json.Unmarshal(row.ValuationDetail, &v); err != nil {
			return nil, err
		}
		return &v, nil
	}
	return nil, nil
}

// newestPair picks, from a LatestZonesForSymbols result for one symbol, the
// newest confirmed reading and the forming one. A forming row is dropped
// unless it is newer than the confirmed row.
func newestPair(rows []cadencedb.CadenceZone) (confirmed, forming *cadencedb.CadenceZone) {
	for i := range rows {
		if rows[i].Confirmed {
			confirmed = &rows[i]
		} else {
			forming = &rows[i]
		}
	}
	if confirmed != nil && forming != nil && !forming.PeriodEnd.After(confirmed.PeriodEnd) {
		forming = nil
	}
	return confirmed, forming
}

func historyPoints(rows []cadencedb.CadenceZone) []HistoryPointDTO {
	out := make([]HistoryPointDTO, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, HistoryPointDTO{
			PeriodEnd: r.PeriodEnd.Format(dateLayout), Close: r.Close, Trend: r.Trend, Zone: r.Zone, TouchZone: r.TouchZone, Basis: r.Basis,
		})
	}
	return out
}

// historyFrom is the first period_end the detail history includes.
func historyFrom(now time.Time, years int) time.Time {
	n := now.UTC()
	return time.Date(n.Year()-years, n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}
