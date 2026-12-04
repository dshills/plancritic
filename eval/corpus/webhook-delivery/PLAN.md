# Webhook Worker Implementation Plan

Implements specs/SPEC.md. Go 1.24, `github.com/jackc/pgx/v5` and `github.com/prometheus/client_golang`.

## Phase 1: Signing and backoff

**Goal:** the pure functions every delivery needs.

**Files:** `internal/deliver/sign.go`, `internal/deliver/backoff.go`, and a test file for each.

**Steps:**
1. `Sign(secret, body []byte) string` returns `sha256=` followed by the lower-case hex HMAC-SHA256 of `body` (WH-2).
2. `NextDelay(attempts int) time.Duration` returns 30s × 2^(attempts−1), capped at 1 hour (WH-4).

**Acceptance criteria:**
- `Sign` matches a fixed test vector computed with `openssl dgst -sha256 -hmac`.
- `NextDelay` returns 30s, 60s and 120s for attempts 1 to 3, and 1h for attempts 8 and 20.

## Phase 2: Claiming and recording

**Goal:** database access for the outbox.

**Files:** `internal/outbox/repo.go`, `internal/outbox/repo_test.go`

**Steps:**
1. `Claim(ctx, tx, limit int) ([]Job, error)` selects up to `limit` pending, due rows joined with `subscribers` for `url` and `secret`, using `FOR UPDATE OF outbox SKIP LOCKED` (WH-1).
2. `MarkDelivered(ctx, tx, id)` sets `status = 'delivered'` (WH-3).
3. `MarkFailed(ctx, tx, id, attempts int, next time.Time)` increments `attempts` and sets `next_attempt_at`, or sets `status = 'dead'` when the new count reaches 8 (WH-4).

**Acceptance criteria:**
- Integration tests against a PostgreSQL test container show that two concurrent `Claim` calls on 60 due rows return disjoint sets, that `MarkFailed` on the 8th attempt sets `dead`, and that rows with a future `next_attempt_at` are not claimed.

## Phase 3: Delivery

**Goal:** send one job and classify the result.

**Files:** `internal/deliver/client.go`, `internal/deliver/client_test.go`

**Steps:**
1. `Deliver(ctx, job) Result` posts `job.Payload` to `job.URL` with the three WH-2 headers, using an `http.Client` with a 10-second timeout that does not follow redirects, so a `3xx` is a failed attempt (WH-3).
2. A `2xx` status is `Delivered`; any other status, a transport error or a timeout is `Failed`, keeping the status or error for the log line. The log line records the job id, URL and result, never the secret or the signature (WH-5).

**Acceptance criteria:**
- `httptest` servers returning 200, 204, 302 and 500, and one that sleeps 11 seconds, produce `Delivered`, `Delivered`, `Failed`, `Failed` and `Failed`.
- The receiving test server recomputes the signature from the body and a known secret, and it matches.

## Phase 4: Worker loop, metrics and shutdown

**Goal:** the running service.

**Files:** `internal/worker/worker.go`, `internal/worker/worker_test.go`, `cmd/webhookd/main.go`, `README.md`

**Steps:**
1. Every 2 seconds, begin a transaction, `Claim` up to 50 jobs, deliver all of them concurrently, one goroutine per job, and commit once every result is recorded with `MarkDelivered` or `MarkFailed` (WH-1, WH-3, WH-4). Results come back over a channel and only the loop goroutine uses the transaction, since a `pgx.Tx` is not safe for concurrent use. A tick that arrives while a batch is still running is skipped.
2. Register `webhook_deliveries_total{result}`, incremented once per attempt with `delivered`, `failed` or `dead` (the attempt that makes a row dead counts only as `dead`), and the `webhook_delivery_seconds` histogram, observed around each `Deliver` call, and serve them on `:9090/metrics` (WH-6).
3. On SIGTERM, stop the ticker, wait for in-flight deliveries and their transaction to finish, and exit, forcing an exit after 15 seconds (WH-7).
4. Document `DATABASE_URL` and the metrics in `README.md`.

**Acceptance criteria:**
- An end-to-end test with a test container and `httptest` subscribers delivers 5 rows, fails one against a subscriber returning 500, and checks its `attempts` and `next_attempt_at`.
- Scraping `/metrics` after that test shows `webhook_deliveries_total{result="delivered"} 5` and `webhook_deliveries_total{result="failed"} 1`.
- Sending SIGTERM during a slow delivery lets it finish, and the process exits within 15 seconds.

## Risks
- The claim transaction stays open for up to 10 seconds of HTTP per batch, holding row locks that long. This is acceptable at 50 rows per batch, since other workers skip locked rows instead of waiting.
