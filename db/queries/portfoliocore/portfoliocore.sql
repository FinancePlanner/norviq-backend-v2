-- Shared portfolio plumbing (internal/platform/portfolios): access checks,
-- default-list resolution, pilot-follow guard, cash and manual accounts.

-- name: GetPortfolioList :one
SELECT * FROM portfolio_lists WHERE id = $1;

-- name: GetOwnedPortfolioList :one
SELECT * FROM portfolio_lists WHERE id = $1 AND user_id = $2 LIMIT 1;

-- name: ActiveMembershipRole :many
SELECT role FROM portfolio_memberships
WHERE portfolio_id = $1 AND user_id = $2 AND status = 'active'
LIMIT 1;

-- name: CountPilotFollowsForPortfolioList :one
SELECT count(*) FROM pilot_follows WHERE portfolio_list_id = $1;

-- name: DefaultPortfolioList :many
SELECT * FROM portfolio_lists WHERE user_id = $1 AND is_default = true LIMIT 1;

-- name: SetPortfolioListDefault :exec
UPDATE portfolio_lists SET is_default = $2, updated_at = $3 WHERE id = $1;

-- name: FollowedPortfolioListIDs :many
SELECT portfolio_list_id FROM pilot_follows
WHERE user_id = $1 AND portfolio_list_id IS NOT NULL;

-- name: OldestPortfolioListExcluding :many
SELECT * FROM portfolio_lists
WHERE user_id = $1 AND NOT (id = ANY(sqlc.arg(excluded)::uuid[]))
ORDER BY created_at ASC
LIMIT 1;

-- name: PortfolioListNames :many
SELECT name FROM portfolio_lists WHERE user_id = $1;

-- name: InsertPortfolioList :one
INSERT INTO portfolio_lists (
    id, user_id, name, is_default, purpose, ownership, mode, base_currency,
    source_portfolio_id, cloned_at, archived_at, created_at, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12
)
RETURNING *;

-- name: ActualPortfolioListIDs :many
SELECT id FROM portfolio_lists
WHERE user_id = $1 AND mode = 'actual' AND archived_at IS NULL;

-- name: AccountIDsForUser :many
SELECT id FROM accounts WHERE user_id = $1;

-- name: AccountIDsForUserPortfolio :many
SELECT id FROM accounts WHERE user_id = $1 AND portfolio_id = $2;

-- name: CashBalancesForAccounts :many
SELECT * FROM cash_balances WHERE account_id = ANY(sqlc.arg(account_ids)::uuid[]);

-- name: PortfolioCashPositionBalances :many
SELECT balance FROM portfolio_cash_positions WHERE portfolio_id = $1;

-- name: PortfolioCashPositionsByCurrency :many
SELECT currency, balance FROM portfolio_cash_positions WHERE portfolio_id = $1;

-- name: AccountBaseCurrencies :many
SELECT id, base_currency FROM accounts WHERE id = ANY(sqlc.arg(account_ids)::uuid[]);

-- name: AccountByUserPortfolioBroker :many
SELECT * FROM accounts
WHERE user_id = $1 AND portfolio_id = $2 AND broker = $3
LIMIT 1;

-- name: LegacyAccountByUserBroker :many
SELECT * FROM accounts
WHERE user_id = $1 AND portfolio_id IS NULL AND broker = $2
LIMIT 1;

-- name: SetAccountPortfolio :one
UPDATE accounts SET portfolio_id = $2, updated_at = $3 WHERE id = $1
RETURNING *;

-- name: CountAccountsByBrokerExternalID :one
SELECT count(*) FROM accounts WHERE broker = $1 AND external_id = $2;

-- name: InsertAccount :one
INSERT INTO accounts (
    id, user_id, external_id, broker, display_name, base_currency,
    portfolio_id, created_at, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $8
)
RETURNING *;

-- name: DeleteStocksInListBySource :exec
DELETE FROM stocks WHERE portfolio_list_id = $1 AND source_provider = $2;

-- name: AccountIDsForPortfolioBroker :many
SELECT id FROM accounts WHERE portfolio_id = $1 AND broker = $2;

-- name: DeleteCashBalancesForAccountID :exec
DELETE FROM cash_balances WHERE account_id = $1;

-- name: DeleteTransactionsForAccountID :exec
DELETE FROM transactions WHERE account_id = $1;

-- name: DeleteAccountByID :exec
DELETE FROM accounts WHERE id = $1;

-- Relabelling an adopted legacy manual account's USD cash to the portfolio's
-- base: the same three steps, in the same order, as migration 00013 runs for
-- manual accounts that already had a portfolio.

-- name: MergeManualUSDCashIntoBase :exec
UPDATE cash_balances AS t
SET balance = t.balance + u.balance, updated_at = sqlc.arg(now)
FROM cash_balances AS u
WHERE u.account_id = sqlc.arg(account_id)
  AND u.currency = 'USD'
  AND t.account_id = u.account_id
  AND t.currency = sqlc.arg(base)::text
  AND t.as_of = u.as_of;

-- name: DeleteMergedManualUSDCash :exec
DELETE FROM cash_balances AS u
USING cash_balances AS t
WHERE u.account_id = sqlc.arg(account_id)
  AND u.currency = 'USD'
  AND t.account_id = u.account_id
  AND t.currency = sqlc.arg(base)::text
  AND t.as_of = u.as_of;

-- name: RelabelManualUSDCash :exec
UPDATE cash_balances SET currency = sqlc.arg(base)::text, updated_at = sqlc.arg(now)
WHERE account_id = sqlc.arg(account_id) AND currency = 'USD';

-- name: SetAccountBaseCurrency :one
UPDATE accounts SET base_currency = $2, updated_at = $3 WHERE id = $1
RETURNING *;
