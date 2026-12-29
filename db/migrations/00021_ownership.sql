-- Who Owns?: who holds a US stock, from the SEC's 13F filings.
--
-- own_securities names the stock behind a 13F security code; kind is common,
-- adr, etf, other or unknown, and unknown codes are asked about again later.
-- own_companies holds each company's shares outstanding as reported for
-- period; dividing by split_after, a split after that period end, gives the
-- period's share units. own_stock_quarters, own_holders and own_managers
-- are the summaries an import rebuilds whole; own_imports records each run.
--
-- Goose-only (no Fluent counterpart). New tables only, so no lock on live ones.

-- +goose Up
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS public.own_securities (
    cusip      text PRIMARY KEY,
    symbol     text,
    name       text,
    kind       text CHECK (kind IN ('common', 'adr', 'etf', 'other', 'unknown')),
    cik        bigint,
    checked_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS own_securities_symbol_idx ON public.own_securities (symbol);

CREATE TABLE IF NOT EXISTS public.own_managers (
    id   text PRIMARY KEY,
    name text NOT NULL
);

CREATE TABLE IF NOT EXISTS public.own_companies (
    cik                bigint PRIMARY KEY,
    name               text,
    shares_outstanding bigint,
    shares_as_of       date,
    source_url         text,
    period             date,
    split_after        double precision NOT NULL DEFAULT 1,
    checked_at         timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS public.own_stock_quarters (
    symbol         text,
    period         date,
    shares         bigint,
    price          double precision,
    filers         integer,
    change_percent double precision,
    added          integer,
    reduced        integer,
    opened         integer,
    exited         integer,
    did_not_report integer,
    split_factor   double precision NOT NULL DEFAULT 1,
    PRIMARY KEY (symbol, period)
);

CREATE TABLE IF NOT EXISTS public.own_holders (
    symbol       text,
    manager_id   text,
    shares       bigint[] NOT NULL,
    book_percent real,
    PRIMARY KEY (symbol, manager_id)
);

CREATE TABLE IF NOT EXISTS public.own_imports (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    newest_file  text NOT NULL,
    periods      date[] NOT NULL,
    rule_version integer NOT NULL,
    finished_at  timestamptz NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS public.own_imports;
DROP TABLE IF EXISTS public.own_holders;
DROP TABLE IF EXISTS public.own_stock_quarters;
DROP TABLE IF EXISTS public.own_companies;
DROP TABLE IF EXISTS public.own_managers;
DROP TABLE IF EXISTS public.own_securities;
