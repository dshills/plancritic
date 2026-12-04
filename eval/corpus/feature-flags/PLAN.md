# Feature Flag Store Implementation Plan

Implements specs/SPEC.md. Go 1.24, `github.com/jackc/pgx/v5` and the standard library HTTP server. Schema changes are SQL files applied with the `migrate` tool the team's other services already use.

## Phase 1: Schema

**Goal:** the `feature_flags` table.

**Files:** `migrations/0001_feature_flags.up.sql`, `migrations/0001_feature_flags.down.sql`

**Steps:**
1. Create `feature_flags` exactly as FF-1 defines it, including the `rollout_percent` check constraint.
2. The down migration drops the table.

**Acceptance criteria:**
- Applying up, then down, then up again on an empty database succeeds.
- Inserting a row with `rollout_percent = 101` fails with a check violation.

## Phase 2: Flag evaluation and cache

**Goal:** answer flag reads from memory.

**Files:** `internal/flags/eval.go`, `internal/flags/cache.go`, and a test file for each.

**Steps:**
1. `Evaluate(f Flag, user string) bool` returns false when the flag is disabled, and otherwise `fnv32a(key + ":" + user) % 100 < rollout_percent`, using `hash/fnv` (FF-3).
2. `Cache` holds a `map[string]Flag` behind a `sync.RWMutex`. `Refresh(ctx)` loads all rows and swaps the map; on an error it keeps the old map and returns the error for logging (FF-5, FF-6).
3. `Cache.Put(Flag)` replaces one entry immediately (FF-5). `Refresh` records when its query started and keeps any entry `Put` after that moment instead of the row it loaded, so a slow refresh cannot undo a newer `PUT`.

**Acceptance criteria:**
- `Evaluate` is checked against 5 fixed (key, user, percent) cases whose expected results were computed by hand from the FNV-1a values.
- With a rollout of 30, between 27% and 33% of 10,000 synthetic users get `true`.
- A failing `Refresh` leaves the previous flags readable, and a test runs `Refresh` and reads concurrently under `-race`.

## Phase 3: HTTP API

**Goal:** the two endpoints and the service binary.

**Files:** `internal/api/api.go`, `internal/api/api_test.go`, `cmd/flagsvc/main.go`

**Steps:**
1. `GET /flags/{key}?user=<id>` reads from the cache and returns `{"key","on"}`, or `404` for an unknown key (FF-3).
2. `PUT /flags/{key}`: compare `X-Admin-Token` with `FLAGS_ADMIN_TOKEN` using `subtle.ConstantTimeCompare` (`401` on a mismatch), require `X-Admin-User` (`400` if missing), check that `rollout_percent` is between 0 and 100 (`400` otherwise), upsert the row with `updated_at = now()` and `updated_by`, then call `Cache.Put` (FF-4, FF-5).
3. `main` connects using `DATABASE_URL` and runs one `Refresh`, exiting with status 1 if either fails (FF-6). A goroutine then refreshes every 5 seconds and logs failures (FF-5, FF-6).
4. `main` also exits with status 1 when `FLAGS_ADMIN_TOKEN` is empty, so an unset token can never match a missing header (FF-4).

**Acceptance criteria:**
- Handler tests cover a GET of a known and an unknown key, a PUT without a token (401), with a wrong token (401), without `X-Admin-User` (400), with `rollout_percent` 150 (400), and a valid PUT that an immediate GET sees.
- Starting `flagsvc` with an unreachable `DATABASE_URL` exits with status 1.

## Phase 4: Migration from flags.json

**Goal:** move existing flags into the table.

**Files:** `cmd/flagmigrate/main.go`, `cmd/flagmigrate/main_test.go`, `README.md`

**Steps:**
1. Read `flags.json` (an object of `key: {"enabled": bool, "rollout": int}`), validate every entry, and only then insert each flag with `INSERT ... ON CONFLICT (key) DO NOTHING`, setting `updated_at = now()` and `updated_by = 'flagmigrate'` (FF-2).
2. Print how many flags were inserted and how many already existed.
3. Leave `flags.json` in place; `README.md` records that it may be deleted 14 days after `web` switches to the store (FF-2).

**Acceptance criteria:**
- Running the migration twice against a test database inserts every flag once, and a flag changed through the API between the two runs keeps its changed value.
- A `flags.json` with a rollout of 120 makes the command exit non-zero before writing anything.

## Risks
- Each instance's copy can lag another instance's `PUT` by up to 5 seconds, which FF-5 accepts.
