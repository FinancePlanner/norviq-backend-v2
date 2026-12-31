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

func (h *handler) closePlanMonth(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	var in closeMonthInput
	if err := swiftjson.DecodeRequest(c, &in); err != nil {
		return err
	}
	month, ok := parseMonth(c.Param("month"))
	if !ok {
		return httpx.Unprocessable("Write the month like 2027-01")
	}
	ctx, language := c.Request().Context(), acceptLanguage(c)
	out, err := h.svc.closeMonth(ctx, s.UserID, language, month, &in)
	if err != nil {
		return err
	}
	// The month is closed now, also when the new plan cannot be calculated.
	if h.achievements != nil {
		h.achievements(s.UserID)
	}
	if out.Plan, err = h.svc.moneyPlan(ctx, s.UserID, language, planChanges{}); err != nil {
		return err
	}
	return httpx.OK(c, out)
}
