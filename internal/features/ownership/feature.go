package ownership

import (
	"net/http"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/platform/cache"
	"norviq-api/internal/platform/yahoochart"
	"norviq-api/internal/server"
)

// Settings are the environment variables of the routes. The import has its own,
// ImportConfig.
type Settings struct {
	Enabled string `env:"OWNERSHIP_ENABLED"`
	// YahooBaseURL is for test stubs. Unset means the real endpoint.
	YahooBaseURL string `env:"YAHOO_CHART_BASE_URL"`
}

func (s Settings) enabled() bool { return config.Bool(s.Enabled, false) }

// Feature mounts the Who Owns? routes, which show what the import stored.
type Feature struct {
	// Now defaults to time.Now (tests).
	Now func() time.Time
}

// Name implements server.Feature.
func (Feature) Name() string { return "ownership" }

// Register implements server.Feature. It mounts nothing unless
// OWNERSHIP_ENABLED is on: clients hide the feature on a 404.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	s, err := config.Load[Settings]()
	if err != nil {
		return err
	}
	if !s.enabled() {
		return nil
	}
	now := f.Now
	if now == nil {
		now = time.Now
	}
	h := &handlers{db: d.DB, now: now, prices: &prices{
		chart: yahoochart.New(yahoochart.Settings{BaseURL: s.YahooBaseURL}.ResolveBaseURL(), &http.Client{}, d.Logger),
		cache: cache.New(d.Redis, "ownership", d.Logger), now: now, log: d.Logger,
	}}
	g := r.V1.Group("/ownership",
		d.Limiter.Limit(100, 60*time.Second, "ratelimit:market"),
		d.Auth.Scoped(), auth.Guard(), auth.RequireScope(auth.ScopeMarketRead),
	)
	g.GET("/overview", h.overview)
	g.GET("/stocks/:symbol", h.stock)
	g.GET("/stocks/:symbol/holders", h.holders)
	return nil
}
