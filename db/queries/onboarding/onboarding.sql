-- Onboarding state (internal/platform/onboarding). Other domains latch the
-- guided-start steps through LatchFirst*.

-- name: EnsureOnboardingState :exec
INSERT INTO onboarding_state (id, user_id, created_at, updated_at)
VALUES ($1, $2, NOW(), NOW())
ON CONFLICT (user_id) DO NOTHING;

-- name: OnboardingStateByUser :one
SELECT * FROM onboarding_state WHERE user_id = $1 LIMIT 1;

-- name: SaveOnboardingState :exec
UPDATE onboarding_state
SET funnel_step = $2, funnel_completed_at = $3, guided_start_dismissed_at = $4, updated_at = $5
WHERE id = $1;

-- name: LatchFirstHolding :exec
INSERT INTO onboarding_state (id, user_id, first_holding_at, created_at, updated_at)
VALUES ($1, $2, NOW(), NOW(), NOW())
ON CONFLICT (user_id) DO UPDATE
SET first_holding_at = COALESCE(onboarding_state.first_holding_at, EXCLUDED.first_holding_at), updated_at = NOW();

-- name: LatchFirstBudget :exec
INSERT INTO onboarding_state (id, user_id, first_budget_at, created_at, updated_at)
VALUES ($1, $2, NOW(), NOW(), NOW())
ON CONFLICT (user_id) DO UPDATE
SET first_budget_at = COALESCE(onboarding_state.first_budget_at, EXCLUDED.first_budget_at), updated_at = NOW();

-- name: LatchFirstGoal :exec
INSERT INTO onboarding_state (id, user_id, first_goal_at, created_at, updated_at)
VALUES ($1, $2, NOW(), NOW(), NOW())
ON CONFLICT (user_id) DO UPDATE
SET first_goal_at = COALESCE(onboarding_state.first_goal_at, EXCLUDED.first_goal_at), updated_at = NOW();

-- Onboarding answers (identity/onboarding_answers.go).

-- name: OnboardingAnswersByUser :many
SELECT * FROM onboarding_answers WHERE user_id = $1 LIMIT 1;

-- name: InsertOnboardingAnswersIfAbsent :execrows
-- First write wins: an existing row is left exactly as it is.
INSERT INTO onboarding_answers (id, user_id, goal, pain_points, holdings_preference, spending_preference, created_at, updated_at)
VALUES (@id, @user_id, @goal, @pain_points, @holdings_preference, @spending_preference, @now, @now)
ON CONFLICT (user_id) DO NOTHING;

-- name: ReplaceOnboardingAnswers :exec
-- The explicit edit: the whole answer set is replaced.
INSERT INTO onboarding_answers (id, user_id, goal, pain_points, holdings_preference, spending_preference, created_at, updated_at)
VALUES (@id, @user_id, @goal, @pain_points, @holdings_preference, @spending_preference, @now, @now)
ON CONFLICT (user_id) DO UPDATE
SET goal = EXCLUDED.goal, pain_points = EXCLUDED.pain_points,
    holdings_preference = EXCLUDED.holdings_preference,
    spending_preference = EXCLUDED.spending_preference, updated_at = EXCLUDED.updated_at;

-- name: OnboardingGoalByUser :many
SELECT goal FROM onboarding_answers WHERE user_id = $1 LIMIT 1;
