package marketmood

import (
	"context"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/features/marketbrief"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/swiftjson"
	"norviq-api/internal/server"
	"norviq-api/internal/store/marketmooddb"

	"github.com/labstack/echo/v5"
)

// Settings are the feature's environment variables.
type Settings struct {
	// Enabled gates the routes and the job.
	Enabled string `env:"MARKET_MOOD_ENABLED"`
	// AlertsEnabled gates the pushes and the opt-in routes. The bands are recorded either way.
	AlertsEnabled string `env:"MARKET_MOOD_ALERTS_ENABLED"`
	// YahooBaseURL is for test stubs. Unset means the real endpoint.
	YahooBaseURL string `env:"YAHOO_CHART_BASE_URL"`
}

func (s Settings) enabled() bool       { return config.Bool(s.Enabled, false) }
func (s Settings) alertsEnabled() bool { return config.Bool(s.AlertsEnabled, false) }

// Feature mounts the market mood routes. They read stored readings only and
// never call a price provider.
type Feature struct {
	// Now defaults to time.Now (tests).
	Now func() time.Time
}

// Name implements server.Feature.
func (Feature) Name() string { return "marketmood" }

func (Feature) settings() (Settings, error) { return config.Load[Settings]() }

func (f Feature) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Register implements server.Feature. It mounts nothing unless
// MARKET_MOOD_ENABLED is on: clients hide the reading on a 404.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	s, err := f.settings()
	if err != nil {
		return err
	}
	if !s.enabled() {
		return nil
	}
	h := &handlers{q: marketmooddb.New(d.DB), now: f.now}
	g := r.V1.Group("/market/mood",
		d.Limiter.Limit(100, 60*time.Second, "ratelimit:market"),
		d.Auth.Scoped(), auth.Guard(),
	)
	g.GET("", h.show, auth.RequireScope(auth.ScopeMarketRead))
	if !s.alertsEnabled() {
		return nil // no opt-in to something that is not sent
	}
	g.GET("/notifications", h.preferences, auth.RequireScope(auth.ScopeNotificationsRead))
	g.PUT("/notifications", h.updatePreferences, auth.RequireScope(auth.ScopeNotificationsWrite))
	return nil
}

// Latest is the newest reading and the ones it is compared with. ok is false
// while the feature is off or has no reading yet.
func (f Feature) Latest(ctx context.Context, db marketmooddb.DBTX) (r Reading, past []Comparison, ok bool, err error) {
	s, err := f.settings()
	if err != nil || !s.enabled() {
		return Reading{}, nil, false, err
	}
	rs, err := loadReadings(ctx, marketmooddb.New(db), f.now().AddDate(0, 0, -readingsDays))
	if err != nil || len(rs) == 0 {
		return Reading{}, nil, false, err
	}
	return rs[len(rs)-1], Comparisons(rs), true, nil
}

type handlers struct {
	q   *marketmooddb.Queries
	now func() time.Time
}

const (
	statusPending = "pending"
	statusReady   = "ready"
)

// moodDTO is GET /v1/market/mood. Only Status is set while pending.
type moodDTO struct {
	Status      string          `json:"status"`
	Score       *int            `json:"score,omitempty"`
	Band        Band            `json:"band,omitempty"`
	Source      string          `json:"source,omitempty"`
	AsOf        string          `json:"asOf,omitempty"`
	Comparisons []comparisonDTO `json:"comparisons,omitempty"`
	Inputs      []Component     `json:"inputs,omitempty"`
	History     []pointDTO      `json:"history,omitempty"`
}

type comparisonDTO struct {
	Period string `json:"period"`
	Score  int    `json:"score"`
	Band   Band   `json:"band"`
	AsOf   string `json:"asOf"`
}

type pointDTO struct {
	Date  string `json:"date"`
	Score int    `json:"score"`
}

// readingsDays is how far back the route reads: a year, the slack of its
// comparison and a few missed sessions.
const readingsDays = 400

// GET /v1/market/mood
func (h *handlers) show(c *echo.Context) error {
	rs, err := loadReadings(c.Request().Context(), h.q, h.now().AddDate(0, 0, -readingsDays))
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "private, max-age=300")
	return httpx.OK(c, moodOf(rs))
}

func moodOf(rs []Reading) moodDTO {
	if len(rs) == 0 {
		return moodDTO{Status: statusPending}
	}
	newest := rs[len(rs)-1]
	out := moodDTO{
		Status: statusReady, Score: &newest.Score, Band: newest.Band, Source: SourceNorviq,
		AsOf: newest.Date, Inputs: newest.Components,
	}
	for _, p := range Comparisons(rs) {
		out.Comparisons = append(out.Comparisons, comparisonDTO{Period: p.Period, Score: p.Score, Band: p.Band, AsOf: p.Date})
	}
	from := ""
	if day, err := sessionDay(newest.Date); err == nil {
		from = day.AddDate(-1, 0, 0).Format(time.DateOnly)
	}
	for _, r := range rs {
		if r.Date >= from {
			out.History = append(out.History, pointDTO{Date: r.Date, Score: r.Score})
		}
	}
	return out
}

// GET /v1/market/mood/notifications
func (h *handlers) preferences(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	p, err := getPreferences(c.Request().Context(), h.q, s.UserID)
	if err != nil {
		return err
	}
	return httpx.OK(c, p)
}

// PUT /v1/market/mood/notifications
func (h *handlers) updatePreferences(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var p preferences
	if err := swiftjson.DecodeRequest(c, &p); err != nil {
		return err
	}
	p.Language = marketbrief.ResolveLanguage(&p.Language)
	if err := h.q.UpsertMoodPreference(c.Request().Context(), marketmooddb.UpsertMoodPreferenceParams{
		UserID: s.UserID, Enabled: p.Enabled, Language: p.Language,
	}); err != nil {
		return err
	}
	return httpx.OK(c, p)
}
