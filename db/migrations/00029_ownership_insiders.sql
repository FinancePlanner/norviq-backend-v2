-- Who Owns?: what company insiders bought and sold, from SEC Forms 4 and 5.
--
-- own_insider_filings has the filings, including those without a trade in
-- shares: they keep the daily job from asking for them again, and an amendment
-- can be about one. owners is a list of {cik, name, title, officer, director,
-- tenPercent}, in the order of cik, and never holds an address. Where the SEC's
-- quarterly file can have a title or a role beside the wrong owner, only
-- owners_from = 'filing' can be trusted: those were read from the filing.
--
-- own_insider_trades has the trades as filed, with amounts of 2 decimals or
-- more. acquired is the filing's own mark. status, role and value_ok are what
-- the rules say about a trade, and null until they were applied: such a trade
-- is not to be shown. Only one with status 'counted' belongs in a total.
--
-- own_insider_state has one row once the first load is complete. loaded_through
-- is the last day of which every filing is stored and judged. Trades of codes
-- other than P and S are kept for a shorter time.
--
-- Goose-only (no Fluent counterpart). New tables only, so no lock on live ones.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS public.own_insider_filings (
    accession         text PRIMARY KEY,
    issuer_cik        bigint NOT NULL,
    form              text NOT NULL,
    filed_on          date NOT NULL,
    original_filed_on date,
    plan_10b5_1       boolean,
    owners            jsonb NOT NULL,
    owners_from       text NOT NULL CHECK (owners_from IN ('file', 'filing'))
);
CREATE INDEX IF NOT EXISTS own_insider_filings_issuer_idx ON public.own_insider_filings (issuer_cik);
CREATE INDEX IF NOT EXISTS own_insider_filings_filed_idx ON public.own_insider_filings (filed_on);

CREATE TABLE IF NOT EXISTS public.own_insider_trades (
    accession    text,
    line         integer,
    issuer_cik   bigint NOT NULL,
    traded_on    date NOT NULL,
    code         text NOT NULL,
    security     text NOT NULL,
    shares       double precision NOT NULL,
    price        double precision,
    shares_after double precision,
    direct       boolean NOT NULL,
    acquired     boolean NOT NULL,
    status       text,
    role         text,
    value_ok     boolean,
    PRIMARY KEY (accession, line)
);
CREATE INDEX IF NOT EXISTS own_insider_trades_issuer_idx ON public.own_insider_trades (issuer_cik, traded_on);
CREATE INDEX IF NOT EXISTS own_insider_trades_counted_idx ON public.own_insider_trades (traded_on)
    WHERE status = 'counted' AND code IN ('P', 'S');

CREATE TABLE IF NOT EXISTS public.own_insider_state (
    one_row        boolean PRIMARY KEY DEFAULT true CHECK (one_row),
    loaded_from    date NOT NULL,
    loaded_through date NOT NULL,
    updated_at     timestamptz NOT NULL
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS public.own_insider_state;
DROP TABLE IF EXISTS public.own_insider_trades;
DROP TABLE IF EXISTS public.own_insider_filings;
