package onboarding

import (
	"context"
	"errors"
	"slices"
	"time"

	"norviq-api/internal/store/onboardingdb"

	"github.com/google/uuid"
)

// The onboarding answers: what a user picked in the first-run questionnaire.
// Only enum values are stored, and only the ones listed here. iOS and the web
// ask the same four questions with different option sets, so each allowlist
// is both sets; a value is stored as it was sent.
//
// These are answers about what the user wants from the app. They are not an
// investor profile: there is no risk tolerance, horizon or income here, and
// nothing in this package may be read as financial suitability.
var (
	answerGoals = []string{
		// iOS OnboardingGoal
		"trackEverything", "seeWhereMoneyGoes", "planLongTerm", "saveSpendSmarter", "getSeriousAboutPortfolio", "justLooking",
		"saveForSomething",
		// web questionnaire
		"build_wealth", "track_portfolio", "control_spending", "replace_spreadsheets",
		"save_for_something",
	}
	answerPainPoints = []string{
		// iOS OnboardingPainPoint
		"scattered", "mysterySpending", "notOnTrack", "spreadsheetChore", "saveMoreVibe", "overweight", "forgetExpenses",
		// web questionnaire
		"scattered_accounts", "unclear_progress", "manual_tracking", "budget_blindspots",
	}
	answerHoldingsPreferences = []string{
		// iOS OnboardingHoldingType
		"indexFunds", "individualStocks", "dividendPayers", "international", "bonds", "justFiguringOut",
		// web questionnaire
		"import_csv", "manual_entry", "later",
	}
	answerSpendingPreferences = []string{
		// iOS OnboardingSpendingLeak
		"dining", "subscriptions", "shopping", "travel", "transport", "smallDailySpends",
		// web questionnaire
		"monthly_budget", "recurring_expenses", "partner_expenses",
	}
)

// Answers is one user's answer set. Slices are never nil.
type Answers struct {
	Goal               *string
	PainPoints         []string
	HoldingsPreference []string
	SpendingPreference []string
	UpdatedAt          *time.Time
}

// InvalidAnswerError names the first value that is not on its allowlist.
type InvalidAnswerError struct{ Field, Value string }

func (e *InvalidAnswerError) Error() string { return "Unknown " + e.Field + " " + e.Value }

// ErrNoAnswers is an answer set with nothing in it. It is rejected so that an
// empty write can never take the first-write slot.
var ErrNoAnswers = errors.New("No onboarding answers to save") //nolint:staticcheck // shown to clients as the reason

// ValidateAnswers checks every value against its allowlist and returns the
// set with duplicates removed, in the order sent.
func ValidateAnswers(a Answers) (Answers, error) {
	if a.Goal != nil && !slices.Contains(answerGoals, *a.Goal) {
		return a, &InvalidAnswerError{"goal", *a.Goal}
	}
	var err error
	if a.PainPoints, err = validList("pain point", a.PainPoints, answerPainPoints); err != nil {
		return a, err
	}
	if a.HoldingsPreference, err = validList("holdings preference", a.HoldingsPreference, answerHoldingsPreferences); err != nil {
		return a, err
	}
	if a.SpendingPreference, err = validList("spending preference", a.SpendingPreference, answerSpendingPreferences); err != nil {
		return a, err
	}
	if a.Goal == nil && len(a.PainPoints)+len(a.HoldingsPreference)+len(a.SpendingPreference) == 0 {
		return a, ErrNoAnswers
	}
	return a, nil
}

func validList(field string, values, allowed []string) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !slices.Contains(allowed, v) {
			return nil, &InvalidAnswerError{field, v}
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

// FetchAnswers reads the user's answers. With no row it returns an empty set.
func FetchAnswers(ctx context.Context, db onboardingdb.DBTX, userID uuid.UUID) (Answers, error) {
	rows, err := onboardingdb.New(db).OnboardingAnswersByUser(ctx, userID)
	if err != nil || len(rows) == 0 {
		return Answers{PainPoints: []string{}, HoldingsPreference: []string{}, SpendingPreference: []string{}}, err
	}
	r := rows[0]
	return Answers{
		Goal: r.Goal, PainPoints: nonNil(r.PainPoints), HoldingsPreference: nonNil(r.HoldingsPreference),
		SpendingPreference: nonNil(r.SpendingPreference), UpdatedAt: &r.UpdatedAt,
	}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// SaveAnswers stores a validated answer set and returns what is stored, and
// whether this call wrote it.
//
// First write wins: without replace, an existing row is left exactly as it
// is and returned. That is the rule that keeps a sign-in to an existing
// account from overwriting its answers, and it is one atomic statement
// (INSERT ... ON CONFLICT DO NOTHING), so two racing first writes cannot both
// win. Only replace (an explicit edit by the user) overwrites.
func SaveAnswers(ctx context.Context, db onboardingdb.DBTX, userID uuid.UUID, a Answers, replace bool, now time.Time) (Answers, bool, error) {
	q := onboardingdb.New(db)
	wrote := true
	if replace {
		err := q.ReplaceOnboardingAnswers(ctx, onboardingdb.ReplaceOnboardingAnswersParams{
			ID: uuid.New(), UserID: userID, Goal: a.Goal, PainPoints: a.PainPoints,
			HoldingsPreference: a.HoldingsPreference, SpendingPreference: a.SpendingPreference, Now: now,
		})
		if err != nil {
			return Answers{}, false, err
		}
	} else {
		n, err := q.InsertOnboardingAnswersIfAbsent(ctx, onboardingdb.InsertOnboardingAnswersIfAbsentParams{
			ID: uuid.New(), UserID: userID, Goal: a.Goal, PainPoints: a.PainPoints,
			HoldingsPreference: a.HoldingsPreference, SpendingPreference: a.SpendingPreference, Now: now,
		})
		if err != nil {
			return Answers{}, false, err
		}
		wrote = n > 0
	}
	stored, err := FetchAnswers(ctx, db, userID)
	return stored, wrote, err
}

// Guided-start step ids, in today's order.
const (
	StepAddHolding = "add_holding"
	StepSetBudget  = "set_budget"
	StepSetGoal    = "set_goal"
)

var defaultGuidedStartOrder = []string{StepAddHolding, StepSetBudget, StepSetGoal}

// goalGuidedStartOrder puts the step closest to the user's stated goal first.
// A goal that is not here (or no goal) keeps the default order.
var goalGuidedStartOrder = map[string][]string{
	// "where my money goes": the budget first.
	"seeWhereMoneyGoes": {StepSetBudget, StepAddHolding, StepSetGoal},
	"control_spending":  {StepSetBudget, StepAddHolding, StepSetGoal},
	// saving toward something: the budget, then what it is for.
	"saveSpendSmarter": {StepSetBudget, StepSetGoal, StepAddHolding},
	// saving for one thing: the goal first, then the budget that pays for it.
	"saveForSomething":   {StepSetGoal, StepSetBudget, StepAddHolding},
	"save_for_something": {StepSetGoal, StepSetBudget, StepAddHolding},
	// a long-term target: the goal first.
	"planLongTerm": {StepSetGoal, StepAddHolding, StepSetBudget},
	"build_wealth": {StepSetGoal, StepAddHolding, StepSetBudget},
	// portfolio-focused goals (getSeriousAboutPortfolio, track_portfolio),
	// trackEverything, replace_spreadsheets and justLooking keep the default,
	// which already starts with the holding.
}

// GuidedStartOrder is the order of the three guided-start steps for a goal.
// It always holds each step exactly once.
func GuidedStartOrder(goal *string) []string {
	if goal != nil {
		if order, ok := goalGuidedStartOrder[*goal]; ok {
			return slices.Clone(order)
		}
	}
	return slices.Clone(defaultGuidedStartOrder)
}

// GuidedStartOrderForUser reads the user's goal and returns the step order.
func GuidedStartOrderForUser(ctx context.Context, db onboardingdb.DBTX, userID uuid.UUID) ([]string, error) {
	goals, err := onboardingdb.New(db).OnboardingGoalByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(goals) == 0 {
		return GuidedStartOrder(nil), nil
	}
	return GuidedStartOrder(goals[0]), nil
}
