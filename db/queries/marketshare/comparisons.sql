-- Public comparisons: a signed-in request writes one, the public page reads
-- it, the job keeps it current.

-- name: SaveComparison :exec
-- Never replaces a newer day, nor closing prices with earlier ones. On the same
-- day prices a few minutes newer are no news, so a repeated request writes
-- nothing. Only closing prices that are news end a run of failures.
INSERT INTO market_comparisons AS m (symbols, figures, priced_on, final, updated_at)
VALUES ($1, $2, sqlc.arg(priced_on)::date, sqlc.arg(final)::boolean, sqlc.arg(now)::timestamptz)
ON CONFLICT (symbols) DO UPDATE SET
    figures = EXCLUDED.figures,
    priced_on = EXCLUDED.priced_on,
    final = EXCLUDED.final,
    updated_at = EXCLUDED.updated_at,
    failures = CASE WHEN EXCLUDED.final AND (m.priced_on < EXCLUDED.priced_on OR NOT m.final) THEN 0 ELSE m.failures END
WHERE m.priced_on < EXCLUDED.priced_on
   OR (m.priced_on = EXCLUDED.priced_on AND (
        (EXCLUDED.final AND NOT m.final)
        OR (EXCLUDED.final = m.final AND m.updated_at < EXCLUDED.updated_at - interval '5 minutes')));

-- name: GetComparison :one
SELECT figures FROM market_comparisons WHERE symbols = $1;

-- name: MarkComparisonViewed :exec
UPDATE market_comparisons SET viewed_on = sqlc.arg(today)::date
WHERE symbols = $1 AND (viewed_on IS NULL OR viewed_on < sqlc.arg(today)::date);

-- name: TakeStaleComparison :many
-- The comparison to read again next, counted as a failure until its closing
-- prices are saved; zero rows: none is due. The one tried longest ago comes
-- first, so that those that keep failing hold nobody up, and each failure
-- doubles the wait: 1, 2, 4, 8, 16, then 24 hours.
UPDATE market_comparisons SET tried_at = sqlc.arg(now)::timestamptz, failures = failures + 1
WHERE symbols = (
    SELECT c.symbols FROM market_comparisons c
    WHERE c.viewed_on >= sqlc.arg(viewed_since)::date
      AND (c.priced_on < sqlc.arg(session)::date OR (c.priced_on = sqlc.arg(session)::date AND NOT c.final))
      AND (c.failures = 0 OR c.tried_at IS NULL
           OR c.tried_at <= sqlc.arg(now)::timestamptz - make_interval(hours => least(24, (2 ^ least(c.failures - 1, 5))::int)))
    ORDER BY c.tried_at NULLS FIRST, c.viewed_on DESC, c.symbols
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING symbols;
