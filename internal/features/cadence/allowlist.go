package cadence

import (
	"strings"

	"norviq-api/internal/auth"
	"norviq-api/internal/config"
	"norviq-api/internal/httpx"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"
)

// allowlist is CADENCE_USER_ALLOWLIST: who sees Cadence while it is not
// released.
type allowlist struct {
	everyone bool
	ids      map[uuid.UUID]bool
}

// release reports whether Cadence is on and, if it is, who sees it. invalid
// counts the allowlist entries that are not IDs.
func (s ZonesJobSettings) release() (enabled bool, allowed allowlist, invalid int) {
	allowed, invalid = parseAllowlist(s.UserAllowlist)
	return config.Bool(s.Enabled, false), allowed, invalid
}

// parseAllowlist reads a comma-separated list of user IDs. A blank value
// admits everyone. Any other value admits only the valid IDs in it, so a
// mistyped list hides Cadence instead of opening it to all users. invalid
// counts the entries that are not IDs.
func parseAllowlist(raw string) (a allowlist, invalid int) {
	if strings.TrimSpace(raw) == "" {
		return allowlist{everyone: true}, 0
	}
	a.ids = map[uuid.UUID]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := uuid.Parse(part)
		if err != nil {
			invalid++
			continue
		}
		a.ids[id] = true
	}
	return a, invalid
}

func (a allowlist) allows(id uuid.UUID) bool { return a.everyone || a.ids[id] }

// guard answers 404 to a signed-in user outside the list, as if the routes
// were not mounted. It must run after auth.Guard and before any scope check,
// which would answer 403 and reveal the feature.
func (a allowlist) guard() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			s, err := auth.Require(c)
			if err != nil {
				return err
			}
			if !a.allows(s.UserID) {
				return httpx.NotFound("")
			}
			return next(c)
		}
	}
}
