package networth

import (
	"strings"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/portfoliodb"

	"github.com/labstack/echo/v5"
)

type handlers struct {
	db     portfoliodb.DBTX
	cross  statistics.CrossValuer
	series SeriesFunc
}

// rangeDays is the history window per ?range=, in days back from today (its
// first day included, as the performance series cuts it); all is everything
// stored.
var rangeDays = map[string]int{"1m": 30, "3m": 90, "6m": 182, "1y": 365, "all": -1}

const defaultRange = "1y"

// parseRange is the window of ?range= (case-insensitive); absent, empty or
// blank is the default, 1y. ok is false for any other value.
func parseRange(raw *string) (days int, ok bool) {
	key := ""
	if raw != nil {
		key = strings.ToLower(strings.TrimSpace(*raw))
	}
	if key == "" {
		key = defaultRange
	}
	days, ok = rangeDays[key]
	return days, ok
}

// netWorth is GET /v1/net-worth. While FX valuation is disabled it is a 404,
// as an unrouted path, before any other work: the route has no flag-off
// meaning.
func (h *handlers) netWorth(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	if !portfolio.FxValuationEnabled() {
		return httpx.NotFound("")
	}
	days, ok := parseRange(httpx.QueryString(c, "range"))
	if !ok {
		return httpx.BadRequest("range must be one of 1m, 3m, 6m, 1y, all")
	}
	ctx := c.Request().Context()
	rates := portfolio.RatesFor(h.db)
	now := portfolios.Now()
	cv, err := h.cross.ValueAcross(ctx, h.db, s.UserID, c.Request().Header.Get("Accept-Language"), rates, now)
	if err != nil {
		return err
	}
	var from time.Time
	if days >= 0 {
		from = portfolio.AddDays(portfolio.StartOfDay(now), -days)
	}
	series, err := h.series(ctx, h.db, s.UserID, cv.BaseCurrency, rates, from, now)
	if err != nil {
		return err
	}
	return httpx.OK(c, build(cv, series))
}

// build maps the run and the series onto the response, as they are: no
// amount is re-summed or re-rounded.
func build(cv portfolio.CrossValuation, series portfolio.Series) Response {
	out := Response{
		Currency:              cv.BaseCurrency,
		Fx:                    cv.Fx,
		FxMissing:             cv.FxMissing,
		Unpriced:              cv.Unpriced,
		HistoryFxMissing:      series.FxMissing,
		DisplayCurrencySource: cv.DisplayCurrencySource,
		Latest:                Latest{Value: cv.TotalValue, AsOf: portfolios.FormatDateOnly(cv.AsOf)},
		History:               make([]Point, 0, len(series.Points)),
		Components:            make([]Component, 0, len(cv.Components)),
	}
	for _, p := range series.Points {
		out.History = append(out.History, Point{Date: portfolios.FormatDateOnly(p.Day), Value: p.Value, Converted: p.Converted, FxMissing: p.FxMissing})
	}
	for _, comp := range cv.Components {
		out.Components = append(out.Components, Component{Kind: comp.Kind, Value: comp.Value, Currency: comp.Currency})
	}
	return out
}
