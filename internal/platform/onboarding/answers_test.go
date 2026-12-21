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
