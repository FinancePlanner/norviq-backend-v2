package goalplanning

import (
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/swiftjson"

	"github.com/labstack/echo/v5"
)

// acceptLanguage is the request's header. Before set-up, the plan's currency
// can depend on it.
func acceptLanguage(c *echo.Context) string { return c.Request().Header.Get("Accept-Language") }

func (h *handler) plan(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	out, err := h.svc.moneyPlan(c.Request().Context(), s.UserID, acceptLanguage(c), planChanges{})
	if err != nil {
		return err
	}
	return httpx.OK(c, out)
}

// previewPlan is plan with changes that are not stored, so it needs no more
// than goals:read and ignores how many active goals the user may have.
func (h *handler) previewPlan(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var in planPreviewInput
	if err := swiftjson.DecodeRequest(c, &in); err != nil {
		return err
	}
	out, err := h.svc.moneyPlan(c.Request().Context(), s.UserID, acceptLanguage(c), planChanges{settings: in.Settings, goals: in.Goals})
	if err != nil {
		return err
	}
	return httpx.OK(c, out)
}

func (h *handler) savePlanSettings(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var in planSettingsInput
	if err := swiftjson.DecodeRequest(c, &in); err != nil {
		return err
	}
	if in.Currency == nil {
		return swiftjson.KeyNotFound("currency", nil)
	}
	out, err := h.svc.savePlanSettings(c.Request().Context(), s.UserID, acceptLanguage(c), &in)
	if err != nil {
		return err
	}
	return httpx.OK(c, out)
}
