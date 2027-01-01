package onboarding_test

import (
	"slices"
	"testing"

	"norviq-api/internal/platform/onboarding"
)

// Every order is a permutation of the three steps, whatever the goal.
func TestGuidedStartOrderIsAlwaysAllThreeSteps(t *testing.T) {
	want := []string{onboarding.StepAddHolding, onboarding.StepSetBudget, onboarding.StepSetGoal}
	goals := []string{
		"trackEverything", "seeWhereMoneyGoes", "planLongTerm", "saveSpendSmarter", "getSeriousAboutPortfolio", "justLooking",
		"build_wealth", "track_portfolio", "control_spending", "replace_spreadsheets", "not-a-goal",
		"save_for_something", "saveForSomething",
	}
	check := func(name string, got []string) {
		sorted := slices.Clone(got)
		slices.Sort(sorted)
		if !slices.Equal(sorted, want) {
			t.Errorf("%s: %v is not the three steps", name, got)
		}
	}
	check("nil", onboarding.GuidedStartOrder(nil))
	for _, g := range goals {
		check(g, onboarding.GuidedStartOrder(&g))
	}
	// The result is the caller's own copy.
	first := onboarding.GuidedStartOrder(nil)
	first[0] = "changed"
	if onboarding.GuidedStartOrder(nil)[0] != onboarding.StepAddHolding {
		t.Fatal("GuidedStartOrder returned shared state")
	}
}

// Saving for something is a goal in both vocabularies: iOS and the web each
// send their own spelling.
func TestValidateAnswersTakesSaveForSomething(t *testing.T) {
	for _, goal := range []string{"save_for_something", "saveForSomething"} {
		got, err := onboarding.ValidateAnswers(onboarding.Answers{Goal: &goal})
		if err != nil {
			t.Errorf("%s: %v", goal, err)
			continue
		}
		if got.Goal == nil || *got.Goal != goal {
			t.Errorf("%s: stored as %v", goal, got.Goal)
		}
	}
}

// Someone saving for something sets the goal first, then the budget that
// pays for it.
func TestGuidedStartOrderSaveForSomething(t *testing.T) {
	want := []string{onboarding.StepSetGoal, onboarding.StepSetBudget, onboarding.StepAddHolding}
	for _, goal := range []string{"save_for_something", "saveForSomething"} {
		if got := onboarding.GuidedStartOrder(&goal); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", goal, got, want)
		}
	}
}
