-- Cadence: what the provider calls each symbol (Yahoo's instrumentType:
-- EQUITY, ETF, MUTUALFUND, INDEX, ...). The zones job reads it to keep funds
-- on the price-trend lens. It replaces the old test of any user's own
-- category tag, where one user's mislabel changed the lens for everyone.
-- checked_at is when Yahoo last answered; the job asks again after 30 days.
--
-- Goose-only (no Fluent counterpart). A new table, so no lock on live ones.

-- +goose Up
CREATE TABLE IF NOT EXISTS public.cadence_instrument_types (
    symbol          text PRIMARY KEY,
    instrument_type text NOT NULL,
    checked_at      timestamptz NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS public.cadence_instrument_types;
