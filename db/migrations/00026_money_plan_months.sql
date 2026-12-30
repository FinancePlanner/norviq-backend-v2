-- Money plan: the months a user has closed.
--
-- money_plan_months has one row per user and closed month. month is the first
-- day of the month. transfers_done, spending_normal and yearly_costs_known are
-- the three things the user answers when closing it. amount is the money they
-- put aside, in currency, and unallocated is the part of it that no goal could
-- take. The rest of it is in financial_goal_contributions.
--
-- The table is personal data and goes with the account (ON DELETE CASCADE).
--
-- Goose-only (no Fluent counterpart). A new table takes no lock on existing
-- ones beyond the brief one for the users foreign key; lock_timeout makes the
-- migration fail instead of waiting for it behind a long transaction.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE public.money_plan_months (
    user_id uuid NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    month date NOT NULL,
    transfers_done boolean NOT NULL,
    spending_normal boolean NOT NULL,
    yearly_costs_known boolean NOT NULL,
    amount double precision NOT NULL,
    currency text NOT NULL,
    unallocated double precision NOT NULL,
    closed_at timestamp with time zone NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, month)
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE public.money_plan_months;
