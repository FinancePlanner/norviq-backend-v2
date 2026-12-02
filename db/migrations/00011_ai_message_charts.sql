-- The chart a Q reply was sent with, so a reloaded conversation shows it again.
--
-- chart_encrypted is the AssistantChart JSON sealed like content_encrypted.
-- NULL means no chart: every user message, and every reply written before this
-- column existed.
--
-- Goose-only (no Fluent counterpart): not listed in fluent_migrations.txt.
-- Plain nullable ADD COLUMN is metadata-only; the statements are idempotent.

-- +goose Up
ALTER TABLE public.ai_messages ADD COLUMN IF NOT EXISTS chart_encrypted bytea;

-- +goose Down
ALTER TABLE public.ai_messages DROP COLUMN IF EXISTS chart_encrypted;
