-- Who Owns?: stock matching, share counts and the import.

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
INSERT INTO own_companies (cik, name, shares_outstanding, shares_as_of, source_url, period, split_after, split_in_quarter, checked_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (cik) DO UPDATE SET
    name = EXCLUDED.name,
    shares_outstanding = EXCLUDED.shares_outstanding,
    shares_as_of = EXCLUDED.shares_as_of,
    source_url = EXCLUDED.source_url,
    period = EXCLUDED.period,
    split_after = EXCLUDED.split_after,
    split_in_quarter = EXCLUDED.split_in_quarter,
    checked_at = EXCLUDED.checked_at;

-- name: LastImport :one
SELECT newest_file, periods, rule_version, complete FROM own_imports
ORDER BY id DESC LIMIT 1;

-- name: AddImport :exec
INSERT INTO own_imports (newest_file, periods, rule_version, complete, finished_at)
VALUES ($1, $2, $3, $4, $5);

-- name: ClearStocks :exec
DELETE FROM own_stocks;

-- name: ClearStockQuarters :exec
DELETE FROM own_stock_quarters;

-- name: ClearHolders :exec
DELETE FROM own_holders;

-- name: ClearManagers :exec
DELETE FROM own_managers;
