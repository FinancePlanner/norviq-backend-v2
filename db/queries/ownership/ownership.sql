-- Who Owns?: stock matching and share counts.

-- name: Securities :many
SELECT * FROM own_securities
WHERE cusip = ANY(sqlc.arg(cusips)::text[]);

-- name: UpsertSecurity :exec
INSERT INTO own_securities (cusip, symbol, name, kind, cik, checked_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (cusip) DO UPDATE SET
    symbol = EXCLUDED.symbol,
    name = EXCLUDED.name,
    kind = EXCLUDED.kind,
    cik = EXCLUDED.cik,
    checked_at = EXCLUDED.checked_at;

-- name: Companies :many
SELECT * FROM own_companies
WHERE cik = ANY(sqlc.arg(ciks)::bigint[]);

-- name: UpsertCompany :exec
INSERT INTO own_companies (cik, name, shares_outstanding, shares_as_of, source_url, period, split_after, checked_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (cik) DO UPDATE SET
    name = EXCLUDED.name,
    shares_outstanding = EXCLUDED.shares_outstanding,
    shares_as_of = EXCLUDED.shares_as_of,
    source_url = EXCLUDED.source_url,
    period = EXCLUDED.period,
    split_after = EXCLUDED.split_after,
    checked_at = EXCLUDED.checked_at;
