package ownership

import (
	"context"
	"log/slog"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/datameta"
	"norviq-api/internal/platform/yahoochart"
)

const (
	priceTimeout = 5 * time.Second
	// In seconds. A failure is kept too, so that Yahoo is not asked by every
	// request while it is down.
	priceTTL   = 60 * 60
	noPriceTTL = 5 * 60
	// The last close before a period end is at most a long weekend older.
	priceLeadDays = 10
	// A stock whose newest close is older than this no longer trades.
	priceStaleDays = 7
)

// prices tells how a stock's price moved since a quarter ended. Both closes
// come from one split-adjusted series, so a later split cannot come between
// them, as it could with the price in the filings.
type prices struct {
	chart *yahoochart.Client
	cache *cache.Redis
	now   func() time.Time
	log   *slog.Logger
}

// cachedPrice is what Redis holds. Change the version in the key with it.
type cachedPrice struct {
	Found       bool      `json:"found"`
	AtPeriodEnd float64   `json:"atPeriodEnd"`
	Latest      float64   `json:"latest"`
	AsOf        string    `json:"asOf"`
	FetchedAt   time.Time `json:"fetchedAt"`
}

// since is nil when there is no price in dollars at both ends.
func (p *prices) since(ctx context.Context, symbol string, periodEnd time.Time) *priceDTO {
	key := "ownership:price:v1:" + symbol + ":" + periodEnd.Format(time.DateOnly)
	var price cachedPrice
	if !p.cache.Get(ctx, key, &price) {
		price = p.fetch(ctx, symbol, periodEnd)
		if ctx.Err() != nil {
			return nil // the caller left; that says nothing about Yahoo
		}
		ttl := priceTTL
		if !price.Found {
			ttl = noPriceTTL
		}
		p.cache.Set(ctx, key, price, ttl)
	}
	if !price.Found {
		return nil
	}
	change := (price.Latest/price.AtPeriodEnd - 1) * 100
	rounded := percent(&change)
	if rounded == nil {
		return nil
	}
	return &priceDTO{
		AtPeriodEnd: price.AtPeriodEnd, Latest: price.Latest, ChangePercent: *rounded,
		Meta: datameta.Meta{
			Source: "Yahoo Finance", AsOf: price.AsOf, UpdatedAt: apijson.NewTime(price.FetchedAt), Cadence: datameta.Daily,
			Stale: price.AsOf < p.now().UTC().AddDate(0, 0, -priceStaleDays).Format(time.DateOnly),
		},
	}
}

func (p *prices) fetch(ctx context.Context, symbol string, periodEnd time.Time) cachedPrice {
	ctx, cancel := context.WithTimeout(ctx, priceTimeout)
	defer cancel()
	now := p.now()
	series, err := p.chart.DailyHistory(ctx, symbol, periodEnd.AddDate(0, 0, -priceLeadDays), now)
	if err != nil {
		p.log.WarnContext(ctx, "ownership: no price", "symbol", symbol, "error", err)
		return cachedPrice{}
	}
	if series == nil || series.Currency == nil || *series.Currency != "USD" {
		return cachedPrice{}
	}
	out := cachedPrice{FetchedAt: now}
	end := periodEnd.Format(time.DateOnly)
	for _, b := range series.Bars { // oldest first
		if b.Date <= end {
			out.AtPeriodEnd, out.Found = b.Close, true
		}
		out.Latest, out.AsOf = b.Close, b.Date
	}
	return out
}
