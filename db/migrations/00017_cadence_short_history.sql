-- Cadence short-history readings and price levels.
--
-- short_history marks a monthly reading ranked on 15 to 59 earlier months
-- instead of 60 or more; its zone never reaches x4 or very_extended.
-- history_months is how many months of price history lead up to the reading;
-- it is also set on a reading with no zone. price_levels holds the price where
-- each zone starts under the price-trend lens; only the two rows per symbol
-- and timeframe that the API serves have it. Rows written before this
-- migration read false, 0 and null until the zones job rewrites them.
--
-- Version 00016 belongs to the onboarding answers migration, which must be
-- applied first: goose does not run a version below the newest applied one.
--
-- Goose-only (no Fluent counterpart). Plain ADD COLUMN with a constant default
-- or none, so no table rewrite; the statements are idempotent. ALTER TABLE
-- still needs a brief ACCESS EXCLUSIVE lock: lock_timeout makes the PreSync
-- migration fail fast instead of queueing behind live traffic.

-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.cadence_zones
    ADD COLUMN IF NOT EXISTS short_history boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS history_months integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS price_levels jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.cadence_zones
    DROP COLUMN IF EXISTS price_levels,
    DROP COLUMN IF EXISTS history_months,
    DROP COLUMN IF EXISTS short_history;
