package identity

import (
	"errors"

	"norviq-api/internal/apijson"
	"norviq-api/internal/auth"
	"norviq-api/internal/httpx"
	"norviq-api/internal/platform/onboarding"

	"github.com/labstack/echo/v5"
)

// --- onboarding answers --------------------------------------------------------

// onboardingAnswersDTO is StockPlanShared.OnboardingAnswersDTO. Values are
// carried as strings: iOS and the web have different option sets, and a client
// treats a value it does not know as no answer.
type onboardingAnswersDTO struct {
	Goal               *string       `json:"goal,omitempty"`
	PainPoints         []string      `json:"painPoints"`
	HoldingsPreference []string      `json:"holdingsPreference"`
	SpendingPreference []string      `json:"spendingPreference"`
	UpdatedAt          *apijson.Time `json:"updatedAt,omitempty"`
}

func answersDTO(a onboarding.Answers) onboardingAnswersDTO {
	return onboardingAnswersDTO{
		Goal: a.Goal, PainPoints: a.PainPoints, HoldingsPreference: a.HoldingsPreference,
		SpendingPreference: a.SpendingPreference, UpdatedAt: apijson.TimePtr(a.UpdatedAt),
	}
}

// onboardingAnswersGet answers 200 with empty lists when nothing is stored.
func (s *service) onboardingAnswersGet(c *echo.Context) error {
	sess, err := auth.Require(c)
	if err != nil {
		return err
	}
	a, err := onboarding.FetchAnswers(c.Request().Context(), s.d.DB, sess.UserID)
	if err != nil {
		return err
	}
	return httpx.OK(c, answersDTO(a))
}

// onboardingAnswersPut stores the answers the first time (201) and otherwise
// answers 200 with what is already stored, untouched. replace: true is the
// explicit edit and overwrites the whole set. See onboarding.SaveAnswers.
func (s *service) onboardingAnswersPut(c *echo.Context) error {
	sess, err := auth.Require(c)
	if err != nil {
		return err
	}
	var p struct {
		Goal               *string  `json:"goal"`
		PainPoints         []string `json:"painPoints"`
		HoldingsPreference []string `json:"holdingsPreference"`
		SpendingPreference []string `json:"spendingPreference"`
		Replace            bool     `json:"replace"`
	}
	if err := httpx.Decode(c, &p); err != nil {
		return err
	}
	if p.Goal != nil && *p.Goal == "" {
		p.Goal = nil
	}
	a, err := onboarding.ValidateAnswers(onboarding.Answers{
		Goal: p.Goal, PainPoints: p.PainPoints, HoldingsPreference: p.HoldingsPreference, SpendingPreference: p.SpendingPreference,
	})
	if err != nil {
		var invalid *onboarding.InvalidAnswerError
		if errors.As(err, &invalid) || errors.Is(err, onboarding.ErrNoAnswers) {
			return httpx.BadRequest(err.Error())
		}
		return err
	}
	stored, wrote, err := onboarding.SaveAnswers(c.Request().Context(), s.d.DB, sess.UserID, a, p.Replace, s.now())
	if err != nil {
		return err
	}
	if wrote && !p.Replace {
		return httpx.Created(c, answersDTO(stored))
	}
	return httpx.OK(c, answersDTO(stored))
}
