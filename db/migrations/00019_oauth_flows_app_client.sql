-- oauth_flows.app_client: which app build a sign-in started from, a key of
-- OAUTH_APP_CLIENTS. The HTTPS callback bridge returns the flow to the address
-- configured for it. NULL means the default bounce to
-- OAUTH_APP_CALLBACK_SCHEME, which is what every flow got before.
--
-- Only the key is stored, never an address: the bridge looks the address up in
-- the configuration when the provider calls back.
--
-- Goose-only (no Fluent counterpart). A nullable ADD COLUMN with no default is
-- metadata-only. Pods from before this column list the columns they read and
-- write, so they keep working during the rollout. lock_timeout makes the
-- migration fail fast instead of queueing behind live traffic.

-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.oauth_flows ADD COLUMN IF NOT EXISTS app_client text;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.oauth_flows DROP COLUMN IF EXISTS app_client;
