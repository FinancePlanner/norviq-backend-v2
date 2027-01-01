package identity

import (
	"context"
	"slices"
	"testing"
)

func answersOf(t *testing.T, h *harness, token string) onboardingAnswersDTO {
	t.Helper()
	r := h.Do("GET", "/v1/onboarding/answers", token, nil)
	if r.Status != 200 {
		t.Fatalf("get answers: %d %s", r.Status, r.Body)
	}
	var dto onboardingAnswersDTO
	r.JSON(t, &dto)
	return dto
}

func guidedOrderOf(t *testing.T, h *harness, token string) []string {
	t.Helper()
	var dto onboardingStateDTO
	h.Do("GET", "/v1/onboarding", token, nil).JSON(t, &dto)
	return dto.GuidedStartOrder
}

func TestOnboardingAnswersAllowlist(t *testing.T) {
	h := newHarness(t)
	a := h.register("answers", "answers@example.com")

	// Nothing stored: 200 with empty lists, never null, and no goal.
	if r := h.Do("GET", "/v1/onboarding/answers", a.Token, nil); r.Status != 200 ||
		string(r.Body) != `{"painPoints":[],"holdingsPreference":[],"spendingPreference":[]}` {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	expect(t, h.Do("GET", "/v1/onboarding/answers", "", nil), 401, "")
	expect(t, h.Do("PUT", "/v1/onboarding/answers", "", map[string]any{"goal": "justLooking"}), 401, "")

	// Every field rejects a value that is not on its allowlist, free text included.
	for _, c := range []struct {
		body map[string]any
		why  string
	}{
		{map[string]any{"goal": "getRichQuick"}, "Unknown goal getRichQuick"},
		{map[string]any{"goal": "I want to retire at 40"}, "Unknown goal I want to retire at 40"},
		{map[string]any{"goal": "justLooking", "painPoints": []string{"scattered", "taxes"}}, "Unknown pain point taxes"},
		{map[string]any{"goal": "justLooking", "holdingsPreference": []string{"crypto"}}, "Unknown holdings preference crypto"},
		{map[string]any{"goal": "justLooking", "spendingPreference": []string{"dining", "gambling"}}, "Unknown spending preference gambling"},
		// A value from another field's list is still unknown here.
		{map[string]any{"goal": "dining"}, "Unknown goal dining"},
		// An answer set with nothing in it cannot take the first-write slot.
		{map[string]any{}, "No onboarding answers to save"},
		{map[string]any{"goal": "", "painPoints": []string{}, "replace": true}, "No onboarding answers to save"},
	} {
		expect(t, h.Do("PUT", "/v1/onboarding/answers", a.Token, c.body), 400, c.why)
	}
	// None of the rejected writes stored anything.
	var n int
	_ = h.Deps.DB.QueryRow(context.Background(), `SELECT count(*) FROM onboarding_answers WHERE user_id = $1`, a.UserID.Std()).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows after rejected writes", n)
	}

	// Both vocabularies are accepted, snake_case keys too, duplicates collapse.
	r := h.Do("PUT", "/v1/onboarding/answers", a.Token, map[string]any{
		"goal": "control_spending", "pain_points": []string{"scattered", "budget_blindspots", "scattered"},
		"holdings_preference": []string{"indexFunds", "import_csv"}, "spending_preference": []string{"dining", "monthly_budget"},
	})
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var dto onboardingAnswersDTO
	r.JSON(t, &dto)
	if dto.Goal == nil || *dto.Goal != "control_spending" || !slices.Equal(dto.PainPoints, []string{"scattered", "budget_blindspots"}) ||
		!slices.Equal(dto.HoldingsPreference, []string{"indexFunds", "import_csv"}) ||
		!slices.Equal(dto.SpendingPreference, []string{"dining", "monthly_budget"}) || dto.UpdatedAt == nil {
		t.Fatalf("%s", r.Body)
	}

	// Scoped tokens: settings:read reads, and needs settings:write to write.
	pat := h.Do("POST", "/v1/tokens", a.Token, map[string]any{"name": "ro", "scopes": []string{"settings:read"}})
	var created patCreateResponse
	pat.JSON(t, &created)
	expect(t, h.Do("GET", "/v1/onboarding/answers", created.Token, nil), 200, "")
	expect(t, h.Do("PUT", "/v1/onboarding/answers", created.Token, map[string]any{"goal": "justLooking", "replace": true}), 403, "")
}

// The server rule: the first write wins, and only an explicit edit
// (replace: true) overwrites. iOS and the web send the questionnaire answers
// after every sign-up screen success, and that screen also succeeds when the
// user signs in to an account that already exists.
func TestOnboardingAnswersFirstWriteWins(t *testing.T) {
	h := newHarness(t)
	a := h.register("firstwrite", "firstwrite@example.com")

	first := map[string]any{"goal": "seeWhereMoneyGoes", "painPoints": []string{"mysterySpending"}, "spendingPreference": []string{"dining", "travel"}}
	if r := h.Do("PUT", "/v1/onboarding/answers", a.Token, first); r.Status != 201 {
		t.Fatalf("first write: %d %s", r.Status, r.Body)
	}
	stored := answersOf(t, h, a.Token)

	// A later sign-in to the same account, then the same questionnaire upload
	// with different answers: 200, and nothing changes.
	login := h.Do("POST", "/v1/auth/login", "", map[string]any{"email": "firstwrite@example.com", "password": goodPassword})
	var again AuthResponse
	login.JSON(t, &again)
	if login.Status != 200 || again.Token == "" {
		t.Fatalf("login: %d %s", login.Status, login.Body)
	}
	second := map[string]any{"goal": "planLongTerm", "painPoints": []string{"overweight"}, "holdingsPreference": []string{"bonds"}}
	for _, body := range []map[string]any{second, {"goal": "planLongTerm", "replace": false}} {
		r := h.Do("PUT", "/v1/onboarding/answers", again.Token, body)
		if r.Status != 200 {
			t.Fatalf("second write: %d %s", r.Status, r.Body)
		}
		var got onboardingAnswersDTO
		r.JSON(t, &got)
		if got.Goal == nil || *got.Goal != "seeWhereMoneyGoes" {
			t.Fatalf("second write must answer with the stored set: %s", r.Body)
		}
	}
	kept := answersOf(t, h, a.Token)
	if *kept.Goal != "seeWhereMoneyGoes" || !slices.Equal(kept.PainPoints, []string{"mysterySpending"}) || len(kept.HoldingsPreference) != 0 ||
		!slices.Equal(kept.SpendingPreference, []string{"dining", "travel"}) || !kept.UpdatedAt.Equal(stored.UpdatedAt.Time) {
		t.Fatalf("answers changed without an explicit edit: %+v", kept)
	}

	// The explicit edit replaces the whole set, including lists it leaves out.
	r := h.Do("PUT", "/v1/onboarding/answers", a.Token, map[string]any{"goal": "planLongTerm", "holdingsPreference": []string{"bonds"}, "replace": true})
	if r.Status != 200 {
		t.Fatalf("replace: %d %s", r.Status, r.Body)
	}
	edited := answersOf(t, h, a.Token)
	if *edited.Goal != "planLongTerm" || len(edited.PainPoints) != 0 || !slices.Equal(edited.HoldingsPreference, []string{"bonds"}) || len(edited.SpendingPreference) != 0 {
		t.Fatalf("replace did not overwrite: %+v", edited)
	}
	// replace on an account with no answers yet stores them.
	b := h.register("editfirst", "editfirst@example.com")
	expect(t, h.Do("PUT", "/v1/onboarding/answers", b.Token, map[string]any{"goal": "justLooking", "replace": true}), 200, "")
	if got := answersOf(t, h, b.Token); got.Goal == nil || *got.Goal != "justLooking" {
		t.Fatalf("%+v", got)
	}
	// One user's answers are never another's.
	if got := answersOf(t, h, a.Token); *got.Goal != "planLongTerm" {
		t.Fatalf("%+v", got)
	}
}

// The goal orders the guided-start steps; both vocabularies map, and no
// answers or a goal with no opinion keeps today's order.
func TestGuidedStartOrderFollowsGoal(t *testing.T) {
	h := newHarness(t)
	a := h.register("ordered", "ordered@example.com")
	def := []string{"add_holding", "set_budget", "set_goal"}
	if got := guidedOrderOf(t, h, a.Token); !slices.Equal(got, def) {
		t.Fatalf("no answers: %v", got)
	}
	for _, c := range []struct {
		goal string
		want []string
	}{
		{"seeWhereMoneyGoes", []string{"set_budget", "add_holding", "set_goal"}},
		{"control_spending", []string{"set_budget", "add_holding", "set_goal"}},
		{"saveSpendSmarter", []string{"set_budget", "set_goal", "add_holding"}},
		{"planLongTerm", []string{"set_goal", "add_holding", "set_budget"}},
		{"build_wealth", []string{"set_goal", "add_holding", "set_budget"}},
		{"saveForSomething", []string{"set_goal", "set_budget", "add_holding"}},
		{"save_for_something", []string{"set_goal", "set_budget", "add_holding"}},
		{"getSeriousAboutPortfolio", def},
		{"track_portfolio", def},
		{"trackEverything", def},
		{"replace_spreadsheets", def},
		{"justLooking", def},
	} {
		expect(t, h.Do("PUT", "/v1/onboarding/answers", a.Token, map[string]any{"goal": c.goal, "replace": true}), 200, "")
		if got := guidedOrderOf(t, h, a.Token); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.goal, got, c.want)
		}
	}
	// The PATCH response carries the order too.
	var dto onboardingStateDTO
	h.Do("PUT", "/v1/onboarding/answers", a.Token, map[string]any{"goal": "planLongTerm", "replace": true})
	h.Do("PATCH", "/v1/onboarding", a.Token, map[string]any{"funnelStep": "budget"}).JSON(t, &dto)
	if !slices.Equal(dto.GuidedStartOrder, []string{"set_goal", "add_holding", "set_budget"}) {
		t.Fatalf("patch order %v", dto.GuidedStartOrder)
	}
	// Answers with no goal keep the default.
	b := h.register("nogoal", "nogoal@example.com")
	expect(t, h.Do("PUT", "/v1/onboarding/answers", b.Token, map[string]any{"painPoints": []string{"scattered"}}), 201, "")
	if got := guidedOrderOf(t, h, b.Token); !slices.Equal(got, def) {
		t.Fatalf("no goal: %v", got)
	}
}
