# Webhook Delivery Specification

## Purpose
A worker that delivers events from the `outbox` table to subscriber URLs.

## Requirements
- **WH-1** The worker polls `outbox` every 2 seconds for rows with `status = 'pending'` and `next_attempt_at <= now()`, claiming up to 50 with `SELECT ... FOR UPDATE SKIP LOCKED` so several workers can run at once.
- **WH-2** Each delivery is an HTTP `POST` of the row's `payload` (JSON) to the subscriber's `url`, with headers `Content-Type: application/json`, `Webhook-Id: <outbox id>` and `Webhook-Signature: sha256=<hex HMAC-SHA256 of the body keyed with the subscriber's secret>`.
- **WH-3** A `2xx` response marks the row `delivered`. Any other response, a connection error, or no response within 10 seconds is a failed attempt.
- **WH-4** After a failed attempt, `attempts` is incremented and `next_attempt_at` is set to now plus 30s × 2^(attempts−1), capped at 1 hour. After 8 failed attempts the row is marked `dead` instead.
- **WH-5** Subscriber secrets are read from the `subscribers` table and are never written to logs.
- **WH-6** The worker exposes Prometheus metrics on `:9090/metrics`: `webhook_deliveries_total{result="delivered|failed|dead"}` and a `webhook_delivery_seconds` histogram.
- **WH-7** On SIGTERM the worker stops claiming rows, finishes deliveries in progress, and exits within 15 seconds.

## Existing schema
`subscribers(id, url, secret)` and `outbox(id bigserial, subscriber_id, payload jsonb, status text, attempts int, next_attempt_at timestamptz, created_at timestamptz)`

## Non-goals
- Creating outbox rows, managing subscribers, and ordering guarantees between events.
