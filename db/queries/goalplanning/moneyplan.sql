-- name: GetMoneyPlanSettings :one
SELECT * FROM money_plan_settings
WHERE user_id = $1;

-- name: UpsertMoneyPlanSettings :exec
-- The upsert keeps the original created_at.
INSERT INTO money_plan_settings (
    user_id, currency, income_monthly, income_confirmed_at, spending_monthly, guess_monthly,
    extra_monthly, funding_order, first_month, created_at, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
ON CONFLICT (user_id) DO UPDATE SET
    currency = EXCLUDED.currency,
    income_monthly = EXCLUDED.income_monthly,
    income_confirmed_at = EXCLUDED.income_confirmed_at,
    spending_monthly = EXCLUDED.spending_monthly,
    guess_monthly = EXCLUDED.guess_monthly,
    extra_monthly = EXCLUDED.extra_monthly,
    funding_order = EXCLUDED.funding_order,
    first_month = EXCLUDED.first_month,
    updated_at = EXCLUDED.updated_at;

-- name: ListYearlyCosts :many
SELECT * FROM yearly_costs
WHERE user_id = $1
ORDER BY month, name, id;

-- name: CountYearlyCosts :one
SELECT count(*) FROM yearly_costs
WHERE user_id = $1;

-- name: InsertYearlyCost :exec
INSERT INTO yearly_costs (id, user_id, name, amount, currency, month, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: UpdateOwnedYearlyCost :execrows
UPDATE yearly_costs SET name = $3, amount = $4, currency = $5, month = $6, updated_at = $7
WHERE id = $1 AND user_id = $2;

-- name: DeleteOwnedYearlyCost :execrows
DELETE FROM yearly_costs
WHERE id = $1 AND user_id = $2;
