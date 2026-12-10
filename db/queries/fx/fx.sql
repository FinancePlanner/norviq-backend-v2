-- name: RatesOnOrBefore :many
SELECT date, quote, rate::float8 AS rate
FROM fx_daily_rates
WHERE base = 'EUR' AND quote = ANY(@quotes::text[]) AND date <= @day AND date >= @from_day
ORDER BY quote, date DESC;

-- name: LatestRateDay :one
SELECT max(date) AS day FROM fx_daily_rates WHERE base = 'EUR' AND quote = @quote;

-- name: InsertECBRate :execrows
INSERT INTO fx_daily_rates (id, date, base, quote, rate)
VALUES (gen_random_uuid(), @date, 'EUR', @quote, CAST(@rate::text AS numeric))
ON CONFLICT DO NOTHING;

-- name: CurrenciesInUse :many
SELECT currency::text AS currency FROM (
    SELECT base_currency AS currency FROM portfolio_lists
    UNION
    SELECT base_currency FROM accounts
    UNION
    SELECT currency FROM quote_cache
    UNION
    SELECT currency FROM positions
    UNION
    SELECT currency FROM stocks
    UNION
    SELECT display_currency FROM users
    UNION
    SELECT currency_code FROM budget_snapshots
    UNION
    SELECT currency FROM cash_balances WHERE upper(btrim(currency)) <> 'BASE'
    UNION
    SELECT currency FROM portfolio_cash_positions
) c
WHERE currency IS NOT NULL AND currency <> ''
ORDER BY currency;

-- name: OldestSnapshotDay :one
SELECT min(captured_on) AS day FROM portfolio_value_snapshots;
