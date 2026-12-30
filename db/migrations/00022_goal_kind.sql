-- Goal kinds: savings goals and debts beside today's invested goals.
--
-- kind decides which rules a goal follows. 'invest' is every goal that exists
-- today: its value comes from its portfolios. A 'savings' goal is worth its
-- starting amount plus the money logged to it, and a 'debt' is a balance with a
-- yearly rate and a minimum payment, so neither needs a portfolio.
-- debt_balance is the balance on debt_balance_at; target_amount keeps the
-- balance the debt started with. counting_from is set when a goal becomes a
-- savings goal: money logged before it is already in its starting amount.
--
-- Goose-only (no Fluent counterpart). Every existing row keeps its meaning.
-- Going down deletes goals without a portfolio: the old schema cannot hold
-- them.

-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.financial_goals
    ALTER COLUMN portfolio_list_id DROP NOT NULL,
    ADD COLUMN kind text DEFAULT 'invest' NOT NULL,
    ADD COLUMN debt_annual_rate double precision,
    ADD COLUMN debt_minimum_payment double precision,
    ADD COLUMN debt_balance double precision,
    ADD COLUMN debt_balance_at timestamp with time zone,
    ADD COLUMN counting_from timestamp with time zone,
    ADD CONSTRAINT financial_goals_kind_check CHECK (kind IN ('savings', 'invest', 'debt')),
    ADD CONSTRAINT financial_goals_invest_portfolio_check CHECK (kind <> 'invest' OR portfolio_list_id IS NOT NULL),
    ADD CONSTRAINT financial_goals_debt_check CHECK (kind <> 'debt' OR (
        debt_annual_rate IS NOT NULL AND debt_minimum_payment IS NOT NULL
        AND debt_balance IS NOT NULL AND debt_balance_at IS NOT NULL));

-- +goose Down
SET LOCAL lock_timeout = '5s';
DELETE FROM public.financial_goals WHERE portfolio_list_id IS NULL;
ALTER TABLE public.financial_goals
    DROP CONSTRAINT financial_goals_debt_check,
    DROP CONSTRAINT financial_goals_invest_portfolio_check,
    DROP CONSTRAINT financial_goals_kind_check,
    DROP COLUMN counting_from,
    DROP COLUMN debt_balance_at,
    DROP COLUMN debt_balance,
    DROP COLUMN debt_minimum_payment,
    DROP COLUMN debt_annual_rate,
    DROP COLUMN kind,
    ALTER COLUMN portfolio_list_id SET NOT NULL;
