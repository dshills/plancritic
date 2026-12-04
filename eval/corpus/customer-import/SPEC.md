# Customer Import Specification

## Purpose
`custimport` loads customer records from a CSV file into the `customers` table of an existing PostgreSQL database.

## Requirements
- **CI-1** `custimport <file.csv>` reads a UTF-8 CSV whose header is exactly `external_id,email,name,country`. Any other header aborts with exit code 2 before the database is contacted.
- **CI-2** A row is valid when `external_id` is non-empty, `email` contains exactly one `@`, and `country` is an upper-case ISO 3166-1 alpha-2 code. `name` may be empty.
- **CI-3** Invalid rows are skipped and written, with their line number and reason, to `<file>.rejects.csv`. They do not stop the import.
- **CI-4** Valid rows are upserted by `external_id`: an existing customer's email, name and country are overwritten, and new customers are inserted.
- **CI-5** The whole import runs in one transaction. Any database error rolls it back, so the table is either fully updated or unchanged, and the exit code is 1.
- **CI-6** The database is reached through the `DATABASE_URL` environment variable. The tool never creates, alters or drops tables.
- **CI-7** On success the tool prints `inserted=<n> updated=<n> rejected=<n>` and exits 0.
- **CI-8** A file of 1,000,000 rows imports in under 5 minutes against a local database, using no more than 200 MB of memory.

## Existing schema
`customers(id bigserial primary key, external_id text unique not null, email text not null, name text not null default '', country char(2) not null, updated_at timestamptz not null)`

## Non-goals
- No deletion of customers absent from the file.
- No file formats other than CSV.
