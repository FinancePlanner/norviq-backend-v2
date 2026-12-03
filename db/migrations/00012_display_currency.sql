-- Display currency (ADR §5): the currency a user's cross-portfolio totals are
-- shown in. NULL means "not chosen": the API falls back to the default
-- portfolio's base currency, then the request locale, then EUR, and reports
-- which one it used (displayCurrencySource). The value is validated in the API
-- against the ECB reference-rate list plus EUR; the column carries no check so
-- a list change never needs a migration.
--
-- portfolio_value_snapshots.fx_converted marks snapshot rows written by FX
-- valuation (converted into the portfolio base currency). The backfill marks
-- rows that already carry FX facts (fx_as_of or fx_missing set, written since
-- 00009 with the flag on). A converted single-currency row has neither and
-- stays false, which only marks it as not proven converted.
--
-- Goose-only (no Fluent counterpart). Plain ADD COLUMN with a constant
-- default is metadata-only; the statements are idempotent.

-- +goose Up
ALTER TABLE public.users ADD COLUMN IF NOT EXISTS display_currency text;

ALTER TABLE public.portfolio_value_snapshots
    ADD COLUMN IF NOT EXISTS fx_converted boolean NOT NULL DEFAULT false;

-- +goose StatementBegin
UPDATE public.portfolio_value_snapshots
SET fx_converted = true
WHERE fx_as_of IS NOT NULL OR fx_missing IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE public.portfolio_value_snapshots DROP COLUMN IF EXISTS fx_converted;
ALTER TABLE public.users DROP COLUMN IF EXISTS display_currency;
