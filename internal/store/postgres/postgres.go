// Package postgres implements store.Store on PostgreSQL via pgx.
package postgres

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocov/gocov/internal/secretbox"
	"github.com/gocov/gocov/internal/store"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store implements store.Store on a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
	// cipher seals the Bitbucket grant refresh token at rest (One-Click
	// Connect). Nil when GOCOV_SECRET_KEY is not configured — storing
	// a grant then fails loudly, but everything else works.
	cipher *secretbox.Box
}

// New wraps an existing pool. The caller owns the pool's lifecycle.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// SetCipher installs the at-rest cipher for grant refresh tokens.
func (s *Store) SetCipher(box *secretbox.Box) { s.cipher = box }

// sealToken encrypts a refresh token for storage; empty stays empty.
func (s *Store) sealToken(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	if s.cipher == nil {
		return "", fmt.Errorf("postgres: storing a grant token requires GOCOV_SECRET_KEY")
	}
	return s.cipher.Seal(token)
}

// openToken decrypts a stored refresh token. Failures (missing or rotated
// GOCOV_SECRET_KEY, tampering) must not brick every workspace read that
// happens to include the row — the token comes back empty with ok=false,
// and the caller marks the loaded struct broken so the UI asks for a
// reconnect, which re-seals under the current key.
func (s *Store) openToken(sealed string) (token string, ok bool) {
	if sealed == "" {
		return "", true
	}
	if s.cipher == nil {
		return "", false
	}
	plain, err := s.cipher.Open(sealed)
	if err != nil {
		return "", false
	}
	return plain, true
}

// Pool exposes the underlying pool so other Postgres-backed components
// (e.g. the blobstore) can share it.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Migrate applies all embedded migrations that have not been applied yet,
// in filename order. Safe to run on every startup.
func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`)
	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)

	for _, name := range names {
		var applied bool
		err := s.pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, name).Scan(&applied)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migrations (version) VALUES ($1)`, name); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// nonNull is a nil-safe array parameter: a nil slice would bind as
// NULL and trip the column's NOT NULL constraint.
func nonNull[E any](s []E) []E {
	if s == nil {
		return []E{}
	}
	return s
}

// affected turns an UPDATE or DELETE result into the Store contract: the
// statement's own error, else store.ErrNotFound when it touched no row.
func affected(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

// limitArg binds a list limit: a non-positive n becomes NULL, and LIMIT
// NULL means no limit in Postgres.
func limitArg(n int) any {
	if n <= 0 {
		return nil
	}
	return n
}

type rowScanner interface {
	Scan(dest ...any) error
}

// collect drains rows through scan — one of the scanX helpers, which
// read a row into a struct — and closes them either way. It is the body
// of every List* query.
func collect[T any](rows pgx.Rows, scan func(rowScanner) (*T, error)) ([]*T, error) {
	defer rows.Close()
	var out []*T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// querier is the subset of pgx shared by *pgxpool.Pool and pgx.Tx, so the
// commit-report queries can run either directly on the pool or inside the
// locked transaction that WithCommitReportTx opens.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// withAdvisoryLock runs fn in a transaction that first takes the
// transaction-scoped advisory lock key, committing when fn returns nil and
// rolling back otherwise. The lock is released when the transaction ends.
func (s *Store) withAdvisoryLock(ctx context.Context, key int64, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", key); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// advisoryKey hashes a namespace and (id, name) into the signed 64-bit
// space Postgres advisory locks use. The namespace keeps the recompute
// lock and the grant-refresh lock (keyed by workspace id, with an empty
// name) in separate spaces so they never block each other for the same id.
func advisoryKey(namespace string, id int64, name string) int64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s:%d:%s", namespace, id, name)
	return int64(h.Sum64()) //nolint:gosec // intentional bit reinterpretation into the advisory key space
}

// gateJSON is a judged gate as the gate columns store it, spelled apart
// from store.Gate's Go field names so renaming one never breaks the rows.
type gateJSON struct {
	MinCoverage     *float64 `json:"min_coverage"`
	MinDiffCoverage *float64 `json:"min_diff_coverage"`
	MaxCoverageDrop *float64 `json:"max_coverage_drop"`
}

// marshalGate encodes a judged gate, or NULL when none was recorded.
func marshalGate(g *store.Gate) ([]byte, error) {
	if g == nil {
		return nil, nil
	}
	return json.Marshal(gateJSON{MinCoverage: g.MinCoverage, MinDiffCoverage: g.MinDiffCoverage, MaxCoverageDrop: g.MaxCoverageDrop})
}

func unmarshalGate(b []byte) (*store.Gate, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var g gateJSON
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	return &store.Gate{MinCoverage: g.MinCoverage, MinDiffCoverage: g.MinDiffCoverage, MaxCoverageDrop: g.MaxCoverageDrop}, nil
}

// ensure interface compliance
var _ store.Store = (*Store)(nil)
