package goalplanning

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/mailer"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
)

const (
	workbookType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	// workbookMailWindow is the time in which one user gets one mail, however
	// often it is asked for: a double click, or a retry after a lost answer.
	workbookMailWindow = time.Minute
)

// workbook is the user's plan as a file, and the name of the file.
func (s *service) workbook(ctx context.Context, userID uuid.UUID, acceptLanguage string, language workbookLanguage) (content []byte, name string, err error) {
	plan, err := s.moneyPlan(ctx, userID, acceptLanguage, planChanges{})
	if err != nil {
		return nil, "", err
	}
	content, err = planWorkbook(&plan, plan.yearly, len(plan.YearlyCosts)-len(plan.yearly), language)
	return content, fmt.Sprintf("norviq-goals-%s.xlsx", plan.OpenMonth), err
}

// workbookLanguageOf is the lang of the request, English without one.
func workbookLanguageOf(c *echo.Context) (workbookLanguage, error) {
	text := c.QueryParam("lang")
	if text == "" {
		return workbookEnglish, nil
	}
	language, ok := parseWorkbookLanguage(text)
	if !ok {
		return "", httpx.Unprocessable("lang must be en or pt-PT")
	}
	return language, nil
}

func (h *handler) downloadWorkbook(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	language, err := workbookLanguageOf(c)
	if err != nil {
		return err
	}
	content, name, err := h.svc.workbook(c.Request().Context(), s.UserID, acceptLanguage(c), language)
	if err != nil {
		return err
	}
	header := c.Response().Header()
	header.Set(echo.HeaderContentDisposition, `attachment; filename="`+name+`"`)
	header.Set(echo.HeaderCacheControl, "private, no-store")
	return c.Blob(http.StatusOK, workbookType, content)
}

// emailWorkbook sends the file to the address of the account, and to no other.
func (h *handler) emailWorkbook(c *echo.Context) error {
	s, err := auth.Require(c)
	if err != nil {
		return err
	}
	language, err := workbookLanguageOf(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	user, err := h.svc.q.GetUserEmailForMail(ctx, s.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.Unauthorized()
	}
	if err != nil {
		return err
	}
	// Mail to an address nobody confirmed can reach someone else.
	if user.EmailVerifiedAt == nil {
		return httpx.Abort(http.StatusConflict, "Confirm your email address first.")
	}
	content, name, err := h.svc.workbook(ctx, s.UserID, acceptLanguage(c), language)
	if err != nil {
		return err
	}
	t := workbookTexts[language]
	window := h.svc.now().Unix() / int64(workbookMailWindow/time.Second)
	if err := h.mail.Send(ctx, mailer.Message{
		To: user.Email, Subject: t.mailSubject, Body: t.mailBody, Purpose: "goals_workbook",
		Attachments:    []mailer.Attachment{{Filename: name, ContentType: workbookType, Content: content}},
		IdempotencyKey: fmt.Sprintf("goals-workbook/%s/%s/%d", apijson.FormatUUID(s.UserID), language, window),
	}); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}
