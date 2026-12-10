---
paths:
  - "internal/store/**"
  - "internal/blobstore/**"
  - "internal/testpg/**"
---

# Store, blob store and migrations

`store.Store` (normalized coverage model, workspaces/repos/gates) has `store/postgres` in production and `store/memory` as the test double; `blobstore.Store` (raw uploaded profiles) has `blobstore/postgres` and `blobstore/memory`. A change to an interface lands in both implementations and in the tests that drive them. Behavior every `store.Store` must share is tested once, in `internal/store/storetest`, which both implementations run (`TestContract`); a new method or rule gets its scenario there, and only what is postgres-specific (encryption at rest, migrations, pool and lock behavior) stays in `postgres_test.go`.

The two implementations and the contract suite are laid out alike, one file per part of the model: `repos.go`, `workspaces.go` (grants and their lock included), `users.go` (memberships, sessions, MCP sign-in), `uploads.go` (files, parts, tokenless claims), `reports.go` (commit reports, carry-forward, the push lease) and `testresults.go`. A declaration lives with the part it is about, even when another file calls it: `reports.go` reads uploads through helpers that stay in `uploads.go`. The file named after the package holds only what belongs to no one part: the `Store` type, migrations, the token cipher and the scan, lock and gate helpers in `postgres.go`; the `Store` type and its lookup, ordering, key, lock and gate-copy helpers in `memory.go`; `Run` and the scenarios that span parts (gates, per-forge naming, the edges) in `storetest.go`. A new method goes in the same-named file in all three.

Postgres takes no string with a NUL byte or with bytes that are not UTF-8 (`text.Storable`), whether it is to be kept or only compared; the memory store refuses the same (`refuse` in `memory.go`), so a handler test fails where production would. Neither store's refusal repeats the string. A new memory method that takes text, as an argument or inside a row, starts with `refuse`, and gets a line in the `UnstorableTextIsRefused` scenario.

Postgres also bounds an index row, at about 2.7 KB, so text a request chooses that is part of an index or a key has a length limit, in bytes, with a contract scenario that keeps a random value of exactly that length (random, so that Postgres cannot compress it): `store.MaxBranchLen` for a branch (`LongestBranchIsKept`) and `profile.MaxPathLen` for a report's file path, which is in `upload_files`' primary key (`LongestPathIsKept`). A new index or key over such a column gets the same pair. The memory store does not refuse a longer value: Postgres keeps one that compresses, so there is no rule for the two to share.

SQL migrations live in `internal/store/postgres/migrations/` as numbered `00NN_name.sql` files, embedded and applied automatically at boot. New schema changes get the next number; never edit a migration that has shipped. Migrations are forward-only in production, so a rollback leaves the schema behind.

Postgres integration tests in `internal/store/postgres` are skipped unless `GOCOV_TEST_DATABASE_URL` is set; each test creates and drops its own scratch database via `internal/testpg`, which fails (not skips) when the variable is set but the database is unreachable. The local test database is the `docker run` line in CLAUDE.md; the session hook exports the variable automatically when it is listening on :5433.
