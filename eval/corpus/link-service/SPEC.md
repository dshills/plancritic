# Link Service Specification

## Purpose
A small HTTP service that shortens URLs and redirects visitors.

## Requirements
- **LS-1** `POST /links` accepts JSON `{"url": "<absolute http or https URL>"}` and returns `201` with `{"code": "<7-char base62>", "url": "<url>"}`.
- **LS-2** A URL that is not absolute http/https, or is longer than 2048 bytes, is rejected with `400` and `{"error": "<message>"}`.
- **LS-3** `GET /{code}` responds `301` with `Location` set to the stored URL, or `404` if the code is unknown.
- **LS-4** Codes are generated randomly with `crypto/rand`. A collision with an existing code is retried, up to 5 attempts in total, after which the request fails with `503`.
- **LS-5** Each redirect increments a hit counter for the code. `GET /links/{code}/stats` returns `{"code","url","hits","created_at"}`, or `404`.
- **LS-6** `POST /links` requires the header `Authorization: Bearer <token>` matching the `LINKS_API_TOKEN` environment variable, otherwise `401`. Redirects and stats need no token.
- **LS-7** Data is stored in SQLite at the path given by `LINKS_DB_PATH`. The schema is created at startup if absent.
- **LS-8** The service listens on `LINKS_ADDR` (default `:8080`) and shuts down gracefully on SIGTERM, finishing in-flight requests within 10 seconds.

## Non-goals
- No custom codes, link expiry, or user accounts.
- No UI.
