-- The dips list: each query covers all the caller's symbols at once.

-- name: ClosesForSymbols :many
SELECT instrument_key, date, adjusted_close FROM market_price_bars
WHERE instrument_key = ANY(sqlc.arg(symbols)::text[])
  AND date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
ORDER BY instrument_key, date;

-- name: AnchorsForSymbols :many
SELECT instrument_key, anchor_date, anchor_close FROM market_history_anchors
WHERE instrument_key = ANY(sqlc.arg(symbols)::text[]);

-- name: BarSourcesForSymbols :many
-- The newest bar of each key. One index lookup per key: a key can hold decades
-- of bars.
SELECT k.instrument_key::text AS instrument_key, b.provider, b.currency
FROM unnest(sqlc.arg(symbols)::text[]) AS k(instrument_key)
CROSS JOIN LATERAL (
    SELECT provider, currency FROM market_price_bars
    WHERE market_price_bars.instrument_key = k.instrument_key
    ORDER BY date DESC
    LIMIT 1
) b;

-- name: ProfilesForSymbols :many
-- The newest profile of each symbol that has a name or a currency.
SELECT DISTINCT ON (symbol) symbol, name, currency
FROM profile_cache
WHERE symbol = ANY(sqlc.arg(symbols)::text[])
  AND (COALESCE(name, '') <> '' OR COALESCE(currency, '') <> '')
ORDER BY symbol, COALESCE(updated_at, created_at) DESC NULLS LAST;

-- name: HoldingIDs :many
-- One row per symbol among those UserHoldingSymbols (cadence) counts: the most
-- shares, then the oldest.
SELECT DISTINCT ON (upper(s.symbol)) upper(s.symbol)::text AS symbol, s.id
FROM stocks s
JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
WHERE s.user_id = $1 AND s.shares > 0
  AND pl.mode = 'actual' AND pl.archived_at IS NULL
ORDER BY upper(s.symbol), s.shares DESC, s.created_at, s.id;
