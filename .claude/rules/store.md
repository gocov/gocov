---
paths:
  - "internal/store/**"
  - "internal/blobstore/**"
  - "internal/testpg/**"
---

# Store, blob store and migrations

`store.Store` (normalized coverage model, workspaces/repos/gates) has `store/postgres` in production and `store/memory` as the test double; `blobstore.Store` (raw uploaded profiles) has `blobstore/postgres` and `blobstore/memory`. A change to an interface lands in both implementations and in the tests that drive them. Behavior every `store.Store` must share is tested once, in `internal/store/storetest`, which both implementations run (`TestContract`); a new method or rule gets its scenario there, and only what is postgres-specific (encryption at rest, migrations, pool and lock behavior) stays in `postgres_test.go`.

The two implementations and the contract suite are laid out alike, one file per part of the model: `repos.go`, `workspaces.go` (grants and their lock included), `users.go` (memberships, sessions, MCP sign-in), `uploads.go` (files, parts, tokenless claims), `reports.go` (commit reports, carry-forward, the push lease) and `testresults.go`. What several of them share stays in the file named after the package: the `Store` type, migrations, and the scan, lock and gate helpers in `postgres.go`; the `Store` type and the copy and ordering helpers in `memory.go`; `Run` and the scenarios that cut across the model in `storetest.go`. A new method goes in the same-named file in all three.

SQL migrations live in `internal/store/postgres/migrations/` as numbered `00NN_name.sql` files, embedded and applied automatically at boot. New schema changes get the next number; never edit a migration that has shipped. Migrations are forward-only in production, so a rollback leaves the schema behind.

Postgres integration tests in `internal/store/postgres` are skipped unless `GOCOV_TEST_DATABASE_URL` is set; each test creates and drops its own scratch database via `internal/testpg`, which fails (not skips) when the variable is set but the database is unreachable. The local test database is the `docker run` line in CLAUDE.md; the session hook exports the variable automatically when it is listening on :5433.
