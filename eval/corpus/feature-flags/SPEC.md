# Feature Flag Store Specification

## Purpose
Replace the JSON file `flags.json`, which the `web` application reads at startup, with a PostgreSQL-backed flag store and an HTTP API, so flags can change without a deploy.

## Requirements
- **FF-1** Table `feature_flags(key text primary key, enabled boolean not null, rollout_percent int not null check (rollout_percent between 0 and 100), updated_at timestamptz not null, updated_by text not null)`.
- **FF-2** A one-time migration command copies every flag in `flags.json` into the table. Running it again must not change rows that already exist. `flags.json` is kept unchanged until the `web` application has run on the new store for 14 days.
- **FF-3** `GET /flags/{key}?user=<id>` returns `{"key","on"}`. `on` is false when the flag is disabled; otherwise it is true when `fnv32a(key + ":" + user) % 100 < rollout_percent`. An unknown key returns `404`.
- **FF-4** `PUT /flags/{key}` with `{"enabled","rollout_percent"}` creates or updates a flag. It requires an `X-Admin-Token` header equal to `FLAGS_ADMIN_TOKEN`, otherwise `401`. `updated_by` is set from the `X-Admin-User` header, which is required (`400` if absent).
- **FF-5** Reads are served from an in-memory copy refreshed from the table every 5 seconds. A `PUT` updates the copy immediately on the instance that handled it.
- **FF-6** If the database is unreachable at startup, the service exits with status 1. If a later refresh fails, the last good copy keeps being served and the failure is logged.

## Non-goals
- No per-user targeting beyond percentage rollout, no UI, and no change to the `web` application in this project.
