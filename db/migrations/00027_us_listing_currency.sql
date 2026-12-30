-- US listings are priced in dollars.
--
-- Finnhub quotes and daily prices were labelled with the currency the company
-- reports in, not the one its listing trades in. This relabels the stored rows
-- of US listings: symbols without a colon and without a dot, other than the one
-- before share class A or B. The pattern is the one marketdata.IsUSListing
-- uses. FMP bars took their label from the Finnhub one, so they are included.
-- Other providers name their own currency and are left alone.
--
-- Goose-only (no Fluent counterpart). Only the affected rows are locked;
-- lock_timeout makes the migration fail instead of waiting behind a long
-- transaction.

-- +goose Up
SET LOCAL lock_timeout = '5s';
UPDATE public.quote_cache SET currency = 'USD'
WHERE provider = 'finnhub' AND currency <> 'USD' AND symbol ~ '^[^.:]+(\.[AB])?$';
UPDATE public.market_price_bars SET currency = 'USD', updated_at = now()
WHERE provider IN ('finnhub', 'fmp') AND currency <> 'USD' AND instrument_key ~ '^[^.:]+(\.[AB])?$';

-- +goose Down
-- Nothing to undo: the old labels were wrong and are not kept.
SELECT 1;
