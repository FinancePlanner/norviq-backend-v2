package identity

import (
	"encoding/json"
	"slices"
	"sort"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/jsonx"
	"norviq-api/internal/platform/onboarding"
	"norviq-api/internal/store/onboardingdb"
	"norviq-api/internal/store/usersdb"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"
)

// --- onboarding ---------------------------------------------------------------

var clientWritableOnboardingKeys = []string{
	"funnelStep", "funnel_step", "funnelCompleted", "funnel_completed",
	"guidedStartDismissed", "guided_start_dismissed",
	"displayCurrency", "display_currency",
}

var funnelSteps = []string{"questionnaire", "paywall", "welcome", "import", "budget", "done"}

// onboardingStateDTO is StockPlanShared.OnboardingStateDTO.
type onboardingStateDTO struct {
	FunnelStep             *string       `json:"funnelStep,omitempty"`
	FunnelCompletedAt      *apijson.Time `json:"funnelCompletedAt,omitempty"`
	AddHoldingCompleted    bool          `json:"addHoldingCompleted"`
	FirstHoldingAt         *apijson.Time `json:"firstHoldingAt,omitempty"`
	SetBudgetCompleted     bool          `json:"setBudgetCompleted"`
	FirstBudgetAt          *apijson.Time `json:"firstBudgetAt,omitempty"`
	SetGoalCompleted       bool          `json:"setGoalCompleted"`
	FirstGoalAt            *apijson.Time `json:"firstGoalAt,omitempty"`
	GuidedStartDismissedAt *apijson.Time `json:"guidedStartDismissedAt,omitempty"`
	// GuidedStartOrder is the three step ids in the order to show them: the
	// user's onboarding goal puts the closest step first, and with no answers
	// it is the default order. Clients show the steps in this order.
	GuidedStartOrder []string `json:"guidedStartOrder"`
}

func onboardingDTO(r onboardingdb.OnboardingState, order []string) onboardingStateDTO {
	return onboardingStateDTO{
		FunnelStep: r.FunnelStep, FunnelCompletedAt: apijson.TimePtr(r.FunnelCompletedAt),
		AddHoldingCompleted: r.FirstHoldingAt != nil, FirstHoldingAt: apijson.TimePtr(r.FirstHoldingAt),
		SetBudgetCompleted: r.FirstBudgetAt != nil, FirstBudgetAt: apijson.TimePtr(r.FirstBudgetAt),
		SetGoalCompleted: r.FirstGoalAt != nil, FirstGoalAt: apijson.TimePtr(r.FirstGoalAt),
		GuidedStartDismissedAt: apijson.TimePtr(r.GuidedStartDismissedAt),
		GuidedStartOrder:       order,
	}
}

func (s *service) onboardingGet(c *echo.Context) error {
	sess, err := auth.Require(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	row, err := onboarding.FetchOrCreate(ctx, s.d.DB, sess.UserID)
	if err != nil {
		return err
	}
	order, err := onboarding.GuidedStartOrderForUser(ctx, s.d.DB, sess.UserID)
	if err != nil {
		return err
	}
	return httpx.OK(c, onboardingDTO(row, order))
}

func (s *service) onboardingPatch(c *echo.Context) error {
	sess, err := auth.Require(c)
	if err != nil {
		return err
	}
	body, err := readBody(c)
	if err != nil {
		return err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil || object == nil {
		return httpx.BadRequest("Expected a JSON object")
	}
	keys := make([]string, 0, len(object))
	for k := range object {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !slices.Contains(clientWritableOnboardingKeys, k) {
			return httpx.BadRequest(k + " is set by the server, not by clients")
		}
	}
	var p struct {
		FunnelStep           *string `json:"funnelStep"`
		FunnelCompleted      *bool   `json:"funnelCompleted"`
		GuidedStartDismissed *bool   `json:"guidedStartDismissed"`
		// DisplayCurrency: absent leaves it, null clears it, a code sets it.
		DisplayCurrency jsonx.OptionalString `json:"displayCurrency"`
	}
	if err := apijson.Unmarshal(body, &p); err != nil {
		return httpx.BadRequest(err.Error())
	}
	if p.FunnelCompleted != nil && !*p.FunnelCompleted {
		return httpx.BadRequest("funnelCompleted is one-way")
	}
	if p.FunnelStep != nil && !slices.Contains(funnelSteps, *p.FunnelStep) {
		return httpx.BadRequest("Unknown funnel step " + *p.FunnelStep)
	}
	if err := validateDisplayCurrency(p.DisplayCurrency); err != nil {
		return err
	}
	ctx := c.Request().Context()
	var row onboardingdb.OnboardingState
	var order []string
	err = pgx.BeginFunc(ctx, s.d.DB, func(tx pgx.Tx) error {
		now := s.now()
		var err error
		row, err = onboarding.Apply(ctx, tx, sess.UserID, onboarding.Patch{
			FunnelStep: p.FunnelStep, FunnelCompleted: p.FunnelCompleted, GuidedStartDismissed: p.GuidedStartDismissed,
		}, now)
		if err != nil {
			return err
		}
		if order, err = onboarding.GuidedStartOrderForUser(ctx, tx, sess.UserID); err != nil {
			return err
		}
		return setDisplayCurrency(ctx, usersdb.New(tx), sess.UserID, p.DisplayCurrency, now)
	})
	if err != nil {
		return err
	}
	return httpx.OK(c, onboardingDTO(row, order))
}
