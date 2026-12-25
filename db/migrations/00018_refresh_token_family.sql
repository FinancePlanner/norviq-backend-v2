-- refresh_tokens.family_id links a rotated refresh token to the sign-in it
-- came from: the id of the first token of that sign-in. NULL means the token
-- is that first token, so its family is its own id. Logout revokes the whole
-- family, which is what ends a session whose token a concurrent refresh has
-- just replaced.
--
-- A value, not a foreign key: the hourly cleanup deletes spent tokens, the
-- first of the family included, while their successors are still live.
--
-- Goose-only (no Fluent counterpart). A nullable ADD COLUMN with no default is
-- metadata-only. Rows that exist when this runs, and rows an old pod writes
-- during the rollout, keep NULL and start a family of their own. No index:
-- family lookups go through idx_refresh_tokens_user_id. lock_timeout makes the
-- migration fail fast instead of queueing behind live traffic.

-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.refresh_tokens ADD COLUMN IF NOT EXISTS family_id uuid;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.refresh_tokens DROP COLUMN IF EXISTS family_id;
