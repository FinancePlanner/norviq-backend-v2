# FX valuation rollout (`FX_VALUATION_ENABLED`)

Plan A of the money and currency work: ECB rates (`fx_daily_rates`), `stocks.currency`,
snapshots and the live summary convert holdings into the portfolio's base currency, and
realized P&L is converted. Everything that changes a total is behind `FX_VALUATION_ENABLED`
(`true` or `1`; default off). Owner decision numbers refer to the ADR and the plan's
"Deliberate refinement of the ADR" section:

- Q3: the owner's decision on when to flip production.
- R25: the owner accepts or rejects the two NULL-currency valuation behaviours (checks 2 and 3).

Plan B (display currency and net worth) builds on Plan A under the same flag. Totals across
portfolios are in the user's display currency (`users.display_currency`, else the default
actual portfolio's base currency, else the request's `Accept-Language` region, else `EUR`);
endpoints scoped to one portfolio stay in that portfolio's base currency. Its additions are
marked "Plan B" below.

## What changes on deploy, even with the flag off

- The `currency` label on each allocation row and each `pnl-by-symbol` row becomes the
  instrument currency (the B3 correction). Totals do not change. Clients will see the new
  labels as soon as the backend is deployed.
- One exception: a raw minor-unit quote (GBX, GBp, ZAc, ILA) keeps the base-currency label
  while the flag is off, so label and amount stay consistent.
- The response gains `fx` and `fxMissing` fields (additive).

Cash per currency (this release, migration `00013`). With the flag off, these change what
existing responses return. Everything else keeps its value:

- `TotalCashBalance` skips an account's `BASE` row when that account has any other currency
  row. `BASE` is not a currency, so it was counted beside the per-currency rows. Flag-off
  cash totals for broker cash that held both drop by that row.
- Sale proceeds on a manual account land in a cash row in the sale's own currency, with minor
  units scaled: a sale in GBX or GBp adds pounds to a `GBP` row. Before, they landed in a row
  labelled `USD` whatever the sale's currency. The sale's currency is the one the valuation
  gives the holding: its stored currency, else the currency of its latest cached quote (read
  from the quote cache, never the provider), else the portfolio's base currency (`USD` when
  that is not a three-letter code). So a holding with no stored currency whose cached quote is
  in `USD` books its proceeds in a `USD` row, even in a `EUR` portfolio.
- The same holds for pilot accounts: the sell route also books a sale on a pilot account, and
  its proceeds land in a cash row in the sale's currency beside the account's `USD` row.
- These scaled and per-currency rows also reach the readers that sum raw rows with the flag
  off, not only `TotalCashBalance`: the insights `cashBuffer` (a raw sum of every row) and
  scenario snapshot cash (a `GBP` row now converts, with the `stale_fx` fallback when it has
  no rate).
- A sale's transaction row carries the sale's currency, not the account's label.
  `GET /v1/transactions` shows the real code.
- `realizedPnl` on the portfolio summary and the P&L routes converts each new manual sale from
  that currency, through the legacy Finnhub conversion while the flag is off. On a `USD`-base
  portfolio, the sale of a holding in `EUR` (or any other currency) used to count 1:1 and now
  converts, and the first request per currency pair makes one Finnhub `/forex/rates` call. A
  row labelled with a minor unit (`GBp`, `GBX`, `ZAc`, `ILA`) counts at its major currency
  (`GBP`, `GBP`, `ZAR`, `ILS`) times 0.01, through the major currency's rate, the same scaling
  the flag-on path applies (`af9b847`; tests `TestRealizedLegacyNormalisesMinorUnits` and
  `TestRealizedPnlFlagOffNormalisesPenceSale`). A holding with no stored currency whose cached
  quote is `GBp` books its sale as `GBp`, so its proceeds and realized P&L are read as pence
  (× 0.01). If the prices were typed in pounds, both come out 100 times too small. Older sales
  keep the label they were stored with (migration `00013` does not touch transactions); test
  `TestRealizedPnlFlagOffNormalisesCachedQuotePenceSale`. Before, `GBp` was read as `GBP` and
  counted the pence amount as pounds, and `GBX` found no legacy rate and fell back 1:1. Every other
  code is unchanged, including the legacy fallback for a code with no rate: it counts 1:1 and
  logs a warning on each request (the failure is not cached, so each request makes the failing
  call again). A logged trade with no currency is labelled as described under "Logged
  trades" below, and feeds `realizedPnl` the same way.
- Currency merges never average two different stored currencies (owner decision G3; rule
  `portfolio.MergeCurrency`, `f3ebbc9`; row choice `portfolio.FirstFit`). Two rows fit when
  their stored codes are equal or either has none; the merged row keeps the code that is set
  (so a destination row with none gains the moved row's code, or the new lot's). That gained
  code is itself a stored change with the flag off: before, a merge into a row with no
  currency left it with none, so a holding valued in its quote currency can now be stored in
  another code. The comparison is exact, so `GBP` and `GBp` do not fit. Where several rows
  fit, the oldest wins (an unset row can win over an exact match). The rule covers all three
  merges: deletion, update and create.
  - Deleting a portfolio no longer averages a holding into a same-symbol holding of a
    different currency in the default portfolio. It moves as its own row, and merges into the
    oldest (by creation) same-symbol row that fits when one exists (`efaa251`; test
    `TestDeletePortfolioMergesIntoTheMatchingCurrencyRow`).
  - An update that moves or renames a holding onto a symbol the target list already holds
    merges into the oldest row (by creation) whose currency fits the one the update carries:
    the sent code, else the holding's own. With `null`, the row is chosen by the holding's own
    code, and the merged row's code clears when the two agree. When no row fits and `currency`
    is omitted or `null`, two different stored codes are a 400 "Invalid currency code." and
    nothing is written. A `currency` code that is sent is the moved holding's: when no row fits
    it, the holding moves as its own row and keeps its id (owner decision, 2026-12-13). Before,
    it relabelled the target's row and averaged both (tests
    `TestUpdateMergePicksTheMatchingCurrencyRow`, `TestUpdateMergeSentCurrencyMerges`,
    `TestUpdateSentCurrencyKeepsRowsApart`).
  - An in-place edit (same list, same symbol) of one row of a two-currency pair edits that row
    only. When no other same-symbol row of the list fits the currency the edit carries, the
    row is edited in place under the usual `currency` rules, and the response carries its own
    id. Before, such an edit was a 400 without `currency`, and with the row's own code sent it
    averaged both rows into the other one, which kept the other row's id. When another row
    does fit, the edit merges into it as before (test
    `TestInPlaceEditOfAPairRowEditsOnlyThatRow`). An explicit `null` carries no currency and
    fits every row, so on a two-currency pair it is the 400 of the merge rules (test
    `TestPairCurrencyEdgeCases`).
  - Create (`POST /v1/stocks`, bulk create and the assistant's stock creation) keeps a
    two-currency pair apart. A symbol the list already holds merges the new lot only into rows
    that fit: the oldest by buy date that fits the sent currency (none sent: the oldest), then
    each other row that fits the running merged currency. Rows that do not fit are left as
    they are. A code that fits no row is a 400 "Invalid currency code." with nothing written,
    as before. Before, create averaged every same-symbol row of the list into one, whatever its
    currency. One case that was a 400 now succeeds: with a row with no currency (older or
    newer) and a `DKK` row, a sent `SEK` merges into the row with none, which takes the lot and
    gains `SEK`, and the `DKK` row stays (tests `TestCreateKeepsATwoCurrencyPairApart`,
    `TestPairCurrencyEdgeCases`).
- Logged trades (the assistant's trade card; they change holdings and transactions, never cash)
  follow the holding's currency (owner decision, 2026-12-13; `trade_currency_test.go`):
  - A buy stores the currency it states on the holding it opens, or on a row with none. A
    currency-less buy stores none: an instrument's own code may only be the search provider's
    default, so it is never used.
  - A trade goes to the oldest row of the symbol in its own currency (`GBX` and `GBp` are one),
    else to the oldest row with none; one that states none goes to the oldest row. When the symbol is held
    only in other currencies, the trade is refused, bought or sold, with the blocking issue
    `currency_conflict`. Before, it was averaged into the oldest row or sold from it.
  - A trade that states a currency and lands on a row with none, whose cached quote is in another
    currency, gets the warning `currency_unset` and still saves (owner decision, 2026-12-13). A
    buy then sets the row to the trade's currency.
  - The transaction of a trade that states no currency takes the holding's code, else its cached
    quote's, else the portfolio's base (the sale rule). Before, it took the account's base.
    Transactions already stored are not changed.
  - The code must be one a holding may store. The card proposes pence as `GBX`; before, `GBp`
    was read as `GBP`. A `GBp` typed by hand still arrives as `GBP`, because the iOS and web
    cards uppercase the code.
- Manual accounts take their portfolio's base currency (owner decision (a): manual ledger cash
  is in the portfolio's base currency, whatever the stored `USD` label said). Migration
  `00013` relabels existing accounts. A new manual account is opened in the portfolio's base
  currency, and a legacy portfolio-less manual account adopted into a portfolio is relabelled
  to it. This changes:
  - `TradesPreview` mismatch warnings and the trade card's base currency (`baseCurrency` stays
    `""` before the first manual account exists);
  - the tax account option;
  - the last fallback for the currency of a logged trade's transaction (see "Logged trades");
  - scenario snapshot cash, which no longer gets a false `USD` to base conversion;
  - `GET /v1/portfolios/{id}/accounts`, which returns the manual account's new `baseCurrency`
    and `updatedAt` after `00013` or adoption.
- A manual cash position saved with a blank currency (`POST` and `PUT
  /v1/portfolios/{id}/cash`) is stored in the portfolio's base currency, or `USD` when
  that is not a three-letter code, and the response returns that code (owner decision, 2026-12-13). Before, it
  was stored blank. A code that is sent is stored as before.
- The IBKR gateway stores every ledger currency except `BASE` (owner decision (b): `BASE` is
  ignored whenever the account has per-currency rows). This changes flag-off cash totals and
  the insights `cashBuffer` for IBKR cash, and a ledger currency outside the old seven is now
  stored and counted.
- The ECB job is not gated by the flag. After deploy it requests every supported code (29
  besides `EUR`) on every tick, whether or not anyone uses it, and starts each window at the
  day after the latest stored rate, or ten days back if that is earlier.
- `norviq-api fx-backfill` also requests every supported code, not only the currencies in use.

Migration `00013` (`manual_cash_in_portfolio_base`) relabels, for manual accounts on a portfolio
whose base is a three-letter code other than `USD`: every `USD` cash row becomes a row in the
portfolio's base currency (when a row in the base currency already exists for the same day, the
two are summed into it and the `USD` row is deleted, because of the unique key on account,
currency and day), and the account's `base_currency` becomes the portfolio's. Broker and pilot
accounts, portfolio-less accounts, `USD`-base portfolios and portfolios without a three-letter
base code are not touched. Goose runs it once; re-running it by hand after new sales would
relabel honest `USD` rows (proceeds of `USD` sales) to the base. Its down step is a no-op: the
old `USD` label carried no information and merged rows cannot be split apart, so a rollback of
the migration does not restore it.

Plan B, with the flag off (migration `00012` runs on deploy: `users.display_currency`,
`portfolio_value_snapshots.fx_converted`):

- `/v1/dashboard` gains `currency: null` and `displayCurrencySource: null`; `fx` and
  `fxMissing` are absent. `/v1/dashboard/why-moved` gains `currency: null`. Every existing
  field keeps its value. Statistics, the reports overview, the portfolio summary and
  performance return exactly what they return today: their new fields are omitted while the
  flag is off. So do sector exposure and the planning prefill, which list what a total left
  out (`fxMissing`, `unpriced`) only with the flag on.
- The display-currency setter is live regardless of the flag: `displayCurrency` on
  `PUT /v1/users` and `PATCH /v1/onboarding` (absent leaves it, null clears it, an
  ECB-published code or `EUR` sets it, anything else is a 400). Profile responses carry
  `displayCurrency` (the stored choice), `effectiveDisplayCurrency` and
  `displayCurrencySource`. Setting it changes no total while the flag is off.
- Manual holdings: `POST /v1/stocks` and the stock update accept an optional `currency`
  (an unknown code is a 400; omitted on update keeps it, null clears it), and stock
  responses carry `currency`, the stored code (null when unset). A stock update that moves or
  renames a holding onto a same-symbol holding and sends no `currency` keeps the stored
  currency, the target's before the moved holding's; when the two differ it is a 400 and
  nothing is written (the merge rules, including create and in-place edits, are in the list
  above).
- `GET /v1/net-worth` answers 404 while the flag is off (401 when unauthenticated, checked
  first). With the flag on, an unknown `range` is a 400; absent or blank is `1y`.

## Pre-flip read-only checks (R25)

Run these against production in a read-only session. Aggregates only: no amounts, no user or
account identifiers. Record the counts in the rollout ticket.

```sql
SET default_transaction_read_only = on;

-- (1) Minor-unit codes (GBX, GBp, ZAc, ZAC, ILA) in positions.currency. Expect zero or a
--     small count. These are not copied by the 00009 backfill (R23); ZAC is listed because
--     the backfill excludes it while fx.Normalize handles only ZAc.
SELECT currency, count(*) FROM positions
WHERE currency IN ('GBX', 'GBp', 'ZAc', 'ILA', 'ZAC')
GROUP BY 1 ORDER BY 2 DESC;

-- (2) R25b: stocks with no stored currency whose latest quote is in a minor-unit code.
--     With the flag on these get price x0.01 but an unscaled cost.
--     This reads quote_cache only. quote_cache overrides market_price_bars when a live
--     quote exists, so bars matter only for symbols with no quote at all.
SELECT q.currency, count(*)
FROM stocks s
JOIN LATERAL (
  SELECT currency FROM quote_cache c WHERE upper(c.symbol) = upper(s.symbol)
  ORDER BY c.as_of DESC LIMIT 1
) q ON true
WHERE s.currency IS NULL AND q.currency IN ('GBX', 'GBp', 'ZAc', 'ILA', 'ZAC')
GROUP BY 1;

-- (3) R25a: stocks with no stored currency and no cached quote.
--     With the flag on, a holding with no quote takes its latest stored close (at most 31
--     days old; check (10) has the exact rule), and its cost is read in that close's
--     currency. With no usable close it is left out of value and cost, live (listed in
--     `unpriced`) and in snapshots (counted in `missing_symbols`) alike. Nothing is valued
--     at buy price. This counts stored quotes only, which is what snapshots read: the live
--     valuation can still get a quote for a holding counted here.
SELECT count(*)
FROM stocks s
WHERE s.currency IS NULL
  AND NOT EXISTS (SELECT 1 FROM quote_cache c WHERE upper(c.symbol) = upper(s.symbol));

-- (4) Listing mismatches: stocks.currency is set and its normalised code differs from the
--     normalised currency of the latest quote. With the flag on that quote is ignored, live
--     and in snapshots alike: the holding takes its latest stored close when that close is in
--     the holding's currency, else it is left out of value and cost (and listed in `unpriced`
--     on live responses).
SELECT count(*)
FROM stocks s
JOIN LATERAL (
  SELECT currency FROM quote_cache c WHERE upper(c.symbol) = upper(s.symbol)
  ORDER BY c.as_of DESC LIMIT 1
) q ON true
WHERE s.currency IS NOT NULL
  AND CASE s.currency WHEN 'GBX' THEN 'GBP' WHEN 'GBp' THEN 'GBP' WHEN 'ZAc' THEN 'ZAR'
                      WHEN 'ILA' THEN 'ILS' ELSE upper(btrim(s.currency)) END
   <> CASE q.currency WHEN 'GBX' THEN 'GBP' WHEN 'GBp' THEN 'GBP' WHEN 'ZAc' THEN 'ZAR'
                      WHEN 'ILA' THEN 'ILS' ELSE upper(btrim(q.currency)) END;

-- (5) Quote currency semantics for London listings: quote_cache rows by currency for
--     symbols ending in .L. The quote currency from the provider drives the flag-on rules.
SELECT currency, count(*) FROM quote_cache
WHERE symbol LIKE '%.L'
GROUP BY 1 ORDER BY 2 DESC;

-- (6) Latest stored fixing per currency, to compare with the latest TARGET business day
--     (fx_daily_rates has no fetch timestamp, so freshness is judged by date).
SELECT quote, max(date) AS latest FROM fx_daily_rates
WHERE base = 'EUR'
GROUP BY 1 ORDER BY 1;

-- Plan B checks (7)-(13). "Held" means a stock row in an actual, non-archived portfolio,
-- the set every cross-portfolio total reads.

-- (7) Non-US exchange-suffix symbols whose latest stored quote or bar currency is USD
--     (e.g. a .DE or .L listing reported in USD because the provider profile was empty).
--     US share classes (BRK.B, BF.B) are excluded. With the flag on such a holding is
--     valued as USD.
WITH held AS (
  SELECT DISTINCT upper(btrim(s.symbol)) AS symbol
  FROM stocks s JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
  WHERE pl.mode = 'actual' AND pl.archived_at IS NULL
)
SELECT substring(h.symbol FROM '\.([A-Z]{1,4})$') AS suffix, count(*)
FROM held h
LEFT JOIN LATERAL (
  SELECT currency FROM quote_cache c WHERE upper(c.symbol) = h.symbol
  ORDER BY c.as_of DESC LIMIT 1
) q ON true
LEFT JOIN LATERAL (
  SELECT currency FROM market_price_bars b WHERE b.instrument_key = h.symbol
  ORDER BY b.date DESC LIMIT 1
) b ON true
WHERE h.symbol ~ '\.[A-Z]{1,4}$'
  AND substring(h.symbol FROM '\.([A-Z]{1,4})$') NOT IN ('A', 'B')
  AND (q.currency = 'USD' OR b.currency = 'USD')
GROUP BY 1 ORDER BY 2 DESC;

-- (8) R-a: legacy cash accounts linked to no portfolio (portfolio_id NULL) whose latest
--     balance in some currency is positive. With the flag on this cash leaves every
--     cross-portfolio total (it is in today's flag-off all-portfolios summary).
SELECT count(DISTINCT a.id) AS accounts, count(DISTINCT a.user_id) AS users
FROM accounts a
JOIN LATERAL (
  SELECT DISTINCT ON (upper(cb.currency)) cb.balance
  FROM cash_balances cb WHERE cb.account_id = a.id
  ORDER BY upper(cb.currency), cb.as_of DESC
) latest ON latest.balance > 0
WHERE a.portfolio_id IS NULL;

-- (9) R-c: users whose latest budget currency differs from their display currency. Their
--     planning prefill budget amounts are converted at the flip. Run it after the flag-off
--     deploy: it reads users.display_currency, which migration 00012 adds.
--     The display currency is resolved as the API does: the stored choice, else the default
--     actual portfolio's base currency, each only when supported, else EUR. The locale step
--     needs a request, so users who would resolve by locale are counted as EUR.
--     `supported` is the list in internal/platform/fx/supported.go; update both together.
WITH supported (code) AS (
  VALUES ('EUR'), ('USD'), ('JPY'), ('CZK'), ('DKK'), ('GBP'), ('HUF'), ('PLN'), ('RON'), ('SEK'),
         ('CHF'), ('ISK'), ('NOK'), ('TRY'), ('AUD'), ('BRL'), ('CAD'), ('CNY'), ('HKD'), ('IDR'),
         ('ILS'), ('INR'), ('KRW'), ('MXN'), ('MYR'), ('NZD'), ('PHP'), ('SGD'), ('THB'), ('ZAR')
), latest_budget AS (
  SELECT DISTINCT ON (user_id) user_id, upper(btrim(currency_code)) AS budget_currency
  FROM budget_snapshots ORDER BY user_id, month_start DESC
), resolved AS (
  SELECT u.id AS user_id, coalesce(chosen.code, base.code, 'EUR') AS display_currency
  FROM users u
  LEFT JOIN supported chosen ON chosen.code = u.display_currency
  LEFT JOIN LATERAL (
    SELECT pl.base_currency FROM portfolio_lists pl
    WHERE pl.user_id = u.id AND pl.mode = 'actual' AND pl.archived_at IS NULL
    ORDER BY pl.is_default DESC, pl.created_at ASC LIMIT 1
  ) pl ON true
  LEFT JOIN supported base ON base.code = pl.base_currency
)
SELECT count(*) FROM latest_budget b JOIN resolved r USING (user_id)
WHERE b.budget_currency <> r.display_currency;

-- (10) Held symbols with no usable stored close. With the flag on and no live quote (a
--      provider outage), these are left out of every total and listed in `unpriced`; the
--      others fall back to their stored close. Only the latest bar counts, as in the API:
--      it must be at most 31 days old, positive, and in a three-letter currency code. An
--      older usable bar does not stand in for an unusable latest one.
--      Cost of an outage: each valuation then reads the stored closes of all its
--      unquoted symbols in one database query.
WITH held AS (
  SELECT DISTINCT upper(btrim(s.symbol)) AS symbol
  FROM stocks s JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
  WHERE pl.mode = 'actual' AND pl.archived_at IS NULL
)
SELECT count(*) FROM held h
LEFT JOIN LATERAL (
  SELECT b.adjusted_close, b.currency FROM market_price_bars b
  WHERE b.instrument_key = h.symbol AND b.date BETWEEN current_date - 31 AND current_date
  ORDER BY b.date DESC LIMIT 1
) latest ON true
WHERE latest.adjusted_close IS NULL
   OR latest.adjusted_close <= 0
   OR btrim(latest.currency) !~ '^[A-Za-z]{3}$';

-- (11) Held symbols by the currency of their latest stored bar. An empty code, or one that
--      is not a currency code (ISO, or a minor unit such as GBp), cannot price an unquoted
--      holding with the flag on: it is left out.
WITH held AS (
  SELECT DISTINCT upper(btrim(s.symbol)) AS symbol
  FROM stocks s JOIN portfolio_lists pl ON pl.id = s.portfolio_list_id
  WHERE pl.mode = 'actual' AND pl.archived_at IS NULL
)
SELECT coalesce(nullif(btrim(b.currency), ''), '(empty)') AS currency, count(*)
FROM held h
JOIN LATERAL (
  SELECT currency FROM market_price_bars mb WHERE mb.instrument_key = h.symbol
  ORDER BY mb.date DESC LIMIT 1
) b ON true
GROUP BY 1 ORDER BY 2 DESC;

-- (12) Cash in a currency other than its portfolio's base currency (run after deploy:
--      the rows below are the ones the flag-on valuation converts, and each currency
--      needs a rate). Same rows as the API's cash total: the latest balance per account
--      and currency, and every manual cash position. `base_code_rows` is the part of
--      `cash_rows` with the code BASE, which carries no currency. A source with no such
--      row is not listed. Counts only.
WITH latest AS (
  SELECT DISTINCT ON (cb.account_id, upper(cb.currency))
         a.user_id, a.portfolio_id, a.broker, cb.currency, cb.balance
  FROM cash_balances cb JOIN accounts a ON a.id = cb.account_id
  WHERE a.portfolio_id IS NOT NULL
  ORDER BY cb.account_id, upper(cb.currency), cb.as_of DESC
), cash AS (
  SELECT CASE WHEN l.broker = 'manual' THEN 'manual ledger account' ELSE 'broker account' END AS source,
         l.portfolio_id, l.user_id, l.currency, l.balance
  FROM latest l
  UNION ALL
  SELECT 'manual position', p.portfolio_id, NULL, p.currency, p.balance
  FROM portfolio_cash_positions p
)
SELECT c.source, count(*) AS cash_rows,
       count(*) FILTER (WHERE upper(btrim(c.currency)) = 'BASE') AS base_code_rows,
       count(DISTINCT c.portfolio_id) AS portfolios
FROM cash c JOIN portfolio_lists pl ON pl.id = c.portfolio_id
WHERE pl.mode = 'actual' AND pl.archived_at IS NULL
  AND (c.user_id IS NULL OR c.user_id = pl.user_id)
  AND c.balance > 0
  AND upper(btrim(c.currency)) <> upper(btrim(pl.base_currency))
GROUP BY 1 ORDER BY 1;

-- (12, continued) Accounts that hold only a BASE row and no other currency row. With no
--      per-currency row to prefer, the lone BASE row is counted, keyed by the configured
--      default currency, not by the broker account's real base. Counts only.
SELECT count(*) AS accounts_with_only_a_base_row
FROM accounts a
JOIN portfolio_lists pl ON pl.id = a.portfolio_id
WHERE pl.mode = 'actual' AND pl.archived_at IS NULL
  AND EXISTS (SELECT 1 FROM cash_balances cb
              WHERE cb.account_id = a.id AND upper(btrim(cb.currency)) = 'BASE')
  AND NOT EXISTS (SELECT 1 FROM cash_balances cb
                  WHERE cb.account_id = a.id AND upper(btrim(cb.currency)) <> 'BASE');

-- (13) Manual cash positions and portfolios whose currency is not a three-letter code,
--      blank included. Neither finds a rate. Expect 0 and 0. Counts only.
SELECT (SELECT count(*) FROM portfolio_cash_positions WHERE upper(btrim(currency)) !~ '^[A-Z]{3}$') AS cash_positions,
       (SELECT count(*) FROM portfolio_lists WHERE upper(btrim(base_currency)) !~ '^[A-Z]{3}$') AS portfolios;
```

Checks (2) and (3) are the owner decision R25 in the plan's "Deliberate refinement of the
ADR" section: the owner accepts or rejects those two behaviours before the flip. For (3) the
behaviour to decide on is the one above, stored close or left out. The plan's older text
(valued at buy price) no longer applies with the flag on; it still describes the live
valuation with the flag off. Check (1)
tells you how many holdings rely on a stored minor-unit code being normalised at read time.

Check (4) counts holdings whose stored currency disagrees with the provider's quote
currency. The live summary and the snapshots treat them alike, so a high count does not make
the two disagree. It means that many holdings are priced from a stored close, or are missing
from the totals when there is none in their own currency.

Check (5) feeds pre-flip step 4 below.

Plan B: check (7) is the same blind spot as step 4 for any non-US listing; review each
suffix it returns. Checks (8) and (9) size owner decisions R-a and R-c (below). Check (10)
sizes what a quote-provider outage would remove from flag-on totals; check (11) shows how
much of that comes from unusable bar currencies. Check (12) lists the cash the flag-on
valuation converts, so each of its currencies needs a rate. Run it after deploy. Before
migration `00013`, its count for manual ledger accounts is not a count of foreign cash,
because their `USD` label was a default: it is too high for a portfolio whose base is not
`USD`. After the migration, manual cash carries the portfolio's base currency and only real
foreign cash is listed. Its second statement counts accounts that hold only a `BASE` row.

### Pre-deploy check for migration 00013

Run this on staging, then on production, before the deploy that applies migration `00013`.
Read-only, counts only:

```sql
SET default_transaction_read_only = on;

-- Manual accounts whose portfolio's base currency is a three-letter code other than USD:
-- the accounts the migration relabels. `with_usd_rows` is the part that holds at least one
-- USD cash row (the rows it relabels or merges).
SELECT count(*) AS manual_accounts_non_usd_base,
       count(*) FILTER (WHERE EXISTS (
         SELECT 1 FROM cash_balances cb WHERE cb.account_id = a.id AND cb.currency = 'USD'
       )) AS with_usd_rows
FROM accounts a
JOIN portfolio_lists pl ON pl.id = a.portfolio_id
WHERE a.broker = 'manual'
  AND upper(btrim(pl.base_currency)) ~ '^[A-Z]{3}$'
  AND upper(btrim(pl.base_currency)) <> 'USD';
```

A zero means the migration changes nothing there. A non-zero count is expected to be what
the migration then relabels: confirm each such account's cash really is in the portfolio's
base currency (owner decision (a)) before the deploy, because the down step does not undo it.
Record both counts in the rollout ticket.

## Pre-flip prerequisites

Do these before the flip. Production must not be flipped until every one is done and the
read-only checks above are recorded.

1. ECB history. Load it with `norviq-api fx-backfill --from <oldest snapshot day - 7 days>`
   (optional `--to`, default today UTC; it prints `inserted=N failed=<list or none>`, exits
   non-zero if a fetch failed, and is safe to re-run). It covers every supported currency,
   the same set as the ECB job, whether or not anything uses it. The ECB job (every 6 hours)
   fetches every supported currency on each tick. Each window starts at the earlier of ten
   days back and the day after the latest stored rate, so a currency that was dropped for a
   while (a display, base or budget currency nobody used) and is chosen again fills its gap
   on the next tick without the command. A currency with no stored rate on or before the
   oldest snapshot day is fetched from a week before that day. What the tick does not heal is
   a hole in the middle of a stored series: the window starts after the latest rate, so a
   missing day with later days stored stays missing, and net-worth history lists it in
   `historyFxMissing`. Check (6) does not show such a hole either, because it reads only the
   latest date. Run `fx-backfill` once over the snapshot range at deploy to close them. The
   command is also the way to load a range ahead of a tick or to check the result. Without
   history, older days report every foreign holding as missing.
2. Unpublished currencies. ECB does not publish every currency in use (TWD is not published,
   as of 2026-11-25). Holdings in such a currency stay in `fxMissing` with the flag on. The
   job does not request them. It logs each one in use, by code only, at debug level
   (`fx_ecb_daily skipping unpublished currency`), so run one tick with debug logging to list
   them. The `fx_ecb_daily unsupported currency` line at info level now means something else:
   a currency the job did ask for, which ECB returned nothing for, and that has no stored rate.
   It is expected to be absent (see deploy step 2 below). A currency that already has rows and
   then returns none logs a Warn (`fx_ecb_daily no new fixings`, status=404 when ECB stops
   serving a currency already held); treat that as stale rates.
3. Snapshot step change and cross-screen disagreement (owner decision). Pre-flip snapshot
   rows are raw mixed-currency sums and post-flip rows are converted, so readers of
   snapshots (recaps, achievements, gamification, performance) show a jump for
   multi-currency lists. Separately, readers outside Plan A disagree with
   `/v1/portfolio/summary` once it converts. Plan B converts the dashboard, why-moved,
   statistics, the reports overview, sector exposure, the planning prefill and the
   assistant's view summary, and adds `/v1/net-worth`. Readers neither plan changed keep
   their current values: for example rebalancing and goal planning. Choose: flip
   together with Plan B, or accept both and document them.
4. Provider quote currency. The quote currency from the provider drives the flag-on rules.
   A US listing (a symbol without an exchange suffix; a share class `.A` or `.B` is one) is
   USD without asking the profile, which names the currency of the company's reports. For
   every other symbol Finnhub takes the profile's currency, and when that fetch fails it
   reports the default currency (`USD`), but a defaulted currency does not overwrite a known
   one: `quote_cache` and `market_price_bars` keep the stored currency, and new bar dates
   written with a defaulted currency inherit the instrument's stored bar currency (the
   default is used only when none is stored). The remaining exposure is such a symbol whose
   profile has never succeeded, which is stored as the default currency. The listing guard
   catches a mismatch for holdings with `stocks.currency` set and is blind only for those
   where it is NULL; check (5) alone cannot detect it. Before the flip, run check (5) for
   London listings and confirm what currency the provider reports for LSE pence quotes (GBp
   or GBX against GBP).
   After rolling out migration `00027_us_listing_currency`: the old version may write old
   labels until it stops. Once it has, count the rows of `quote_cache` and
   `market_price_bars` that match the two `WHERE` clauses of that migration, and if there
   are any, run its two `UPDATE`s once more.
5. Deploy with the flag off, confirm `fx_daily_rates` has rows for every supported currency and every currency in use,
   then flip (below).
6. Plan B: run `fx-backfill` (step 1) from the oldest snapshot day, so net-worth history and
   the all-portfolios performance series have rates for past days in every display currency.

## Plan B flip blockers

Resolve these before the production flip. Owner decisions G1 (share pages) and G3 (currency
merges) are done: see "At the flip" and the flag-off list above.

1. Resolved by this release: cash in a currency other than its portfolio's base was counted
   1:1. Cash now converts per currency with the flag on, in net worth and its `cash`
   component, the all-portfolios summary, the single-portfolio summary, daily snapshots and
   net-worth history, the insights `cashBuffer`, sector exposure and the planning prefill (the
   last two go through the shared cross-portfolio valuation). A currency with no rate is left out of
   the total and listed in `fxMissing`, never counted 1:1. The decisions behind it:
   - (a) Manual ledger accounts always carried the label `USD`, whatever the portfolio's
     base. Their cash counts as the portfolio's base currency, and migration `00013` fixes the
     label. Sale proceeds land in a row in the sale's own currency from now on.
   - (b) Broker rows with the code `BASE` are ignored whenever the account has per-currency
     rows. The IBKR gateway no longer stores them.

   Portfolio compare converts its cash too (item 2). Snapshots taken with the flag on before this
   release was deployed hold the old cash amounts (`fx_converted = true`) and a rollback does
   not rewrite them: if staging was flipped earlier, delete its snapshots with
   `portfolio_value_snapshots.fx_converted = true` after this release is deployed.
2. Resolved: portfolio compare (`GET /v1/portfolios/compare`) returned raw holdings and raw
   cash, unconverted, with the flag on or off. See "Plan B at the flip".
3. Resolved: logged trades (the assistant's trade card) stored no currency on the holding,
   averaged a buy into a row of any currency, and labelled the transaction of a trade that
   states none with the account's base, so its realized P&L counted 1:1. See "Logged trades"
   in the flag-off list above. CSV import does not go through this path: it stores no currency
   on the holding, which is then valued in its quote's, and it averages only the rows of its
   own file.
4. Owner decisions R-a and R-c (below), with the counts from checks (8) and (9) recorded
   (decision G2 is the owner's sign-off on both at the flip).
5. Resolved: a manual cash position could be saved with a blank currency, which finds no rate
   and appeared as `""` in `fxMissing`. A blank one now takes the portfolio's base currency
   (see the flag-off list above). A row stored blank before this release is not rewritten:
   check (13) counts them, and any needs its currency set before the flip. Until then, cloning
   its portfolio copies the blank code.

### Before the flip: follow-up work

Not blockers. These are known limits. Most leave something out or unlabelled, but some can
show a figure that mixes currencies: a lone IBKR `BASE` row (keyed by the configured default
currency, not the account's real base), the scenario capture 1:1 fallback (it carries a
`stale_fx` warning), the `financialHealth` cash-coverage ratio (display-currency cash over
spending in the expense domain's own currency), and two same-symbol rows of different
currencies in one list (first item below):

- Two same-symbol rows of different currencies in one list, which a portfolio deletion
  (G3) or a move that sends a currency can leave, are not separated everywhere. Valuation (`valueWith`) and the daily snapshot
  group them by symbol under the currency of whichever row the unordered query returns first,
  so the label can change from one request to the next. With the flag on, a label that
  differs from the quote currency makes the whole symbol a listing mismatch. A logged
  trade that states a currency reaches the row of that currency if there is one; one that states none takes
  the oldest row. The sell route addresses the row by id and books in that row's currency.
  Realized P&L is keyed by symbol.
- A holding with no stored currency and no cached quote, but with stored closes, is valued in
  the closes' currency (flag on), while its sale books in the portfolio's base currency (the
  fallback of the sale-currency rule above).
- Tax is outside this flag: the tax dashboard sums lots in their own currency without
  conversion, and the filing pack upper-cases the code, so `GBp` counts as pounds and
  `GBX`/`ZAc`/`ILA` find no fixing (an error). Tax lots come only from broker sync and CSV
  import.

- A cash-only list whose only cash has no rate writes no snapshot row that day. That leaves a
  gap in history, never a wrong value.
- A lone IBKR `BASE` row is keyed by the configured default currency, not by the broker
  account's real base (check (12) counts such accounts).
- Pilot accounts are labelled `USD` and their follows store `USD` capital, so pilot cash
  converts as `USD`.
- Scenario capture's `conversionRate` falls back to 1:1 with a `stale_fx` warning. This is
  older than this release and does not depend on the flag.
- The AI "Portfolio value" highlight prints no currency. Telegram `/budget` and `/expenses`
  print no currency either; expenses are not FX-valued.
- With the flag on, `financialHealth` cash coverage compares display-currency cash with
  spending in the expense domain's own currency. The ratio mixes currencies when they differ.
- A calendar row (`calendarPerformance` in statistics) with no cached quote has its stored
  closes left out of the calendar and is listed in neither `fxMissing` nor `unpriced`, as
  before. A row whose closes' currency has no rate has its closes left out and lists that
  currency in `fxMissing` when it has stored closes; those currencies appear in the
  statistics and reports overviews' `fxMissing`, never in `/v1/dashboard`. When no row has a
  usable close, the calendar's single fallback point is every row's market value, already
  converted, so such rows count there and are not listed.
- Old transactions on a relabelled manual account keep their `USD` label: `00013` and
  adoption relabel cash rows and the account, not `transactions.currency`. With the flag on,
  the realized P&L of such an old sale converts from `USD` to the base.
- IBKR gateway: one malformed entry (a non-object value under any three-letter key) makes the
  gateway return no balances for the account, and the sync, which deletes the account's cash
  before inserting, then clears that account's cash. Skip the bad key instead when this code
  is next touched.

## Steps

0. Deploy this release with the flag off, in this order:
   1. Run the pre-deploy check for migration `00013` on staging, then on production, and
      record the counts.
   2. Deploy. After one full ECB tick (the `fx_ecb_daily tick` line names the number of
      currencies it fetched), confirm zero `fx_ecb_daily unsupported currency` and zero
      `fx_ecb_daily fetch failed` log lines. An `unsupported currency` line means a supported
      code ECB did not return and that has no stored rate; a `fetch failed` line means a
      request failed outright. Find out why before the flip.
   3. Run `norviq-api fx-backfill` once over the snapshot range (prerequisite 1). The tick
      heals only a gap at the end of a series, not a hole in the middle.
   4. Run check (12), both statements, and check (13), and record the counts.
1. Infra PR: set `FX_VALUATION_ENABLED=true` on staging, after this release is deployed and
   the steps above are done. `V2_JOBS` is already `all`.
2. On staging, run check (6): for each currency in use, `max(date)` must be the latest
   TARGET business day (ECB publishes around 16:00 CET, so before that it is the previous
   one).
3. Compare `/v1/portfolio/summary` for a multi-currency staging portfolio: `totalValue`,
   `fx.asOf`, and that `fxMissing` is empty or lists only expected currencies.
   Plan B: for one staging user on the same day, `/v1/net-worth` `latest.value` equals the
   all-portfolios summary `totalValue`, and `/v1/dashboard` `totalValue` equals the
   statistics overview `totalMarketValue` and the net-worth `investments` component. All
   report the same currency (the summary names it `baseCurrency`); net worth and the
   dashboard also agree on `displayCurrencySource`.
4. Production flag flip: owner decision (ADR Q3), after the prerequisites above.
5. Watch the logs for `listing_mismatch` and for `fxMissing` after the flip.
6. Rollback: set the flag off. Totals return to today's values and the B3 labels stay.
   Snapshot rows captured while the flag was on are not rewritten. Plan B: the dashboard
   and why-moved `currency` return to null, `/v1/net-worth` returns 404, and stored
   display-currency choices are kept.

## At the flip

- Share pages (owner decision G1, `fb290c4`; route `GET /v1/public/portfolio-shares/:slug`).
  The all-portfolios share page answers 404, as an unknown slug does, because one page across
  portfolios has no single currency to weigh in. A single-portfolio share page lists in
  `fxMissing` the currencies left out of its weights for want of a rate; the field is absent
  with the flag off, when both kinds are served as before. Tests
  `TestShareAllPortfoliosHiddenWhenFlagOn` and `TestShareSingleListsFxMissing`.
  - An all-portfolios share link can still be created while the flag is on
    (`POST /v1/portfolio/share-links/:scope`), and the URL it hands out answers 404.
  - Existing all-portfolios links go dead at the flip and come back on rollback.
- Realized P&L moves from the Finnhub conversion to ECB rates. A sale with no rate is left
  out of the total and its currency appears in `fxMissing`. Expect realized totals to shift
  slightly.
- Live and snapshot valuation apply the listing guard (a quote in a different currency from
  the holding counts as no quote, so the stored close is used, else the holding is left out)
  and the minor-unit factor only while the flag is on.

### Insights cash buffer at the flip

`cashBuffer` on `/v1/dashboard/insights` changes scope at the flip, not only currency. Expect
a jump:

- Flag off: it sums every cash balance row of every account the user has, across all dates and
  all accounts.
- Flag on: it takes the latest rows of the actual, non-archived portfolios, plus manual cash
  positions (through the per-currency cash reader), floored at zero and converted into the
  display currency. That equals the net-worth `cash` component for the same day. The response
  carries `currency`, `fxMissing` and `fx`.

It also feeds `financialHealth`'s cash coverage.

### Plan B at the flip

- Portfolio compare converts (it compares cost, shares x buy price, as before). Each side's
  `totalValue` and `cashBalance` are in that portfolio's own base currency. `leftValue`,
  `rightValue` and `valueDifference` are in the left portfolio's base (owner decision,
  2026-12-13), named in the new `currency` field, and the weights are shares of each side's own
  total. A holding with no stored currency is in its cached quote's, else that of its last
  stored close (at most 31 days old), else its portfolio's base. An amount with no rate into
  the currency it is shown in is left out, its currency is listed in the new `fxMissing`, and
  its symbol is not in `holdings`. When the two bases differ and the right one has no rate, the
  right total still counts what is already in that base, and the right-hand symbols are not in
  `holdings`. With the flag off the response is unchanged and has neither field. The iOS compare screen reads neither: it
  shows the differences with no currency and leaves these symbols out without a notice.
- Cross-portfolio totals (dashboard, why-moved, statistics overview, reports overview, the
  all-portfolios summary, performance and sector exposure, the planning prefill, net worth)
  are in the display currency and come from one run: net worth `latest.value` = summary
  `totalValue` (holdings and cash), dashboard `totalValue` (holdings only) = the
  `investments` component. Net-worth `components` (`investments`, `cash`) sum to
  `latest.value` to the cent.
- Unpriced holdings (owner decision 1): live quote, else the latest stored close in the
  holding's currency, else left out and listed in `unpriced`, never buy price. A
  close-priced holding shows that close in `currentPrice`; no new field marks it.
- Statistics and reports-overview amounts carry `currency`, `fxMissing` and `unpriced`.
  The dashboard and net worth carry `currency`, `fx`, `fxMissing`, `unpriced` and
  `displayCurrencySource`; sector exposure and the planning prefill carry `fxMissing` and
  `unpriced`; why-moved carries `currency`. The two lists are absent when nothing was left
  out. A symbol in `unpriced` is missing from the total for at least one holding; another
  holding of the same symbol may still be counted.
- The statistics overview (and so the dashboard) counts only holdings in actual,
  non-archived portfolios. Today it counts every stock row of the user.
- R-a: legacy cash accounts linked to no portfolio drop out of flag-on totals (check (8)).
  Realized P&L on the all-portfolios summary and P&L routes still counts those accounts, so
  with the flag on one summary covers two sets of accounts: its cash leaves them out, its
  `realizedPnl` includes them.
- R-c: the planning prefill reports in the display currency. Its budget amounts are
  converted from the budget's currency at the same day's rates (check (9)); a budget
  currency with no rate leaves the budget out. Today the prefill is labelled with the
  latest budget's currency (`EUR` only when there is no budget) while its portfolio value
  is computed in `USD`.
- Each request to the dashboard, statistics, why-moved and the reports overview makes one
  live quote batch.
- **A newly chosen display currency already has rates after the first post-deploy ECB tick.**
  The setter makes no ECB call, but the job fetches every supported currency on each tick, so
  once that first tick has run every supported currency has rates. Only before it, a newly
  chosen currency with no stored rate leaves out everything in any other currency, `EUR`
  included, never converting it 1:1, while holdings and cash already in the new currency
  still count (they need no rate). `fxMissing` then names the new display currency beside
  the currencies left out, and a user with nothing in the new currency sees a total near
  zero until that tick.
- The assistant, Telegram and `GET /v1/reports/overview` resolve the display currency
  without the locale step: choice, then default portfolio, then `EUR`. The first two have no
  request locale; the reports overview is an HTTP route, but its source interface carries no
  `Accept-Language`. A user who resolves by locale elsewhere can see `EUR` there.
- Net-worth history (owner decision 2) includes days captured before the flip, marked
  `converted: false`. Clients draw them differently, and a converted and an unconverted
  value are never summed into one point. A partial point (a currency with no rate that
  day) lists it in the point's `fxMissing`. The top-level `fxMissing` is the latest run's;
  `historyFxMissing` covers the window. Ranges are `1m` (30 days), `3m` (90), `6m` (182),
  `1y` (365, the default) and `all`. A portfolio the user is only a member of contributes no
  snapshot history (as today).
- Performance (all portfolios) after the flip, for users with pre-flip snapshot history:
  - `sinceInception` is hidden permanently;
  - `ytd` is hidden until a year starts on a converted baseline;
  - every `changes` entry is hidden on the first post-flip day; month, week and day return
    after about 30, 7 and 1 days.

  A change is hidden when one end is converted and the other is not, or when the two ends
  have different `fxMissing`. Two unconverted ends still show their change.
  Flag-on changes include FX moves. The top-level `fxMissing` lists any gap anywhere in the
  history.
- Dashboard while disabled (owner decision 3): `currency: null`, never a label.

### Owner decisions (2026-11-26)

1. Unpriced holdings: live quote, else last close, else left out and listed (above).
2. History before the flip: included, marked `converted: false`.
3. Dashboard while disabled: `currency: null`.
4. Manual holdings: an optional `currency` field on create and update.

Deliberate refinements of the ADR, for visibility:

- Cross-portfolio totals convert each holding straight into the display currency (no pass
  through each portfolio's base).
- `/v1/net-worth` is a 404 while FX valuation is disabled.
- `components` carries `investments` and `cash` only; `other` waits for a real source.
- `portfolio_value_snapshots.fx_converted` is new. `fx_as_of` is NULL both for unconverted
  rows and for converted single-currency rows, so it cannot mark conversion.

## Post-flip cleanup

Once the flag has been on and stable, remove the legacy realized-P&L path: `FxSource` and
`realizedLegacy` (R28). They exist only so that turning the flag off restores every total.
