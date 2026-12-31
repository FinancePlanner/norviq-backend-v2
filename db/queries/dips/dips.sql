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
-- The newest bar of each key within the dates of ClosesForSymbols: one index
-- lookup per key, on the yearly partitions of those dates only.
SELECT k.instrument_key::text AS instrument_key, b.provider, b.currency
FROM unnest(sqlc.arg(symbols)::text[]) AS k(instrument_key)
CROSS JOIN LATERAL (
    SELECT provider, currency FROM market_price_bars
    WHERE market_price_bars.instrument_key = k.instrument_key
      AND date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
    ORDER BY date DESC
    LIMIT 1
) b;

-- name: ProfilesForSymbols :many
-- The newest name and the newest currency of each symbol, each from whichever
-- profile has one; empty when none does.
SELECT symbol,
    COALESCE((array_agg(name ORDER BY COALESCE(updated_at, created_at) DESC NULLS LAST)
        FILTER (WHERE name <> ''))[1], '')::text AS name,
    COALESCE((array_agg(currency ORDER BY COALESCE(updated_at, created_at) DESC NULLS LAST)
        FILTER (WHERE currency <> ''))[1], '')::text AS currency
FROM profile_cache
WHERE symbol = ANY(sqlc.arg(symbols)::text[])
GROUP BY symbol;

-- name: HoldingIDs :many
-- One row per symbol among those UserHoldingSymbols (cadence) counts: the most
-- shares, then the oldest.
SELECT DISTINCT ON (upper(s.symbol)) upper(s.symbol)::text AS symbol, s.id
FROM stocks s
JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
WHERE s.user_id = $1 AND s.shares > 0
  AND pl.mode = 'actual' AND pl.archived_at IS NULL
ORDER BY upper(s.symbol), s.shares DESC, s.created_at, s.id;
