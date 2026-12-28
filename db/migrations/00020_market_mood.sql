-- Market mood: a 0-100 fear and greed score for US stocks, one per session.
--
-- market_mood_daily holds the readings. source names who computed a score
-- ('norviq' is ours), so a second source can be added without its numbers ever
-- being compared with ours. market_mood_alerts records each band the market
-- settled into, whether or not a push went out: it is the state the next alert
-- is judged against, and its key makes an alert at most once. pushed_at is
-- null for an alert nobody was sent.
--
-- Versions 00018 and 00019 belong to the refresh token and OAuth migrations
-- (PRs 88 and 90), which must be applied first: goose does not run a version
-- below the newest applied one. If this merges first, renumber.
--
-- Goose-only (no Fluent counterpart). New tables only, so no lock on live ones
-- beyond the foreign key to users.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS public.market_mood_daily (
    source       text NOT NULL,
    session_date date NOT NULL,
    score        integer NOT NULL CHECK (score BETWEEN 0 AND 100),
    band         text NOT NULL,
    components   jsonb NOT NULL,
    rule_version integer NOT NULL,
    computed_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, session_date)
);

CREATE TABLE IF NOT EXISTS public.market_mood_alerts (
    source       text NOT NULL,
    session_date date NOT NULL,
    band         text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    pushed_at    timestamptz,
    PRIMARY KEY (source, session_date)
);

CREATE TABLE IF NOT EXISTS public.market_mood_notification_preferences (
    user_id    uuid PRIMARY KEY REFERENCES public.users(id) ON DELETE CASCADE,
    enabled    boolean NOT NULL,
    language   text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS public.market_mood_notification_preferences;
DROP TABLE IF EXISTS public.market_mood_alerts;
DROP TABLE IF EXISTS public.market_mood_daily;
