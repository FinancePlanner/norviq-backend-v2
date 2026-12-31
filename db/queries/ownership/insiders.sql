-- Who Owns?: the import of insider trades.

-- name: InsiderState :one
SELECT loaded_from, loaded_through FROM own_insider_state;

-- name: StartInsiderState :exec
INSERT INTO own_insider_state (loaded_from, loaded_through, updated_at)
VALUES ($1, $2, $3);

-- name: MoveInsiderState :exec
UPDATE own_insider_state
SET loaded_through = GREATEST(loaded_through, sqlc.arg(done)::date), updated_at = sqlc.arg(now);

-- name: AddInsiderFiling :execrows
INSERT INTO own_insider_filings (accession, issuer_cik, form, filed_on, original_filed_on, plan_10b5_1, owners, owners_from)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (accession) DO NOTHING;

-- name: StoredInsiderFilings :many
SELECT accession FROM own_insider_filings
WHERE accession = ANY(sqlc.arg(accessions)::text[]);

-- name: JointFilingsFromFile :many
-- Filings with a trade whose several owners were not read from the filing.
SELECT accession, issuer_cik, owners FROM own_insider_filings f
WHERE owners_from = 'file' AND jsonb_array_length(owners) > 1
  AND EXISTS (SELECT 1 FROM own_insider_trades t WHERE t.accession = f.accession)
ORDER BY accession;

-- name: SetInsiderOwners :exec
UPDATE own_insider_filings SET owners = $2, owners_from = $3
WHERE accession = $1;

-- name: InsiderIssuers :many
SELECT DISTINCT issuer_cik FROM own_insider_filings
ORDER BY issuer_cik;

-- name: InsiderIssuersOf :many
SELECT DISTINCT issuer_cik FROM own_insider_filings
WHERE accession = ANY(sqlc.arg(accessions)::text[])
ORDER BY issuer_cik;

-- name: UnsettledInsiderIssuers :many
SELECT DISTINCT issuer_cik FROM own_insider_trades
WHERE status IS NULL
ORDER BY issuer_cik;

-- name: InsiderFilingsOf :many
SELECT * FROM own_insider_filings
WHERE issuer_cik = ANY(sqlc.arg(issuers)::bigint[]);

-- name: InsiderTradesOf :many
SELECT * FROM own_insider_trades
WHERE issuer_cik = ANY(sqlc.arg(issuers)::bigint[])
ORDER BY accession, line;

-- name: InsiderPricesOf :many
-- The price at each quarter end of every listed class of the companies.
SELECT s.cik::bigint AS cik, q.period, q.price::float8 AS price
FROM own_stocks s
JOIN own_stock_quarters q ON q.symbol = s.symbol
WHERE s.cik = ANY(sqlc.arg(issuers)::bigint[]) AND q.price IS NOT NULL;

-- name: SetInsiderVerdicts :exec
UPDATE own_insider_trades t
SET status = v.status, role = v.role, value_ok = v.value_ok
FROM (
    SELECT unnest(sqlc.arg(accessions)::text[]) AS accession, unnest(sqlc.arg(lines)::int[]) AS line,
           unnest(sqlc.arg(statuses)::text[]) AS status, unnest(sqlc.arg(roles)::text[]) AS role,
           unnest(sqlc.arg(values_ok)::boolean[]) AS value_ok
) v
WHERE t.accession = v.accession AND t.line = v.line;

-- name: TrimInsiderTrades :execrows
-- Deletes the trades of other codes before a day. The rules must say the same
-- about those that are left. So it keeps the trades of an amendment and of every
-- filing an amendment can be about, whose rows are compared, and the trades
-- equal to one of those, which may be the same trade.
WITH kept AS (
    SELECT f.accession FROM own_insider_filings f
    WHERE f.form LIKE '%/A' OR EXISTS (
        SELECT 1 FROM own_insider_filings a
        WHERE a.issuer_cik = f.issuer_cik AND a.original_filed_on = f.filed_on
    )
)
DELETE FROM own_insider_trades t
WHERE t.traded_on < sqlc.arg(before)::date AND t.code NOT IN ('P', 'S')
  AND NOT EXISTS (SELECT 1 FROM kept k WHERE k.accession = t.accession)
  AND NOT EXISTS (
      SELECT 1 FROM own_insider_trades r JOIN kept k ON k.accession = r.accession
      WHERE r.issuer_cik = t.issuer_cik AND r.traded_on = t.traded_on AND r.code = t.code AND r.acquired = t.acquired
        AND round(r.shares::numeric, 2) = round(t.shares::numeric, 2)
        AND round(r.price::numeric, 2) = round(t.price::numeric, 2)
        AND round(r.shares_after::numeric, 2) = round(t.shares_after::numeric, 2)
  );

-- name: TrimInsiderFilings :execrows
-- Deletes the filings before a day that have no trades, or none left.
DELETE FROM own_insider_filings f
WHERE f.filed_on < sqlc.arg(before)::date AND f.form NOT LIKE '%/A'
  AND NOT EXISTS (SELECT 1 FROM own_insider_trades t WHERE t.accession = f.accession)
  AND NOT EXISTS (
      SELECT 1 FROM own_insider_filings a
      WHERE a.issuer_cik = f.issuer_cik AND a.original_filed_on = f.filed_on
  );
