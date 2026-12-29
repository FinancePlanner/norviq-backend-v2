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

## Who Owns?: who holds a US stock (S1, institutions)

> Written 2026-12-29. Branch `feat/who-owns-institutions`. Check `git log` for what changed since.

**Goal:** fill our own tables from the SEC's quarterly 13F files, and serve who holds a stock and how that changed over 8 quarters. The feature is free for everyone and sits behind `OWNERSHIP_ENABLED`, which is off by default.

**Plan:** `superpowers/plans/2026-12-29-who-owns-s0-s1-institutions.md` in the docs repository. Start at `superpowers/plans/who-owns/README.md`.

### Where it stands

- [x] SEC client with a shared pace and retries: `internal/platform/edgar`
- [x] Reader for the 13F files: `internal/platform/edgar/thirteenf`
- [x] Comparing quarters: `internal/features/ownership/compute.go`, `groups.go`
- [x] Tables, stock matching, share counts: migration `00021`, `securities.go`, `sharecounts.go`
- [x] Import command, written: `norviq-api ownership-import --dir DIR --quarters 8`
- [x] Import command, reviewed by someone who did not write it
- [ ] Real import of 2 quarters on a laptop, compared with sec.gov for NVDA, CRWV, BETA, GOOGL and BRK.B
- [x] `DataMeta`, the shared source line type: `internal/platform/datameta` (plan Task 7)
- [x] Routes under `/v1/ownership`, with the flag and OpenAPI, written (plan Task 8)
- [ ] Routes, reviewed
- [ ] Review of the whole branch
- [ ] Scheduled job in the cluster, staging first (plan Task 9, needs the owner's yes)

### Tested, and not

- Every package has tests with stub servers and small samples of real filings, run with `-race`.
- The reader ran on the real July to September 2026 file: 4,075,530 share rows, and BETA with 231 holders and 143,731,459 shares.
- **Not done:** a full import against the live SEC and OpenFIGI, anything on staging, the routes on real numbers.

### Known problems to settle before merging

- [x] A reverse split with a new security code showed a huge false rise (Marqeta, Hospitality Properties). `joinRetired` in `positions.go` now joins the old code, for common stocks only. Check `joined_codes` in the log of a real run.
- [x] Janus Henderson filed one quarter as Jupiter Topco; `groups.go` joins them. SG Americas (1313360) had not filed for September 2026, so it shows as "did not report".
- [x] `--quarters` goes up to 8. Two older SEC files map to the same quarter, so 12 failed.
- [ ] Table size after repeated runs: about half of `own_holders` was dead rows.

### What the numbers should be

For 30 September 2026: BETA 231 filers, 143,731,459 shares, 61.2% of 234,963,092. NVDA 6,039 filers. CrowdStrike has a 4:1 split in that quarter and must not show +300%. CoinGlass shows 41.5% for BETA with the same 231 filers; the difference is not explained.

### Traps

- An SEC file covers a filing window, not a quarter. Late filings and amendments sit in later files, so every run rebuilds all quarters.
- The folder in the file's address changes between quarters. Read the links from the SEC's page.
- About 6% of positions report their value in thousands. Use the value only for a median price.
- A manager with no filing "did not report"; it did not sell. Vanguard changed filers in early 2026, so `groups.go` joins them.
- A share count can come from before or after a split. `own_companies` keeps the raw count and `split_after`. When the two cannot be told apart there is no percentage.
- The SEC allows 10 requests a second for one address and blocks clients that do not name themselves. The client keeps to 2 a second; do not lower `MinGap`.
- Never return or log a CUSIP code.
- Without an OpenFIGI key the first matching takes most of an hour. A stopped run continues where it was, and a run with gaps is stored but tried again next time (`own_imports.complete`).
