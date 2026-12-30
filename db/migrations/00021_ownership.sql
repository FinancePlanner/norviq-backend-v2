-- Who Owns?: who holds a US stock, from the SEC's 13F filings.
--
-- own_securities names the stock behind a 13F security code; kind is common,
-- adr, etf, other or unknown, and unknown codes are asked about again later.
-- own_companies holds each company's shares outstanding as reported for
-- period; dividing by split_after, a split after that period end, gives the
-- period's share units. split_in_quarter is the split in the period's quarter
-- that split_after was worked out with. With another one the row is out of date.
--
-- An import rebuilds own_stocks, own_stock_quarters, own_holders and
-- own_managers whole and records itself in own_imports, in one transaction.
-- Routes read those five, and own_securities only to tell a stock with too few
-- filers from an unknown symbol. The newest own_imports row describes the five:
-- periods lists the quarter ends, oldest first, and own_holders.shares has one
-- element for each, in the newest period's share units: 0 when the manager
-- reported but did not hold the stock, null when it did not report or reported
-- a number that cannot be right: 1% or more of all the stock's shares, with a
-- value that does not match, and nothing like it with a believable value in the
-- quarters beside it.
-- Such a holding is in no number of own_stock_quarters either, except that
-- did_not_report counts it.
-- own_stocks.shares_outstanding is in those units too, and null with its date
-- and source when it is from more than 15 months before the newest period, or
-- institutions would hold more than 150% of it.
-- own_stock_quarters is as reported at the time; split_factor is the split
-- inside that quarter, or how many shares of a new parent each old one became,
-- which can be any number. The change columns are null for the oldest period and
-- when the stock had at most a quarter as many filers in the period before.
-- price is null under 5 filers. own_imports.complete is false when some codes
-- or companies could not be read, and the next run then tries again.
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
    split_in_quarter   double precision NOT NULL DEFAULT 1,
    checked_at         timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS public.own_stocks (
    symbol             text PRIMARY KEY,
    name               text,
    kind               text NOT NULL,
    cik                bigint,
    shares_outstanding bigint,
    shares_as_of       date,
    source_url         text
);
CREATE INDEX IF NOT EXISTS own_stocks_cik_idx ON public.own_stocks (cik);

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
    complete     boolean NOT NULL,
    finished_at  timestamptz NOT NULL
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS public.own_imports;
DROP TABLE IF EXISTS public.own_holders;
DROP TABLE IF EXISTS public.own_stock_quarters;
DROP TABLE IF EXISTS public.own_stocks;
DROP TABLE IF EXISTS public.own_companies;
DROP TABLE IF EXISTS public.own_managers;
DROP TABLE IF EXISTS public.own_securities;
