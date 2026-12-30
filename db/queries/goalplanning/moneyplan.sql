-- name: GetMoneyPlanSettings :one
SELECT * FROM money_plan_settings
WHERE user_id = $1;

-- name: LockMoneyPlanSettings :exec
-- Serializes the transactions that save one user's settings or close a month of
-- their plan. A lock on the row would not cover the first save, which has no row
-- yet.
SELECT pg_advisory_xact_lock(hashtext('money-plan-settings:' || sqlc.arg(user_id)::uuid::text));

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

-- name: LastClosedPlanMonth :one
SELECT month FROM money_plan_months
WHERE user_id = $1
ORDER BY month DESC
LIMIT 1;

-- name: PlanMonthIsClosed :one
SELECT EXISTS (
    SELECT 1 FROM money_plan_months
    WHERE user_id = $1 AND month = $2
);

-- name: InsertClosedPlanMonth :exec
INSERT INTO money_plan_months (
    user_id, month, transfers_done, spending_normal, yearly_costs_known, amount, currency, unallocated, closed_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
);

-- name: ListYearlyCosts :many
SELECT * FROM yearly_costs
WHERE user_id = $1
ORDER BY month, name, id;

-- name: LockYearlyCosts :exec
-- Serializes the transactions that add a yearly cost for one user, because each
-- counts the costs first.
SELECT pg_advisory_xact_lock(hashtext('yearly-costs:' || sqlc.arg(user_id)::uuid::text));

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

-- name: ListMonthlySpending :many
-- What the user spent, own share only, by month and stored pillar, from from_day
-- up to but not including before_day. month counts as year*12 + month-1. Only
-- months with an expense have rows. An amount above 1e13, far more than the plan
-- accepts, makes the sum NaN: added up, two such amounts can cancel out, or
-- overflow and fail the query.
SELECT (extract(year FROM occurred_on) * 12 + extract(month FROM occurred_on) - 1)::int AS month,
       pillar,
       sum(CASE WHEN abs(amount) > 1e13 THEN 'NaN'
                WHEN split_mode = 'shared' THEN amount * (user_share_percent / 100)
                ELSE amount END)::double precision AS spent
FROM expenses
WHERE user_id = sqlc.arg(user_id)
  AND occurred_on >= sqlc.arg(from_day)::date
  AND occurred_on < sqlc.arg(before_day)::date
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: ListPlanBudgets :many
-- Every budget of the user, oldest first.
SELECT month_start, net_salary, currency_code FROM budget_snapshots
WHERE user_id = $1
ORDER BY month_start;

-- name: GetTypicalBudget :one
-- The newest budget before before_day that somebody planned. The first expense
-- of a month creates its budget with the last salary (0 if there is none) and
-- only the items of the category Subscriptions, so next to nothing would seem
-- to be planned. A budget therefore needs a salary, and a planned item outside
-- that category and outside Future You. The pillar is compared the way
-- expenses.ParsePillar reads it: letters and digits only, in any case.
SELECT b.id, b.month_start, b.net_salary, b.currency_code FROM budget_snapshots b
WHERE b.user_id = sqlc.arg(user_id)
  AND b.month_start < sqlc.arg(before_day)::date
  AND b.net_salary > 0
  AND EXISTS (
      SELECT 1 FROM budget_plan_items i
      LEFT JOIN expense_categories c ON c.id = i.category_id
      WHERE i.snapshot_id = b.id AND i.user_id = b.user_id
        AND i.planned_amount > 0
        AND lower(regexp_replace(i.pillar, '[^A-Za-z0-9]', '', 'g')) <> 'futureyou'
        AND lower(COALESCE(c.name, '')) <> 'subscriptions'
  )
ORDER BY b.month_start DESC
LIMIT 1;

-- name: ListPlannedByPillar :many
-- What a budget plans to spend, own share only, by stored pillar. An amount
-- above 1e13 makes the sum NaN as in ListMonthlySpending.
SELECT pillar,
       sum(CASE WHEN abs(planned_amount) > 1e13 THEN 'NaN'
                WHEN split_mode = 'shared' THEN planned_amount * (user_share_percent / 100)
                ELSE planned_amount END)::double precision AS planned
FROM budget_plan_items
WHERE user_id = $1 AND snapshot_id = $2
GROUP BY pillar
ORDER BY pillar;

-- name: ListPlanContributions :many
-- The money logged to some of the user's goals, oldest first. It leaves out
-- what was recorded before a goal started counting: the goal itself has that
-- already. What was recorded before a debt's balance was last given is here,
-- because the plan needs it for the open month.
SELECT c.goal_id, c.amount, c.occurred_at,
       COALESCE(c.created_at, c.occurred_at)::timestamptz AS recorded_at
FROM financial_goal_contributions c
JOIN financial_goals g ON g.id = c.goal_id AND g.user_id = c.user_id
WHERE c.user_id = sqlc.arg(user_id) AND c.goal_id = ANY(sqlc.arg(goal_ids)::uuid[])
  AND COALESCE(c.created_at, c.occurred_at) >= COALESCE(g.counting_from, '-infinity'::timestamptz)
ORDER BY c.occurred_at, c.id;
