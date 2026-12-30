package cadence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/platform/portfolios"
	"norviq-api/internal/store/cadencedb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
	"golang.org/x/sync/errgroup"
)

const (
	// maxShareSymbols is how many stocks one set, or one overview, holds.
	maxShareSymbols = 10
	// shareChartYears is the history drawn on a stock's image.
	shareChartYears = 5
	// shareCacheSize is how many rendered images are kept, about 0.2 MB each.
	shareCacheSize = 48
	// profileTimeout bounds the wait for a company's name and currency. They
	// come from the database unless it has never seen the stock.
	profileTimeout = 4 * time.Second

	shareURL = "https://norviq.org"
)

// ProfileSource names a company and its listing currency.
// *marketdata.Service satisfies it.
type ProfileSource interface {
	Profile(ctx context.Context, symbol string) (marketdata.CompanyProfileResponse, error)
}

// The kinds of a post's lines. A private kind is about the user's own money:
// clients leave it out until the user asks for it.
const (
	lineTitle        = "title"
	lineZone         = "zone"
	linePrice        = "price"
	lineAmount       = "amount"
	lineShare        = "share"
	lineAveragePrice = "averagePrice"
	lineWhy          = "why"
	lineFooter       = "footer"
)

// ShareLineDTO is one line of a post's text, in the order they are printed.
type ShareLineDTO struct {
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Private bool   `json:"private"`
}

// ShareItemDTO is one post: a stock and its text.
type ShareItemDTO struct {
	Symbol string         `json:"symbol"`
	Name   *string        `json:"name"`
	Zone   string         `json:"zone"`
	AsOf   string         `json:"asOf"`
	Lines  []ShareLineDTO `json:"lines"`
}

// ShareSkippedDTO is a stock without a post: "pending" (not read yet) or
// "unranked" (not enough history).
type ShareSkippedDTO struct {
	Symbol string `json:"symbol"`
	Reason string `json:"reason"`
}

// ShareSetDTO is GET /v1/cadence/share.
type ShareSetDTO struct {
	Items   []ShareItemDTO    `json:"items"`
	Skipped []ShareSkippedDTO `json:"skipped"`
}

// shareReading is a stock's monthly reading: the forming one, else the
// confirmed one, as the zones list shows it to this user.
type shareReading struct {
	symbol             string
	zone               *ZoneDTO
	confirmed, forming *cadencedb.CadenceZone
	bullHigh           *float64
	name, currency     string
}

// share serves the texts of a set of posts.
func (h *handlers) share(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	symbols, err := shareSymbols(c)
	if err != nil {
		return err
	}
	readings, skipped, err := h.shareReadings(c, s.UserID, symbols)
	if err != nil {
		return err
	}
	w := wordsFor(marketbrief.ResolveLanguage(httpx.QueryString(c, "lang")))
	positions := map[string][]ShareLineDTO{}
	// A token without the scope gets the set without the user's own figures.
	if auth.CheckScope(c, auth.ScopePortfolioRead) == nil && len(readings) > 0 {
		positions = h.positionLines(c, s.UserID, w)
	}
	out := ShareSetDTO{Items: make([]ShareItemDTO, 0, len(readings)), Skipped: skipped}
	for i := range readings {
		r := &readings[i]
		item := ShareItemDTO{Symbol: r.symbol, Zone: r.zone.CappedZone, AsOf: r.zone.AsOf, Lines: w.post(r, positions[portfolio.NormalizeSymbol(r.symbol)])}
		if r.name != "" {
			item.Name = &r.name
		}
		out.Items = append(out.Items, item)
	}
	c.Response().Header().Set("Cache-Control", "private, no-store")
	return httpx.OK(c, out)
}

// post is the text of one stock's post, private lines included and marked.
func (w shareWords) post(r *shareReading, position []ShareLineDTO) []ShareLineDTO {
	title := "$" + r.symbol
	if r.name != "" {
		title = r.name + " " + title
	}
	lines := []ShareLineDTO{
		{Kind: lineTitle, Text: title},
		{Kind: lineZone, Text: w.pick("Cadence zone: ", "Zona Cadence: ") + w.zone(r.zone.CappedZone) + w.pick(" (monthly)", " (mensal)")},
		{Kind: linePrice, Text: w.pick("Price: ", "Preço: ") + w.price(r.zone.Close, r.currency) + ", " + w.day(r.zone.AsOf)},
	}
	lines = append(lines, position...)
	if why := w.why(r.zone); why != "" {
		lines = append(lines, ShareLineDTO{Kind: lineWhy, Text: why})
	}
	return append(lines, ShareLineDTO{Kind: lineFooter, Text: w.pick("Not financial advice. norviq.org", "Não é aconselhamento financeiro. norviq.org")})
}

// shareStock serves one stock's image.
func (h *handlers) shareStock(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	symbol, err := pathSymbol(c)
	if err != nil {
		return err
	}
	shape, err := shareShape(c)
	if err != nil {
		return err
	}
	readings, _, err := h.shareReadings(c, s.UserID, []string{symbol})
	if err != nil {
		return err
	}
	if len(readings) == 0 {
		return errNothingToShare()
	}
	r := &readings[0]
	hist, err := h.q.ZonesForSymbol(c.Request().Context(), cadencedb.ZonesForSymbolParams{
		Symbol: symbol, Timeframe: string(TimeframeMonth), FromDate: historyFrom(h.now(), shareChartYears),
	})
	if err != nil {
		return err
	}
	levels, err := storedPriceLevelsOf(r.forming, r.confirmed)
	if err != nil {
		return err
	}
	w := wordsFor(marketbrief.ResolveLanguage(httpx.QueryString(c, "lang")))
	img := w.image(shape)
	img.Stock = w.stockBody(r, hist, levels)
	return h.sendImage(c, img, strings.ToLower(symbol))
}

// shareOverview serves one image that lists the set.
func (h *handlers) shareOverview(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	symbols, err := shareSymbols(c)
	if err != nil {
		return err
	}
	shape, err := shareShape(c)
	if err != nil {
		return err
	}
	readings, _, err := h.shareReadings(c, s.UserID, symbols)
	if err != nil {
		return err
	}
	if len(readings) == 0 {
		return errNothingToShare()
	}
	w := wordsFor(marketbrief.ResolveLanguage(httpx.QueryString(c, "lang")))
	img := w.image(shape)
	img.Overview = w.overviewBody(readings)
	return h.sendImage(c, img, "overview")
}

func errNothingToShare() error {
	return httpx.NotFound("There is no Cadence reading to share yet.")
}

// sendImage renders img, or answers 304. The key is a hash of everything the
// image says: readings differ per user (the bull range guard), so two users
// share a render only when it is the same picture.
func (h *handlers) sendImage(c *echo.Context, img export.CadenceImage, name string) error {
	content, err := json.Marshal(img)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	etag := `"cadence-` + hex.EncodeToString(sum[:12]) + "-v" + strconv.Itoa(export.CadenceRendererVersion) + `"`
	hdr := c.Response().Header()
	notModified := marketbrief.ETagMatches(c.Request().Header.Get("If-None-Match"), etag)
	var png []byte
	if !notModified {
		if png, err = h.images.PNG(c.Request().Context(), etag, func() ([]byte, error) { return export.RenderCadence(img) }); err != nil {
			return err
		}
	}
	// Only a success is cacheable.
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "private, max-age=60")
	if notModified {
		return c.NoContent(http.StatusNotModified)
	}
	hdr.Set("Content-Disposition", `inline; filename="norviq-cadence-`+fileSafe(name)+`.png"`)
	return c.Blob(http.StatusOK, "image/png", png)
}

// fileSafe keeps what every file system and header takes.
func fileSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, s)
}

func shareShape(c *echo.Context) (export.CadenceShape, error) {
	raw := httpx.QueryString(c, "shape")
	if raw == nil {
		return export.CadenceWide, nil
	}
	switch s := export.CadenceShape(*raw); s {
	case export.CadenceWide, export.CadencePortrait:
		return s, nil
	}
	return "", httpx.BadRequest("`shape` must be wide or portrait.")
}

// shareSymbols reads `symbols`: 1 to 10, comma separated, in the order the
// user picked them, without duplicates.
func shareSymbols(c *echo.Context) ([]string, error) {
	raw := httpx.QueryString(c, "symbols")
	var out []string
	if raw != nil {
		for part := range strings.SplitSeq(*raw, ",") {
			s := strings.ToUpper(strings.TrimSpace(part))
			if s == "" || slices.Contains(out, s) {
				continue
			}
			if len(s) > maxSymbolLength {
				return nil, httpx.BadRequest("Symbol is too long.")
			}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, httpx.BadRequest("`symbols` is required.")
	}
	if len(out) > maxShareSymbols {
		return nil, httpx.BadRequest("At most 10 symbols can be shared at once.")
	}
	return out, nil
}

// shareReadings loads the readings of symbols in order, with the companies'
// names and currencies. Stocks with nothing to share are skipped.
func (h *handlers) shareReadings(c *echo.Context, userID uuid.UUID, symbols []string) ([]shareReading, []ShareSkippedDTO, error) {
	ctx := c.Request().Context()
	rows, err := h.q.LatestZonesForSymbols(ctx, cadencedb.LatestZonesForSymbolsParams{Timeframe: string(TimeframeMonth), Symbols: symbols})
	if err != nil {
		return nil, nil, err
	}
	bySymbol := map[string][]cadencedb.CadenceZone{}
	for i := range rows {
		bySymbol[rows[i].Symbol] = append(bySymbol[rows[i].Symbol], rows[i])
	}
	highs, err := h.bullHighs(c, userID, symbols)
	if err != nil {
		return nil, nil, err
	}
	var out []shareReading
	skipped := []ShareSkippedDTO{}
	for _, sym := range symbols {
		r := shareReading{symbol: sym, bullHigh: highs[sym]}
		r.confirmed, r.forming = newestPair(bySymbol[sym])
		row := r.forming
		if row == nil {
			row = r.confirmed
		}
		if row == nil {
			skipped = append(skipped, ShareSkippedDTO{Symbol: sym, Reason: "pending"})
			continue
		}
		r.zone = zoneDTO(*row, r.bullHigh)
		if wordsFor(marketbrief.LanguageEn).zone(r.zone.CappedZone) == "" {
			skipped = append(skipped, ShareSkippedDTO{Symbol: sym, Reason: "unranked"})
			continue
		}
		out = append(out, r)
	}
	h.nameCompanies(ctx, out)
	return out, skipped, nil
}

// nameCompanies fills in names and currencies. Without them a post still
// works: the ticker, and prices as plain numbers.
func (h *handlers) nameCompanies(ctx context.Context, readings []shareReading) {
	ctx, cancel := context.WithTimeout(ctx, profileTimeout)
	defer cancel()
	var g errgroup.Group
	g.SetLimit(5)
	for i := range readings {
		r := &readings[i]
		g.Go(func() error {
			p, err := h.profiles.Profile(ctx, r.symbol)
			if err != nil {
				h.d.Logger.WarnContext(ctx, "cadence.share profile unavailable", "symbol", r.symbol, "error", err)
				return nil
			}
			if p.Name != nil {
				r.name = strings.TrimSpace(*p.Name)
			}
			if p.Currency != nil {
				r.currency = strings.TrimSpace(*p.Currency)
			}
			return nil
		})
	}
	_ = g.Wait() // the goroutines only return nil
}

// positionLines is what the user holds, per symbol: total cost, share of the
// portfolio and average price, valued as the portfolio summary values them. A
// figure that cannot be worked out honestly is left out, and a failure leaves
// all of them out: they are extras, the post works without.
func (h *handlers) positionLines(c *echo.Context, userID uuid.UUID, w shareWords) map[string][]ShareLineDTO {
	ctx := c.Request().Context()
	v, converting, err := h.valuePortfolio(ctx, userID, c.Request().Header.Get("Accept-Language"))
	if err != nil {
		h.d.Logger.WarnContext(ctx, "cadence.share positions unavailable", "error", err)
		return nil
	}
	return w.positions(v, converting)
}

func (h *handlers) valuePortfolio(ctx context.Context, userID uuid.UUID, acceptLanguage string) (portfolio.Valuation, bool, error) {
	rates := portfolio.RatesFor(h.d.DB)
	if portfolio.FxValuationEnabled() {
		cv, err := h.valuation.ValueAcross(ctx, h.d.DB, userID, acceptLanguage, rates, portfolios.Now())
		return cv.Valuation, true, err
	}
	filter, err := portfolio.FilterResolver{}.Resolve(ctx, h.d.DB, nil, userID, true)
	if err != nil {
		return portfolio.Valuation{}, false, err
	}
	v, err := filter.LoadValuation(ctx, h.d.DB, h.valuation, rates)
	return v, fx.Converting(rates), err
}

func (w shareWords) positions(v portfolio.Valuation, converting bool) map[string][]ShareLineDTO {
	// The total is whole only when every holding is in it at a real price and
	// in one currency.
	whole := v.TotalValue > 0 && len(v.FxMissing) == 0 && len(v.Unpriced) == 0
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		if hd.MarketValueInBase == nil || (!converting && (!hd.HasLiveQuote || hd.Currency != v.Holdings[0].Currency)) {
			whole = false
		}
	}
	// Unconverted cash is in the base currency, the holdings may not be.
	if !converting && v.CashBalance > 0 && len(v.Holdings) > 0 && v.Holdings[0].Currency != v.BaseCurrency {
		whole = false
	}
	out := make(map[string][]ShareLineDTO, len(v.Holdings))
	for i := range v.Holdings {
		hd := &v.Holdings[i]
		// The same ticker held in two currencies has no one cost or price.
		if _, twice := out[hd.Symbol]; twice {
			out[hd.Symbol] = nil
			continue
		}
		var lines []ShareLineDTO
		add := func(kind, text string) { lines = append(lines, ShareLineDTO{Kind: kind, Text: text, Private: true}) }
		// Without a quote or a conversion the currency is only assumed.
		costKnown := (converting || hd.HasLiveQuote) && isoCurrency.MatchString(hd.Currency) && hd.CostBasis > 0 && hd.Shares > 0
		if costKnown {
			add(lineAmount, w.pick("Amount invested: ", "Valor investido: ")+w.price(hd.CostBasis, hd.Currency))
		}
		if whole && *hd.MarketValueInBase > 0 {
			add(lineShare, w.pick("Portfolio share: ", "Peso na carteira: ")+w.percent(*hd.MarketValueInBase/v.TotalValue))
		}
		if costKnown {
			add(lineAveragePrice, w.pick("Average price: ", "Preço médio: ")+w.price(hd.AverageBuyPrice, hd.Currency))
		}
		out[hd.Symbol] = lines
	}
	return out
}

// MARK: - images

func (w shareWords) image(shape export.CadenceShape) export.CadenceImage {
	return export.CadenceImage{
		Shape: shape, Lang: w.lang, Edition: "Cadence", URL: shareURL,
		Note: w.pick("Cadence ranks price against the stock's own history. Not financial advice.",
			"O Cadence compara o preço com o histórico da própria ação. Não é aconselhamento financeiro."),
	}
}

func (w shareWords) monthly() string { return w.pick("Monthly", "Mensal") }

func (w shareWords) stockBody(r *shareReading, hist []cadencedb.CadenceZone, levels *PriceLevelsDTO) *export.CadenceStockBody {
	date := w.monthly() + " · " + w.day(r.zone.AsOf)
	if r.zone.ShortHistory {
		date += " · " + w.pick("Short history", "Histórico curto")
	}
	b := &export.CadenceStockBody{
		Symbol: r.symbol, Name: r.name, Date: date,
		ZoneTitle: w.pick("Cadence zone", "Zona Cadence"), Zone: r.zone.CappedZone,
		PriceTitle: w.pick("Last close", "Último fecho"), Price: w.price(r.zone.Close, r.currency),
		Why: w.why(r.zone), Ladder: w.ladder(),
		Empty: w.pick("Not enough price history to draw yet.", "Ainda não há histórico de preços suficiente para desenhar."),
	}
	if levels != nil {
		for _, l := range []struct {
			zone  Zone
			price *float64
		}{{ZoneX4, levels.X4}, {ZoneX3, levels.X3}, {ZoneX2, levels.X2}, {ZoneExtended, levels.Extended}, {ZoneVeryExtended, levels.VeryExtended}} {
			if l.price != nil && *l.price > 0 {
				b.Starts = append(b.Starts, export.CadenceStart{Zone: string(l.zone), Value: *l.price, Price: w.price(*l.price, r.currency)})
			}
		}
	}
	b.Points = w.points(r, hist)
	return b
}

// points is the chart. History carries the zone before the guards; the
// periods of the current readings show the zone after them, as the badge does.
func (w shareWords) points(r *shareReading, hist []cadencedb.CadenceZone) []export.CadencePoint {
	capped := map[time.Time]string{}
	for _, row := range []*cadencedb.CadenceZone{r.confirmed, r.forming} {
		if row != nil {
			capped[row.PeriodEnd] = zoneDTO(*row, r.bullHigh).CappedZone
		}
	}
	if len(hist) == 0 {
		return nil
	}
	span := hist[len(hist)-1].PeriodEnd.Sub(hist[0].PeriodEnd)
	const day = 24 * time.Hour
	out := make([]export.CadencePoint, 0, len(hist))
	for i := range hist {
		t := hist[i].PeriodEnd
		p := export.CadencePoint{Day: int(t.Unix() / 86_400), Close: hist[i].Close, Zone: hist[i].Zone}
		if z, ok := capped[t]; ok {
			p.Zone = z
		}
		// Years for a long history; under two years they would repeat, and
		// under four months so would months.
		switch {
		case span > 730*day:
			p.Label = strconv.Itoa(t.Year())
		case span > 120*day:
			p.Label = w.month(t) + " " + t.Format("06")
		default:
			p.Label = strconv.Itoa(t.Day()) + " " + w.month(t)
		}
		out = append(out, p)
	}
	return out
}

func (w shareWords) overviewBody(readings []shareReading) *export.CadenceOverviewBody {
	b := &export.CadenceOverviewBody{Title: w.pick("Where these stocks sit now", "Onde estão estas ações"), Date: w.monthly(), Ladder: w.ladder()}
	sameDay := !slices.ContainsFunc(readings, func(r shareReading) bool { return r.zone.AsOf != readings[0].zone.AsOf })
	if sameDay {
		b.Date += " · " + w.day(readings[0].zone.AsOf)
	}
	for i := range readings {
		r := &readings[i]
		row := export.CadenceRow{Symbol: r.symbol, Name: r.name, Zone: r.zone.CappedZone, ZoneLabel: w.zone(r.zone.CappedZone), Price: w.price(r.zone.Close, r.currency)}
		if !sameDay {
			row.Date = w.day(r.zone.AsOf)
		}
		b.Rows = append(b.Rows, row)
	}
	return b
}
