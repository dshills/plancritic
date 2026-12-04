# Link Service Implementation Plan

Implements specs/SPEC.md. Go 1.24, standard library HTTP server, and `modernc.org/sqlite` (pure Go, no cgo) as the only dependency.

## Phase 1: Storage

**Goal:** a store package that persists links and hit counts.

**Files:** `internal/store/store.go`, `internal/store/store_test.go`

**Steps:**
1. Define `type Link struct { Code, URL string; Hits int64; CreatedAt time.Time }`. `Insert` sets `CreatedAt` to the current UTC time and stores it as RFC 3339 text.
2. `Open(path string) (*Store, error)` opens the SQLite database at `path` and runs `CREATE TABLE IF NOT EXISTS links (code TEXT PRIMARY KEY, url TEXT NOT NULL, hits INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)` (LS-7).
3. `Insert(ctx, Link) error` stores a link and returns `ErrDuplicate` when the code already exists (primary key violation).
4. `Get(ctx, code) (Link, error)` returns `ErrNotFound` for an unknown code.
5. `IncrementHits(ctx, code) error` runs `UPDATE links SET hits = hits + 1 WHERE code = ?`.

**Acceptance criteria:**
- Tests against a temporary database file cover insert, get, a duplicate insert returning `ErrDuplicate`, an unknown code returning `ErrNotFound`, and three increments producing `hits = 3`.
- Reopening the same file keeps existing rows.

## Phase 2: Code generation and validation

**Goal:** pure functions for codes and URL checks.

**Files:** `internal/links/code.go`, `internal/links/validate.go`, and a test file for each.

**Steps:**
1. `NewCode() (string, error)` draws 7 characters from the 62-character alphabet using `crypto/rand` (LS-4), rejecting bytes of 248 or more to avoid modulo bias.
2. `ValidateURL(s string) error` rejects input longer than 2048 bytes, parses it with `url.Parse`, and requires scheme `http` or `https` and a non-empty host (LS-2).

**Acceptance criteria:**
- 10,000 generated codes are all 7 characters long and use only the alphabet.
- Table tests cover a valid http URL, a valid https URL, a relative URL, an `ftp://` URL, an empty host, and a 2049-byte URL, each with the expected result.

## Phase 3: HTTP handlers

**Goal:** the three endpoints, wired to the store.

**Files:** `internal/api/handlers.go`, `internal/api/handlers_test.go`

**Steps:**
1. `POST /links`: compare the bearer token with the configured token using `subtle.ConstantTimeCompare`, and respond `401` when it is missing or different (LS-6).
2. Decode the body and call `ValidateURL`; on failure respond `400` with `{"error": ...}` (LS-2).
3. Generate a code and call `Insert`; on `ErrDuplicate` generate a new code, up to 5 attempts in total, then respond `503` (LS-4). On success respond `201` with `{"code","url"}` (LS-1).
4. `GET /{code}`: `Get` the link and respond `404` on `ErrNotFound`; otherwise call `IncrementHits` and respond `301` with `Location` set to the stored URL (LS-3, LS-5).
5. `GET /links/{code}/stats`: respond with `{"code","url","hits","created_at"}`, `created_at` in RFC 3339, or `404` (LS-5).
6. Any other store error, or an error from `NewCode`, is logged and answered with `500` and `{"error": "internal error"}`.

**Acceptance criteria:**
- `httptest` tests cover: create with a valid token (201), a missing token (401), a wrong token (401), an invalid URL (400), a redirect of a known code (301 with the right `Location`), an unknown code (404), and stats after two redirects showing `hits: 2`.
- With a store stub that always returns `ErrDuplicate`, a create gets `503` after exactly 5 insert attempts.

## Phase 4: Server and configuration

**Goal:** a runnable binary.

**Files:** `cmd/linksvc/main.go`, `cmd/linksvc/main_test.go`, `README.md`

**Steps:**
1. Read `LINKS_DB_PATH`, `LINKS_API_TOKEN` and `LINKS_ADDR` (default `:8080`); exit with status 1 and a message if `LINKS_DB_PATH` or `LINKS_API_TOKEN` is empty (LS-6, LS-7, LS-8).
2. Open the store, build the handlers, and serve with `http.Server`.
3. On SIGTERM call `Shutdown` with a 10-second context, then close the store (LS-8).
4. Document the environment variables and endpoints in `README.md`.

**Acceptance criteria:**
- A test runs the server on a random port, creates and resolves a link, then triggers the SIGTERM path while a slow request is in flight; the request completes and the server returns within 10 seconds.
- `go vet ./...` and `go test ./...` pass.

## Risks
- SQLite allows one writer at a time, so `IncrementHits` on every redirect may contend under load. This is acceptable for the expected traffic; revisit if redirects exceed a few hundred per second.
