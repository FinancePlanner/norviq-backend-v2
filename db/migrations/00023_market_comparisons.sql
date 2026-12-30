-- Comparisons that a signed-in user made and that anyone may now open by link.
--
-- The public page only ever reads this table: a visitor's address cannot make
-- the server look up a company, so it cannot use up the providers' quotas. A
-- row says nothing about who made it. symbols is the comparison's address, in
-- the order it was asked for ("NVDA,AMD"); figures is what the image says,
-- without texts, so either language can be drawn from it.
--
-- A job reads the figures again after each trading day for the ones people
-- still open: priced_on is the New York trading day of their prices, viewed_on
-- the last day the public page was opened, tried_at the job's last attempt.
--
-- Goose-only (no Fluent counterpart). A new table, so no lock on live ones.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS public.market_comparisons (
    symbols    text PRIMARY KEY,
    figures    jsonb NOT NULL,
    priced_on  date NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now(),
    viewed_on  date,
    tried_at   timestamptz
);
CREATE INDEX IF NOT EXISTS market_comparisons_viewed_on ON public.market_comparisons (viewed_on DESC)
    WHERE viewed_on IS NOT NULL;

-- +goose Down
DROP TABLE IF EXISTS public.market_comparisons;
