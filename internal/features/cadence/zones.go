package cadence

import (
	"context"

	"norviq-api/internal/config"
	"norviq-api/internal/store/cadencedb"

	"github.com/google/uuid"
)

// Enabled reports whether CADENCE_ENABLED is true.
func Enabled() (bool, error) {
	s, err := config.Load[ZonesJobSettings]()
	if err != nil {
		return false, err
	}
	return config.Bool(s.Enabled, false), nil
}

// CurrentZones maps symbol to the monthly zone the Cadence page shows this
// user: the forming reading, else the confirmed one, after the guards.
// Symbols without a reading are left out. Symbols must be upper case.
func CurrentZones(ctx context.Context, q *cadencedb.Queries, userID uuid.UUID, symbols []string) (map[string]string, error) {
	items, err := userMonthlyZones(ctx, q, userID, symbols)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(items))
	for _, item := range items {
		switch {
		case item.Forming != nil:
			out[item.Symbol] = item.Forming.CappedZone
		case item.Confirmed != nil:
			out[item.Symbol] = item.Confirmed.CappedZone
		}
	}
	return out, nil
}

// userMonthlyZones returns one item per symbol, in the given order: its monthly
// readings with this user's guards applied. No symbols means no queries.
func userMonthlyZones(ctx context.Context, q *cadencedb.Queries, userID uuid.UUID, symbols []string) ([]ListItemDTO, error) {
	items := make([]ListItemDTO, 0, len(symbols))
	if len(symbols) == 0 {
		return items, nil
	}
	rows, err := q.LatestZonesForSymbols(ctx, cadencedb.LatestZonesForSymbolsParams{Timeframe: string(TimeframeMonth), Symbols: symbols})
	if err != nil {
		return nil, err
	}
	bySymbol := map[string][]cadencedb.CadenceZone{}
	for i := range rows {
		bySymbol[rows[i].Symbol] = append(bySymbol[rows[i].Symbol], rows[i])
	}
	highs, err := bullHighs(ctx, q, userID, symbols)
	if err != nil {
		return nil, err
	}
	for _, sym := range symbols {
		item := ListItemDTO{Symbol: sym, Status: "pending"}
		if confirmed, forming := newestPair(bySymbol[sym]); confirmed != nil || forming != nil {
			item.Status = "ready"
			if confirmed != nil {
				item.Confirmed = zoneDTO(*confirmed, highs[sym])
			}
			if forming != nil {
				item.Forming = zoneDTO(*forming, highs[sym])
			}
		}
		items = append(items, item)
	}
	return items, nil
}

// bullHighs maps symbol to the user's bull range high, for symbols with a
// valuation.
func bullHighs(ctx context.Context, q *cadencedb.Queries, userID uuid.UUID, symbols []string) (map[string]*float64, error) {
	rows, err := q.UserBullHighs(ctx, cadencedb.UserBullHighsParams{UserID: userID, Symbols: symbols})
	if err != nil {
		return nil, err
	}
	out := make(map[string]*float64, len(rows))
	for _, r := range rows {
		v := r.BullHigh
		out[r.Symbol] = &v
	}
	return out, nil
}
