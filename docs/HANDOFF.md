# Handoff

Work in progress in this repository, so any laptop or session can continue it. Each piece of work has its own section: add yours, tick boxes as you finish, and delete a section once it is merged and live. This repository is public: no secrets, personal details or infrastructure here.

## Set up a laptop

```sh
gh repo clone FinancePlanner/norviq-backend-v2 && cd norviq-backend-v2
make hooks
docker compose up -d postgres redis
TEST_DATABASE_URL='postgres://pg:pg@127.0.0.1:55499/postgres?sslmode=disable' make test
```

You need Go 1.27, Docker and golangci-lint. No real API key is needed for any test, and none may be used. Read `README.md`, then `docs/PORTING.md`. Plans, designs and decisions are in the private docs repository, under `superpowers/`.

## River: the job queue

> Written 2026-12-31.

**Goal:** background jobs that survive a restart and are tried again. The loops in `features.AllJobs` stay as they are. New jobs that need this go to River.

- [x] River's tables: migration `00028`, compared with River's own in `internal/migrate/river_test.go`
- [x] Start and stop in `serve`: `internal/platform/queue`
- [ ] The first job. Until there is one, `serve` starts no River client and touches none of the tables

**To add a job:** implement `queue.Job` (its comments say what a worker and a schedule must do) and list it in `features.QueueJobs`. It starts only when `V2_JOBS` names it or is `all`.

**Traps**

- Migrations have to arrive in the order of their numbers. When one with a lower number arrives after a higher one has run, goose applies nothing, the migrate job fails and the new version does not start. Give the late one the next free number. Gaps are fine.
- As soon as there is a job, River's client holds one database connection more than the pool's maximum. Only `Stop` closes it, not `pool.Close`. Count it in when you size the pool.
- A new River version can bring a migration. `TestRiverSchemaMatchesRiver` then fails: put the new SQL and its `river_migration` row in a new goose file.

## Who Owns?: who holds a US stock (S1, institutions)

> Written 2026-12-29. Updated 2026-12-30. Merged with PR #101 and on staging. Check `git log` for what changed since.

**Goal:** fill our own tables from the SEC's quarterly 13F files, and serve who holds a stock and how that changed over 8 quarters. The feature is free for everyone and sits behind `OWNERSHIP_ENABLED`, which is off by default.

**Plan:** `superpowers/plans/2026-12-29-who-owns-s0-s1-institutions.md` in the docs repository. Start at `superpowers/plans/who-owns/README.md`.

### Where it stands

- [x] SEC client with a shared pace and retries: `internal/platform/edgar`
- [x] Reader for the 13F files: `internal/platform/edgar/thirteenf`
- [x] Import: `norviq-api ownership-import --dir DIR --quarters 8` (`internal/features/ownership`, migration `00021`)
- [x] `DataMeta`, the shared source line type: `internal/platform/datameta`
- [x] Routes under `/v1/ownership`, with the flag and OpenAPI
- [x] Real import of 8 quarters, compared with the SEC files
- [x] Every part reviewed, then the whole branch
- [ ] Weekly job and `OWNERSHIP_ENABLED` on staging: the pull request is open in the infrastructure repository, and the owner merges it and starts the first import
- [ ] The same in production, with 8 quarters, after the owner has seen the staging numbers. It needs a 512 MB limit, `GOMEMLIMIT=400MiB`, about 1 GB of temporary disk and `backoffLimit: 3`

### Tested, and not

- Every package has tests with stub servers and small samples of real filings, run with `-race`.
- A real import of 8 quarters, on Linux with hard limits of 512 and 448 MB: about 2 minutes once files, matches and share counts are there, 15 minutes when most of them are not. 9,835 stocks, 427,000 holder rows, 160 MB of tables after several runs.
- The routes answered with that data for NVDA, XOM, GOOGL, BRK.A, SPY, BETA, a new listing, a Paris listing and an unknown symbol, in 1 to 55 ms.
- The staging job was rehearsed on an empty database: 2 quarters, no OpenFIGI key, 512 MB, a read-only disk. 83 minutes in two tries, 380 MB at most, complete, 56 MB of tables. The first try ended on a short answer from OpenFIGI, which is now asked for again.
- **Not done:** an import on staging or in production, and a run by the scheduled job.

### Known limits

- Two managers can report the same shares, so a total can pass 100% (Magnolia Oil & Gas: 130% after a deal whose two sellers both report the new shares). Above 150% there is no percentage.
- The rules for mergers, splits and impossible positions have many thresholds, measured on real quarters. Add no more before staging has run; then see whether `joinSuccessors` can replace `joinRetired`.
- When the SEC cannot serve a company's report (one answered 502 on 29 December and was fine the day after), an import stays incomplete and runs again the next week. With a temporary disk that downloads about 900 MB each time.
- Pilots and this feature each have their own OpenFIGI client and code table. Join them with the next slice.
- In a stock with few reported shares a percentage can be huge (AMIX: 744 shares before, +13,084%). Rankings leave such stocks out; a screen should show "more than 1,000%" instead.
- SG Americas (1313360) had not filed for September 2026, so it shows as "did not report".

### What the numbers should be

For 30 September 2026: BETA 231 filers, 143,731,459 shares, 61.2% of 234,963,092. NVDA 6,039 filers. CrowdStrike has a 4:1 split in that quarter and must not show +300%. Exxon has a new parent company and must show about -1.9%, not +5,000%. Berkshire A has about 66,000 shares and no percentage of the company. CoinGlass shows 41.5% for BETA with the same 231 filers; the difference is not explained.

### Traps

- An SEC file covers a filing window, not a quarter. Late filings and amendments sit in later files, so every run rebuilds all quarters.
- The folder in the file's address changes between quarters. Read the links from the SEC's page.
- About 6% of positions report their value in thousands. Use the value only for a median price.
- A few managers report impossible share counts (`doubts.go`). Such a position is unknown, never sold, unless a neighbouring quarter confirms it.
- A company that reorganises gets a new code and even a new issuer. `successors.go` follows it by its holders.
- A manager with no filing "did not report"; it did not sell. Vanguard changed filers in early 2026, so `groups.go` joins them.
- A share count can come from before or after a split. `own_companies` keeps the raw count and `split_after`. When the two cannot be told apart there is no percentage.
- The SEC allows 10 requests a second for one address and blocks clients that do not name themselves. The client keeps to 2 a second; do not lower `MinGap`.
- Never return or log a CUSIP code.
- Without an OpenFIGI key the first matching takes about an hour. A stopped run continues where it was, and a run with gaps is stored but tried again next time (`own_imports.complete`).
