// Package marketshare serves the Markets cards as images people can post:
// the market mood, the heat map, the day's top movers and a comparison of two or
// three companies. It draws what other features and packages already store or
// cache, and keeps only the companies' logos.
package marketshare

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/features/market"
	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/features/marketbrief/export"
	"norviq-api/internal/features/marketmood"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/edgar"
	"norviq-api/internal/platform/filings"
	"norviq-api/internal/platform/marketdata"
	"norviq-api/internal/server"

	"github.com/labstack/echo/v5"
)

// The cards, as the route names them.
const (
	cardMood    = "mood"
	cardHeatmap = "heatmap"
	cardMovers  = "movers"
)

// cacheSize covers every card in both languages, with the ones they replace.
const cacheSize = 12

// comparisonCacheSize is for the comparisons, which people choose: they have a
// cache of their own so that they cannot push out the cards.
const comparisonCacheSize = 24

// publicCacheSize is for the public ones, which have four images each.
const publicCacheSize = 48

// LargeCapSource prices the US large caps (marketdata.Service).
type LargeCapSource interface {
	LargeCaps(ctx context.Context) (marketdata.LargeCapSnapshot, error)
}

// Feature mounts GET /v1/market/share/:card and /v1/public/comparisons.
type Feature struct {
	// Prices defaults to the shared market data service (tests).
	Prices LargeCapSource
	// Mood reads the market mood.
	Mood marketmood.Feature
	// Companies defaults to the shared market data service, Reports to the
	// SEC's site, LogoTransport to the network and Now to the clock (tests).
	Companies     CompanySource
	Reports       ReportSource
	LogoTransport http.RoundTripper
	Now           func() time.Time
}

type settings struct {
	SECUserAgent string `env:"SEC_EDGAR_USER_AGENT"`
}

// Name implements server.Feature.
func (Feature) Name() string { return "marketshare" }

// Register implements server.Feature.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	src, err := f.sources(d)
	if err != nil {
		return err
	}
	if f.Prices == nil {
		if f.Prices, err = market.SharedService(d); err != nil {
			return err
		}
	}
	if f.Now == nil {
		f.Now = time.Now
	}
	h := &handlers{
		d: d, prices: f.Prices, mood: f.Mood, src: src, now: f.Now, logger: d.Logger,
		logos:       newLogos(f.LogoTransport, newStore(d), d.Logger),
		cache:       marketbrief.NewRenderCache(cacheSize, d.Logger),
		comparisons: marketbrief.NewRenderCache(comparisonCacheSize, d.Logger),
		public:      marketbrief.NewPublicRenderCache(publicCacheSize, d.Logger),
	}
	g := r.V1.Group("/market/share",
		d.Limiter.Limit(100, 60*time.Second, "ratelimit:market"),
		d.Auth.Scoped(), auth.Guard(),
		auth.RequireScope(auth.ScopeMarketRead),
		d.Limiter.Limit(30, 60*time.Second, "ratelimit:market-share"),
	)
	g.GET("/:card", h.show)
	g.GET("/"+cardComparison, h.comparison, d.Limiter.Limit(10, 60*time.Second, "ratelimit:market-comparison"))

	// Without an account, so the limit is per address: the visitor's when the
	// web app hands it on, else one for everybody behind the same proxy.
	public := r.V1.Group("/public/comparisons/:symbols", d.Limiter.Limit(600, 60*time.Second, "ratelimit:public-comparison"))
	public.GET("", h.publicShow)
	public.GET("/image", h.publicImage)
	return nil
}

func newStore(d *server.Deps) cache.Cache { return cache.New(d.Redis, "market share", d.Logger) }

// sources are the feature's own, or the shared services.
func (f Feature) sources(d *server.Deps) (sources, error) {
	src := sources{f.Companies, f.Reports}
	if src.companies == nil {
		svc, err := market.SharedService(d)
		if err != nil {
			return sources{}, err
		}
		src.companies = svc
	}
	if src.reports == nil {
		s, err := config.Load[settings]()
		if err != nil {
			return sources{}, err
		}
		src.reports = filings.New(filings.Settings{
			SEC: edgar.New(edgar.Settings{UserAgent: s.SECUserAgent}), Cache: newStore(d), Logger: d.Logger,
		})
	}
	return src, nil
}

type handlers struct {
	d      *server.Deps
	prices LargeCapSource
	mood   marketmood.Feature
	src    sources
	logos  *logos
	now    func() time.Time
	logger *slog.Logger

	// public has a cache of its own: visitors must not push out the images of
	// signed-in users.
	cache, comparisons, public *marketbrief.RenderCache
}

// GET /v1/market/share/:card?lang=
func (h *handlers) show(c *echo.Context) error {
	ctx := c.Request().Context()
	lang := marketbrief.ResolveLanguage(httpx.QueryString(c, "lang"))
	card := c.Param("card")
	var (
		img export.MarketImage
		day string
		err error
	)
	switch card {
	case cardMood:
		img, day, err = h.moodImage(ctx, lang)
	case cardHeatmap, cardMovers:
		img, day, err = h.pricesImage(ctx, card, lang)
	default:
		return httpx.NotFound("There is no such image.")
	}
	if err != nil {
		return err
	}
	return h.image(c, h.cache, card, card, day, lang, img)
}

// image answers with img as a PNG. It is the same for every caller. Its ETag is
// a hash of what it says, so a new price or a new session is a new image and
// nothing else is. name and day are for the file's name.
func (h *handlers) image(c *echo.Context, cache *marketbrief.RenderCache, card, name, day, lang string, img export.MarketImage) error {
	return h.imageFor(c, "private, max-age=300", cache, card, name, day, lang, img, export.RenderMarket)
}

func (h *handlers) imageFor(c *echo.Context, cacheControl string, cache *marketbrief.RenderCache, card, name, day, lang string, img export.MarketImage,
	render func(export.MarketImage) ([]byte, error),
) error {
	content, err := json.Marshal(img)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	etag := `"` + card + "-" + lang + "-" + hex.EncodeToString(sum[:12]) + "-v" + strconv.Itoa(export.MarketRendererVersion) + `"`
	hdr := c.Response().Header()
	notModified := marketbrief.ETagMatches(c.Request().Header.Get("If-None-Match"), etag)
	var png []byte
	if !notModified {
		if png, err = cache.PNG(c.Request().Context(), etag, func() ([]byte, error) { return render(img) }); err != nil {
			return err
		}
	}
	// Only a success is cacheable.
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", cacheControl)
	if notModified {
		return c.NoContent(http.StatusNotModified)
	}
	hdr.Set("Content-Disposition", `inline; filename="norviq-`+name+"-"+day+`.png"`)
	return c.Blob(http.StatusOK, "image/png", png)
}

func (h *handlers) moodImage(ctx context.Context, lang string) (export.MarketImage, string, error) {
	r, past, ok, err := h.mood.Latest(ctx, h.d.DB)
	if err != nil {
		return export.MarketImage{}, "", err
	}
	if !ok {
		return export.MarketImage{}, "", httpx.NotFound("There is no market mood reading yet.")
	}
	return buildMood(r, past, lang), r.Date, nil
}

func (h *handlers) pricesImage(ctx context.Context, card, lang string) (export.MarketImage, string, error) {
	snap, err := h.prices.LargeCaps(ctx)
	if err != nil {
		h.logger.Warn("market share prices failed", "card", card, "error", err)
		return export.MarketImage{}, "", errNoPrices()
	}
	s, ok := newestSession(snap)
	if !ok {
		h.logger.Warn("market share prices incomplete", "card", card, "rows", len(s.rows), "date", s.day, "failed_chunks", snap.FailedChunks)
		return export.MarketImage{}, "", errNoPrices()
	}
	if card == cardMovers {
		return buildMovers(s, lang), s.day, nil
	}
	return buildHeatmap(s, lang), s.day, nil
}

func errNoPrices() error {
	return httpx.Abort(http.StatusBadGateway, "Market prices are temporarily unavailable.")
}
