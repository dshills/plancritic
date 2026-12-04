# custimport Implementation Plan

Implements specs/SPEC.md. Go 1.24 with `github.com/jackc/pgx/v5` for PostgreSQL and `encoding/csv` for parsing.

## Phase 1: CSV reading and validation

**Goal:** stream rows from the file and classify each as valid or rejected.

**Files:** `internal/rows/reader.go`, `internal/rows/validate.go`, `internal/rows/countries.txt`, and a test file for each Go file.

**Steps:**
1. `NewReader(r io.Reader) (*Reader, error)` reads the header and returns `ErrBadHeader` unless it is exactly `external_id,email,name,country` (CI-1).
2. `(*Reader).Next() (Row, int, error)` returns one record at a time with its 1-based file line number, so memory use does not grow with the file (CI-8).
3. `Validate(Row) error` applies the CI-2 rules and returns a reason for each failure: an empty `external_id`, an email without exactly one `@`, or a country not in the ISO 3166-1 alpha-2 list embedded from `countries.txt`.
4. A record with a field that is not valid UTF-8 (`utf8.ValidString`) is rejected with the reason `invalid UTF-8` (CI-1, CI-3).

**Acceptance criteria:**
- Table tests cover each CI-2 rule with one passing and one failing value, and an empty `name` is accepted.
- A header with the same columns in another order returns `ErrBadHeader`.
- Reading a generated 1,000,000-row file keeps the heap below 50 MB, measured with `runtime.ReadMemStats` in a test skipped under `-short`.

## Phase 2: Rejects file

**Goal:** record skipped rows.

**Files:** `internal/rows/rejects.go`, `internal/rows/rejects_test.go`

**Steps:**
1. `NewRejectWriter(path string)` prepares `<file>.rejects.csv` with the header `line,reason,external_id,email,name,country` (CI-3).
2. `Write(line int, reason string, row Row)` appends one record, creating the file on the first call; `Close` flushes it.

**Acceptance criteria:**
- A run with two invalid rows produces a rejects file with exactly those two records and their reasons; a run with no invalid rows creates no file.

## Phase 3: Database upsert

**Goal:** load valid rows in one transaction.

**Files:** `internal/load/load.go`, `internal/load/load_test.go`

**Steps:**
1. Connect with `pgx.Connect(ctx, os.Getenv("DATABASE_URL"))` (CI-6).
2. Begin a transaction. Send valid rows in batches of 5,000, each as one `INSERT INTO customers (external_id, email, name, country, updated_at) SELECT *, now() FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) ON CONFLICT (external_id) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name, country = EXCLUDED.country, updated_at = now() RETURNING (xmax = 0) AS inserted`, and count inserted versus updated rows (CI-4, CI-8). When an `external_id` appears more than once in the file the last row wins: each batch keeps only its last row for an `external_id`, so one statement never updates a row twice, and later batches overwrite earlier ones. Each `external_id` is counted once.
3. Commit after the last batch. On any error, roll back and return the error (CI-5).

**Acceptance criteria:**
- Integration tests run against a PostgreSQL container started with `testcontainers-go` and are skipped when Docker is unavailable, except in CI, where `CI=true` turns a missing Docker into a test failure.
- Loading 3 new and 2 existing customers reports `inserted=3 updated=2` and leaves the 2 existing rows with the new values.
- A failure injected after the second batch leaves the table unchanged: the row count and a checksum over all rows match the values from before the load.

## Phase 4: Command

**Goal:** the `custimport` binary.

**Files:** `cmd/custimport/main.go`, `cmd/custimport/main_test.go`, `README.md`

**Steps:**
1. Parse the single file argument and open the file; on `ErrBadHeader` print the error and exit 2 without connecting to the database (CI-1).
2. Stream rows: rejected rows go to the reject writer and valid rows to the loader.
3. On success print `inserted=<n> updated=<n> rejected=<n>` and exit 0 (CI-7); on a database error print it and exit 1 (CI-5).
4. Document usage, `DATABASE_URL` and the rejects file in `README.md`.

**Acceptance criteria:**
- An end-to-end test against the test container imports a 10-row file with 2 invalid rows and checks the printed counts, the table contents and the rejects file.
- A 1,000,000-row file imports in under 5 minutes with peak RSS under 200 MB on the CI runner (CI-8).

## Risks
- Telling inserts from updates with `xmax = 0` relies on PostgreSQL internals. It holds on PostgreSQL 12 through 17, which covers the supported servers, and the integration test pins it.
