// Package networth serves GET /v1/net-worth: the user's actual portfolios,
// holdings and cash, in their display currency.
package networth

import (
	"context"
	"time"

	"norviq-api/internal/auth"
	"norviq-api/internal/features/portfolio"
	"norviq-api/internal/features/statistics"
	"norviq-api/internal/platform/fx"
	"norviq-api/internal/server"
	"norviq-api/internal/store/portfoliodb"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

// SeriesFunc is portfolio.CrossSeries' shape.
type SeriesFunc func(ctx context.Context, db portfoliodb.DBTX, userID uuid.UUID, display string, rates fx.Rates, from, to time.Time) (portfolio.Series, error)

// Feature mounts /v1/net-worth.
type Feature struct {
	// Cross overrides the cross-portfolio valuation run (tests); nil is
	// statistics.SharedCross.
	Cross func(d *server.Deps) statistics.CrossValuer
	// Series overrides the history (tests); nil is portfolio.CrossSeries.
	Series SeriesFunc
}

// Name implements server.Feature.
func (Feature) Name() string { return "networth" }

// Register implements server.Feature, with /v1/dashboard's chain:
// ScopedBearerAuthenticator + guard + portfolio:read. The route is always
// mounted, so authentication runs before the FX valuation check.
func (f Feature) Register(d *server.Deps, r *server.Routes) error {
	h := &handlers{db: d.DB, cross: statistics.SharedCross(d), series: portfolio.CrossSeries}
	if f.Cross != nil {
		h.cross = f.Cross(d)
	}
	if f.Series != nil {
		h.series = f.Series
	}
	mw := []echo.MiddlewareFunc{d.Auth.Scoped(), auth.Guard(), auth.RequireScope(auth.ScopePortfolioRead)}
	r.V1.GET("/net-worth", h.netWorth, mw...)
	return nil
}
