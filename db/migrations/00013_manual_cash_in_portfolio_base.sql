-- Manual cash in the portfolio's base currency (owner decision, 2026-12-09).
--
-- Manual accounts were always created with base_currency 'USD', and the
-- ledger booked sale proceeds in a cash row labelled with that code, whatever
-- the portfolio's base currency. Those rows hold money in the portfolio's
-- base currency, so for a manual account on a portfolio whose base is not
-- USD:
--   1. a USD row with a row in the base currency on the same as_of is summed
--      into that row (the unique key (account_id, currency, as_of) forbids
--      two), and the USD row is deleted;
--   2. every other USD row is relabelled to the base currency;
--   3. the account's base_currency becomes the portfolio's.
-- Broker accounts, pilot accounts, portfolio-less manual accounts, USD-base
-- portfolios and portfolios without a three-letter base code are not touched.
--
-- Goose-only (no Fluent counterpart). Goose runs it once. Re-running it by
-- hand after new sales would relabel honest USD rows (proceeds of USD sales)
-- to the base currency.

-- +goose Up
-- +goose StatementBegin
UPDATE public.cash_balances AS t
SET balance = t.balance + u.balance, updated_at = now()
FROM public.cash_balances AS u
JOIN public.accounts AS a ON a.id = u.account_id
JOIN public.portfolio_lists AS p ON p.id = a.portfolio_id
WHERE a.broker = 'manual'
  AND upper(btrim(p.base_currency)) ~ '^[A-Z]{3}$'
  AND upper(btrim(p.base_currency)) <> 'USD'
  AND u.currency = 'USD'
  AND t.account_id = u.account_id
  AND t.currency = upper(btrim(p.base_currency))
  AND t.as_of = u.as_of;
-- +goose StatementEnd

-- +goose StatementBegin
DELETE FROM public.cash_balances AS u
USING public.accounts AS a, public.portfolio_lists AS p, public.cash_balances AS t
WHERE a.id = u.account_id
  AND p.id = a.portfolio_id
  AND a.broker = 'manual'
  AND upper(btrim(p.base_currency)) ~ '^[A-Z]{3}$'
  AND upper(btrim(p.base_currency)) <> 'USD'
  AND u.currency = 'USD'
  AND t.account_id = u.account_id
  AND t.currency = upper(btrim(p.base_currency))
  AND t.as_of = u.as_of;
-- +goose StatementEnd

-- +goose StatementBegin
UPDATE public.cash_balances AS u
SET currency = upper(btrim(p.base_currency)), updated_at = now()
FROM public.accounts AS a
JOIN public.portfolio_lists AS p ON p.id = a.portfolio_id
WHERE a.id = u.account_id
  AND a.broker = 'manual'
  AND upper(btrim(p.base_currency)) ~ '^[A-Z]{3}$'
  AND upper(btrim(p.base_currency)) <> 'USD'
  AND u.currency = 'USD';
-- +goose StatementEnd

-- +goose StatementBegin
UPDATE public.accounts AS a
SET base_currency = upper(btrim(p.base_currency)), updated_at = now()
FROM public.portfolio_lists AS p
WHERE p.id = a.portfolio_id
  AND a.broker = 'manual'
  AND upper(btrim(p.base_currency)) ~ '^[A-Z]{3}$'
  AND upper(btrim(p.base_currency)) <> 'USD'
  AND a.base_currency <> upper(btrim(p.base_currency));
-- +goose StatementEnd

-- +goose Down
-- No-op: the old USD label carried no information (every manual account got
-- it, whatever its portfolio's currency), so there is nothing to restore, and
-- merged rows cannot be split back apart.
SELECT 1;
