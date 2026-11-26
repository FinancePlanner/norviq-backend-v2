-- name: RatesOnOrBefore :many
SELECT date, quote, rate::float8 AS rate
FROM fx_daily_rates
WHERE base = 'EUR' AND quote = ANY(@quotes::text[]) AND date <= @day AND date >= @from_day
ORDER BY quote, date DESC;

-- name: InsertECBRate :execrows
INSERT INTO fx_daily_rates (id, date, base, quote, rate)
VALUES (gen_random_uuid(), @date, 'EUR', @quote, CAST(@rate::text AS numeric))
ON CONFLICT DO NOTHING;

-- name: CurrenciesInUse :many
SELECT currency::text AS currency FROM (
    SELECT base_currency AS currency FROM portfolio_lists
    UNION
    SELECT currency FROM quote_cache
    UNION
    SELECT currency FROM positions
    UNION
    SELECT currency FROM stocks
    UNION
    SELECT display_currency FROM users
) c
WHERE currency IS NOT NULL AND currency <> ''
ORDER BY currency;

-- name: OldestSnapshotDay :one
SELECT captured_on FROM portfolio_value_snapshots ORDER BY captured_on LIMIT 1;
