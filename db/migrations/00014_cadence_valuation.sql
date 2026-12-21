-- Cadence valuation lens: each monthly row can also hold the company's
-- valuation reading, beside the price trend that was there before.
--
-- basis says which lens zone, percentile and sample_count come from ('trend'
-- or 'valuation'). trend_zone, trend_percentile, valuation_zone and
-- valuation_percentile keep each lens's own result, before the guards.
-- valuation_detail holds the multiples and the price levels; only the two rows
-- per symbol that the API serves have it. Rows written before this migration
-- are trend rows with the new columns null until the zones job rewrites them.
--
-- Goose-only (no Fluent counterpart). Plain ADD COLUMN with a constant default
-- or none, so no table rewrite; the statements are idempotent. ALTER TABLE
-- still needs a brief ACCESS EXCLUSIVE lock: lock_timeout makes the PreSync
-- migration fail fast instead of queueing behind live traffic.

-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.cadence_zones
    ADD COLUMN IF NOT EXISTS basis text NOT NULL DEFAULT 'trend',
    ADD COLUMN IF NOT EXISTS trend_zone text,
    ADD COLUMN IF NOT EXISTS trend_percentile double precision,
    ADD COLUMN IF NOT EXISTS valuation_zone text,
    ADD COLUMN IF NOT EXISTS valuation_percentile double precision,
    ADD COLUMN IF NOT EXISTS valuation_detail jsonb;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.cadence_zones
    DROP COLUMN IF EXISTS valuation_detail,
    DROP COLUMN IF EXISTS valuation_percentile,
    DROP COLUMN IF EXISTS valuation_zone,
    DROP COLUMN IF EXISTS trend_percentile,
    DROP COLUMN IF EXISTS trend_zone,
    DROP COLUMN IF EXISTS basis;
