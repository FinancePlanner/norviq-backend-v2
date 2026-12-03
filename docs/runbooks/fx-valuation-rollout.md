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
  responses carry `currency`, the stored code (null when unset). A stock update that merges
  two holdings of the same symbol and sends no `currency` keeps the first stored currency,
  the target's first; when the two differ it is a new 400 and nothing is written.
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

-- Plan B checks (7)-(12). "Held" means a stock row in an actual, non-archived portfolio,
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
--      Cost of an outage: each request then runs one database query per unquoted symbol
--      per portfolio, one after another.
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

-- (12) Flip blocker 1: positive cash rows whose currency is not their portfolio's base
--      currency. Every flag-on total that includes cash counts these 1:1 as the base
--      currency. Same rows as the API's cash total: the latest balance per account and
--      currency, and every manual cash position. `base_code_rows` is the part of `cash_rows`
--      with the code BASE, which carries no currency. A source with no such row is not listed.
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
much of that comes from unusable bar currencies. Check (12) sizes flip blocker 1. Its count
for manual ledger accounts is not a count of foreign cash, because their `USD` label is a
default (decision (a) there). It can be too high for a portfolio whose base is not `USD`, and
it misses foreign trades booked in a portfolio whose base is `USD`.

## Pre-flip prerequisites

Do these before the flip. Production must not be flipped until every one is done and the
read-only checks above are recorded.

1. ECB history. Load it with `norviq-api fx-backfill --from <oldest snapshot day - 7 days>`
   (optional `--to`, default today UTC; it prints `inserted=N failed=<list or none>`, exits non-zero if a fetch failed, and is safe to re-run). The
   ECB job (every 6 hours) also extends itself, in one case only: a currency with no stored
   rate on or before the oldest snapshot day is fetched from a week before that day on the
   next tick, so a currency used for the first time fills in without the command. A currency
   with any stored rate on or before that day gets only the last 10 days. So one that was
   dropped (a display, base or budget currency nobody used for a while) and is chosen again
   later keeps a gap for the days between, and net-worth history lists it in
   `historyFxMissing`, until `fx-backfill` runs from before the gap. Check (6) does not show
   such a gap, because it reads only the latest date. The command is also the way to load a
   range ahead of a tick or to check the result. Without history, older days report every
   foreign holding as missing.
2. Unsupported currencies. ECB does not publish every currency in use (TWD is not published,
   as of 2026-11-25). Holdings in such a currency stay in `fxMissing` with the flag on. List
   the currencies from the `unsupported currency` log line of the fxrates job, by code only.
   A currency that already has rows and then returns none logs a Warn
   (`fx_ecb_daily no new fixings`, status=404 when ECB stops serving a currency already
   held); treat that as stale rates.
3. Snapshot step change and cross-screen disagreement (owner decision). Pre-flip snapshot
   rows are raw mixed-currency sums and post-flip rows are converted, so readers of
   snapshots (recaps, achievements, gamification, performance) show a jump for
   multi-currency lists. Separately, readers outside Plan A disagree with
   `/v1/portfolio/summary` once it converts. Plan B converts the dashboard, why-moved,
   statistics, the reports overview, sector exposure, the planning prefill and the
   assistant's view summary, and adds `/v1/net-worth`. Readers neither plan changed keep
   their current values: for example rebalancing, goal planning, and `cashBuffer` on
   `/v1/dashboard/insights`, which stays a raw sum of cash balances across currencies (and
   feeds that response's financial-health score) beside a converted dashboard. Choose: flip
   together with Plan B, or accept both and document them.
4. Provider quote currency. The quote currency from the provider drives the flag-on rules.
   When Finnhub's profile fetch fails it reports the default currency (`USD`), but a
   defaulted currency no longer overwrites a known one: `quote_cache` and
   `market_price_bars` keep the stored currency, and new bar dates written with a defaulted currency inherit the instrument's stored bar
   currency (the default is used only when none is stored). The remaining exposure is a
   symbol whose profile has never succeeded, which is stored as the default currency. The
   listing guard catches a mismatch for holdings with `stocks.currency` set and is blind
   only for those where it is NULL; check (5) alone cannot detect it. Production
   had 0 London listings on 2026-11-25. Before the flip, for UK users, run check (5) and
   confirm what currency the provider reports for LSE pence quotes (GBp or GBX against GBP).
5. Deploy with the flag off, confirm `fx_daily_rates` has rows for every currency in use,
   then flip (below).
6. Plan B: run `fx-backfill` (step 1) from the oldest snapshot day, so net-worth history and
   the all-portfolios performance series have rates for past days in every display currency.

## Plan B flip blockers

Resolve these before the production flip:

1. Cash in a currency other than its portfolio's base is counted 1:1. The API adds a
   portfolio's cash balances whatever their currency, and flag-on valuation then treats the
   sum as an amount in the portfolio's base currency. A missing rate is not reported either:
   the cash's own currency never reaches `fxMissing`. This affects every flag-on total that
   includes cash (net worth and its `cash` component, the all-portfolios summary, sector
   exposure, the planning prefill), the single-portfolio summary, and the daily snapshots.
   With the flag off the same 1:1 sum exists today, but nothing calls it converted.
   Snapshots taken with the flag on store that cash as converted (`fx_converted = true`),
   and a rollback does not rewrite them, so history keeps the wrong amounts. Check (12)
   counts the rows.

   The fix is to read cash per currency and convert each one. It needs two decisions first,
   because two sources have labels that cannot be converted as they stand:
   - (a) Manual ledger accounts. They are always created with the currency `USD`, whatever
     the portfolio's base, and each sale of a holding adds its proceeds there, whatever
     currency the sale was in (logged trades do not change this cash). The label is a
     default, not evidence of the currency: a EUR
     sale in a EUR portfolio sits in a row labelled `USD`, and converting it would make a
     right number wrong. Decide which currency this cash is in (for example the portfolio's
     base).
   - (b) Broker rows with the code `BASE`. The IBKR gateway sync stores the ledger's `BASE`
     line beside the per-currency lines. `BASE` is not a currency: the amount is in the
     broker account's own base. The API adds it to the per-currency rows, so this cash looks
     counted twice, with the flag off too. This was read in the code and not checked
     against a real ledger. Decide whether to drop the row, or to use it instead of the
     per-currency rows.

   Keep the flag off in staging too until this is fixed. If staging is flipped earlier,
   plan to delete the snapshots it took with the flag on
   (`portfolio_value_snapshots.fx_converted = true`) once the fix is deployed.
2. The all-portfolios public share page (`internal/features/sharing/feature.go`, the
   all-portfolios summary and performance it renders) still values in USD with the flag on.
   No Plan B task converts it. With the flag on it disagrees with the owner's own summary.
   Convert it, or decide to hide it.
3. Owner decisions R-a and R-c (below) are recorded, with the counts from checks (8) and (9).

### Before the flip: follow-up work

Code changes still open, none of them in this release:

- Convert cash per currency (blocker 1), after decisions (a) and (b).
- Fetch every supported currency on each ECB tick. It closes the gap in prerequisite 1, and
  a newly chosen display currency then has a rate at once. It also covers currencies the job
  does not look for today: those of stored closes with no cached quote, and a portfolio's
  old base currency on its past snapshots.
- Telegram prints the converted total with no currency. Print the code.
- `cashBuffer` on `/v1/dashboard/insights` is a raw sum across currencies. Convert it with
  the per-currency cash.
- Batch the stored-close lookup (`LastCloses`). It runs one query per unquoted symbol per
  portfolio, one after another, and the public share endpoint, which needs no sign-in,
  reaches it too. A quote outage multiplies the queries.
- Calendar rows (`calendarPerformance` in statistics) with no cached quote or no rate are left
  out and not listed. Add their currency to `fxMissing`, or document it.
- An error looking up the display currency fails the assistant's whole view summary. Fall
  back, as its dataset errors do.
- Extend the test that compares the totals across endpoints
  (`TestOneNumberAcrossEndpoints`) with cash in a currency other than the portfolio's base,
  and with an unpriced holding.

## Steps

1. Infra PR: set `FX_VALUATION_ENABLED=true` on staging, after flip blocker 1 is fixed (or
   with a plan to delete staging's converted snapshots). `V2_JOBS` is already `all`.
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

- Realized P&L moves from the Finnhub conversion to ECB rates. A sale with no rate is left
  out of the total and its currency appears in `fxMissing`. Expect realized totals to shift
  slightly.
- Live and snapshot valuation apply the listing guard (a quote in a different currency from
  the holding counts as no quote, so the stored close is used, else the holding is left out)
  and the minor-unit factor only while the flag is on.

### Plan B at the flip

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
- **A newly chosen display currency can show a total near zero.** The setter makes no ECB
  call, so a currency the daily ECB job has not fetched yet has no rate until the next tick.
  Until then, holdings and cash already in that currency still count (they need no rate),
  and everything in any other currency, `EUR` included, is left out, never converted 1:1.
  `fxMissing` names the new display currency beside the currencies left out. A user with
  nothing in the new currency sees a total of zero. The next successful tick corrects it.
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
