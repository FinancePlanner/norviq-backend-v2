-- Onboarding answers: what a user picked in the first-run questionnaire
-- (goal, pain points, holdings preference, spending preference). Enum values
-- only, validated in the API against an allowlist (identity/onboarding_answers.go);
-- the columns carry no check, so a new option never needs a migration.
--
-- One row per user, written once after account creation; a later write needs
-- an explicit edit. The row is personal data: it is in the data export
-- (type onboardingAnswers) and goes with the account (ON DELETE CASCADE).
--
-- Goose-only (no Fluent counterpart). A new table takes no lock on existing
-- ones beyond the brief one for the users foreign key.

-- +goose Up
CREATE TABLE IF NOT EXISTS public.onboarding_answers (
    id uuid NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    user_id uuid NOT NULL UNIQUE REFERENCES public.users(id) ON DELETE CASCADE,
    goal text,
    pain_points text[] NOT NULL DEFAULT '{}',
    holdings_preference text[] NOT NULL DEFAULT '{}',
    spending_preference text[] NOT NULL DEFAULT '{}',
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS public.onboarding_answers;
