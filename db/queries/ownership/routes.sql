-- Who Owns?: what the routes read. One request runs its queries in one
-- snapshot. No query here returns a security code.

-- name: NewestImport :one
SELECT periods, finished_at FROM own_imports
ORDER BY id DESC LIMIT 1;

-- name: Stocks :many
SELECT * FROM own_stocks
WHERE symbol = ANY(sqlc.arg(symbols)::text[]);

-- name: MatchedSymbols :many
-- Stocks an import matched. One that is not in own_stocks has too few filers.
SELECT DISTINCT symbol::text AS symbol FROM own_securities
WHERE symbol = ANY(sqlc.arg(symbols)::text[]) AND kind IN ('common', 'adr', 'etf');

-- name: QuartersOf :many
SELECT * FROM own_stock_quarters
WHERE symbol = $1
ORDER BY period;

-- name: ChangesIn :many
SELECT symbol, change_percent, added, reduced FROM own_stock_quarters
WHERE period = $1 AND symbol = ANY(sqlc.arg(symbols)::text[]);

-- name: CompanyShares :many
-- What institutions hold of each of a company's share classes.
SELECT s.symbol, q.shares FROM own_stocks s
JOIN own_stock_quarters q ON q.symbol = s.symbol AND q.period = $1
WHERE s.cik = sqlc.arg(cik)::bigint AND s.kind = 'common'
ORDER BY s.symbol;

-- name: HoldersOf :many
-- shares has -1 where the manager reported nothing.
SELECT m.name, array_replace(h.shares, NULL, -1)::bigint[] AS shares, h.book_percent
FROM own_holders h
JOIN own_managers m ON m.id = h.manager_id
WHERE h.symbol = $1
ORDER BY h.manager_id;

-- name: LargestMoves :many
-- The largest rises (direction 1) or falls (direction -1) in the shares
-- institutions hold. A company counts once, by its most widely held stock.
SELECT c.symbol, c.name, c.change_percent, c.added, c.reduced
FROM (
    SELECT DISTINCT ON (s.cik) s.symbol, s.name, s.shares_outstanding, q.price, q.filers,
           q.change_percent, q.added, q.reduced
    FROM own_stocks s
    JOIN own_stock_quarters q ON q.symbol = s.symbol AND q.period = sqlc.arg(newest)::date
    WHERE s.kind = 'common' AND s.cik <> ALL(sqlc.arg(unequal_classes)::bigint[])
    ORDER BY s.cik, q.filers DESC, s.symbol
) c
JOIN own_stock_quarters b ON b.symbol = c.symbol AND b.period = sqlc.arg(before)::date
WHERE c.shares_outstanding * c.price >= sqlc.arg(min_value)::float8
  AND c.filers >= sqlc.arg(min_filers)::int AND b.filers >= sqlc.arg(min_filers)::int
  AND c.change_percent <> 'NaN'::float8 -- which is greater than 0 here
  AND c.change_percent * sqlc.arg(direction)::float8 > 0
ORDER BY c.change_percent * sqlc.arg(direction)::float8 DESC, c.symbol
LIMIT sqlc.arg(lim)::int;

-- name: HeldSymbols :many
-- Open positions in active, actual portfolios, as Cadence counts them.
SELECT DISTINCT s.symbol FROM stocks s
JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
WHERE s.user_id = $1 AND s.category = 'stock' AND s.shares > 0
  AND pl.mode = 'actual' AND pl.archived_at IS NULL;

-- name: WatchedSymbols :many
SELECT DISTINCT symbol FROM watchlist_items
WHERE user_id = $1 AND status NOT IN ('archived', 'exited');
