-- Public comparisons: a signed-in request writes one, the public page reads
-- it, the job keeps it current.

-- name: SaveComparison :exec
-- Prices a few minutes newer are no news: a repeated request writes nothing.
INSERT INTO market_comparisons (symbols, figures, priced_on, updated_at)
VALUES ($1, $2, sqlc.arg(priced_on)::date, sqlc.arg(now)::timestamptz)
ON CONFLICT (symbols) DO UPDATE SET
    figures = EXCLUDED.figures,
    priced_on = EXCLUDED.priced_on,
    updated_at = EXCLUDED.updated_at
WHERE market_comparisons.updated_at < EXCLUDED.updated_at - interval '5 minutes';

-- name: GetComparison :one
SELECT figures, updated_at FROM market_comparisons WHERE symbols = $1;

-- name: MarkComparisonViewed :exec
UPDATE market_comparisons SET viewed_on = sqlc.arg(today)::date
WHERE symbols = $1 AND (viewed_on IS NULL OR viewed_on < sqlc.arg(today)::date);

-- name: TakeStaleComparison :many
-- The comparison to read again next, marked as tried; zero rows: none is due.
UPDATE market_comparisons SET tried_at = sqlc.arg(now)::timestamptz
WHERE symbols = (
    SELECT c.symbols FROM market_comparisons c
    WHERE c.viewed_on >= sqlc.arg(viewed_since)::date
      AND c.priced_on < sqlc.arg(session)::date
      AND (c.tried_at IS NULL OR c.tried_at < sqlc.arg(tried_before)::timestamptz)
    ORDER BY c.viewed_on DESC, c.priced_on, c.symbols
    LIMIT 1
)
RETURNING symbols;
