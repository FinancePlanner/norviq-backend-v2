-- Market mood: the job writes readings and alerts, the routes read them.

-- name: UpsertMoodReading :exec
-- A published reading stays as it was: only a newer rule version rewrites it, so
-- an old pod still running during a rollout does not undo the new one.
INSERT INTO market_mood_daily (source, session_date, score, band, components, rule_version)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (source, session_date) DO UPDATE SET
    score = EXCLUDED.score,
    band = EXCLUDED.band,
    components = EXCLUDED.components,
    rule_version = EXCLUDED.rule_version,
    computed_at = now()
WHERE market_mood_daily.rule_version < EXCLUDED.rule_version;

-- name: MoodReadingExists :one
SELECT EXISTS (
    SELECT 1 FROM market_mood_daily
    WHERE source = $1 AND session_date = $2 AND rule_version >= $3
);

-- name: MoodReadings :many
SELECT * FROM market_mood_daily
WHERE source = $1 AND session_date >= sqlc.arg(from_date)::date
ORDER BY session_date ASC;

-- name: LatestMoodAlert :many
-- Zero rows: no alert was ever recorded for the source.
SELECT * FROM market_mood_alerts
WHERE source = $1
ORDER BY session_date DESC
LIMIT 1;

-- name: InsertMoodAlert :execrows
-- One row affected means this caller recorded the alert and may send it.
INSERT INTO market_mood_alerts (source, session_date, band)
VALUES ($1, $2, $3)
ON CONFLICT (source, session_date) DO NOTHING;

-- name: MarkMoodAlertPushed :exec
UPDATE market_mood_alerts SET pushed_at = now()
WHERE source = $1 AND session_date = $2;

-- name: GetMoodPreference :one
SELECT * FROM market_mood_notification_preferences
WHERE user_id = $1;

-- name: UpsertMoodPreference :exec
INSERT INTO market_mood_notification_preferences (user_id, enabled, language)
VALUES ($1, $2, $3)
ON CONFLICT (user_id) DO UPDATE SET
    enabled = EXCLUDED.enabled,
    language = EXCLUDED.language,
    updated_at = now();

-- name: MoodSubscribers :many
SELECT user_id FROM market_mood_notification_preferences
WHERE enabled AND language = $1;
