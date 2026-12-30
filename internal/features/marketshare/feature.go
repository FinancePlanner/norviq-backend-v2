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

// LargeCapSource prices the US large caps (marketdata.Service).
type LargeCapSource interface {
	LargeCaps(ctx context.Context) (marketdata.LargeCapSnapshot, error)
}

// Feature mounts GET /v1/market/share/:card.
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
	if f.Prices == nil || f.Companies == nil {
		svc, err := market.SharedService(d)
		if err != nil {
			return err
		}
		if f.Prices == nil {
			f.Prices = svc
		}
		if f.Companies == nil {
			f.Companies = svc
		}
	}
	store := cache.New(d.Redis, "market share", d.Logger)
	if f.Reports == nil {
		s, err := config.Load[settings]()
		if err != nil {
			return err
		}
		f.Reports = filings.New(filings.Settings{
			SEC: edgar.New(edgar.Settings{UserAgent: s.SECUserAgent}), Cache: store, Logger: d.Logger,
		})
	}
	if f.Now == nil {
		f.Now = time.Now
	}
	h := &handlers{
		d: d, prices: f.Prices, mood: f.Mood, companies: f.Companies, reports: f.Reports, now: f.Now, logger: d.Logger,
		logos:       newLogos(f.LogoTransport, store, d.Logger),
		cache:       marketbrief.NewRenderCache(cacheSize, d.Logger),
		comparisons: marketbrief.NewRenderCache(comparisonCacheSize, d.Logger),
	}
	g := r.V1.Group("/market/share",
		d.Limiter.Limit(100, 60*time.Second, "ratelimit:market"),
		d.Auth.Scoped(), auth.Guard(),
		auth.RequireScope(auth.ScopeMarketRead),
		d.Limiter.Limit(30, 60*time.Second, "ratelimit:market-share"),
	)
	g.GET("/:card", h.show)
	g.GET("/"+cardComparison, h.comparison, d.Limiter.Limit(10, 60*time.Second, "ratelimit:market-comparison"))
	return nil
}

type handlers struct {
	d         *server.Deps
	prices    LargeCapSource
	mood      marketmood.Feature
	companies CompanySource
	reports   ReportSource
	logos     *logos
	now       func() time.Time
	logger    *slog.Logger

	cache, comparisons *marketbrief.RenderCache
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
		if png, err = cache.PNG(c.Request().Context(), etag, func() ([]byte, error) { return export.RenderMarket(img) }); err != nil {
			return err
		}
	}
	// Only a success is cacheable.
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "private, max-age=300")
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
