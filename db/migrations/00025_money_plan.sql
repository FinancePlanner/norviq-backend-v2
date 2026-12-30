-- Money plan: what a user has available for their goals each month, and the
-- costs that come once a year.
--
-- money_plan_settings has one row per user. The income, spending and guess
-- columns are monthly amounts and stay NULL until there is a figure for them.
-- extra_monthly is money put towards the goals on top. funding_order decides
-- how goals without a fixed payment share the money. first_month is the first
-- day of the first month the plan covers.
--
-- yearly_costs has one row per cost, due in the same month every year.
--
-- Both tables are personal data and go with the account (ON DELETE CASCADE).
--
-- Goose-only (no Fluent counterpart). New tables take no lock on existing
-- ones beyond the brief one for the users foreign key; lock_timeout makes the
-- migration fail instead of waiting for it behind a long transaction.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE public.money_plan_settings (
    user_id uuid NOT NULL PRIMARY KEY REFERENCES public.users(id) ON DELETE CASCADE,
    currency text NOT NULL,
    income_monthly double precision,
    income_confirmed_at timestamp with time zone,
    spending_monthly double precision,
    guess_monthly double precision,
    extra_monthly double precision NOT NULL DEFAULT 0,
    funding_order text NOT NULL DEFAULT 'nearest_first' CHECK (funding_order IN ('nearest_first', 'side_by_side')),
    first_month date NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now()
);
CREATE TABLE public.yearly_costs (
    id uuid NOT NULL PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    name text NOT NULL,
    amount double precision NOT NULL,
    currency text NOT NULL,
    month smallint NOT NULL CHECK (month BETWEEN 1 AND 12),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now()
);
CREATE INDEX yearly_costs_user_id_idx ON public.yearly_costs (user_id);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE public.yearly_costs;
DROP TABLE public.money_plan_settings;
