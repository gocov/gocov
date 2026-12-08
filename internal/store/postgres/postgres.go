// Package postgres implements store.Store on PostgreSQL via pgx.
package postgres

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocov/gocov/internal/profile"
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

// CreateRepo leaves visibility_checked_at at its NULL default: per the
// Store contract only SetRepoVisibility writes the stamp, so a fresh row
// always starts as "never asked".
func (s *Store) CreateRepo(ctx context.Context, r *store.Repo) error {
	return s.pool.QueryRow(ctx, `
		INSERT INTO repos (forge, slug, token, default_branch,
			min_coverage, min_diff_coverage, max_coverage_drop,
			visibility, public_reports_disabled, ignore_paths, carryforward_parts)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id, created_at`,
		r.Forge, r.Slug, r.Token, r.DefaultBranch,
		r.Gate.MinCoverage, r.Gate.MinDiffCoverage, r.Gate.MaxCoverageDrop,
		r.Visibility, r.PublicReportsDisabled, nonNull(r.IgnorePaths), nonNull(r.CarryforwardParts),
	).Scan(&r.ID, &r.CreatedAt)
}

// UpdateRepo leaves the visibility columns (value and checked-at stamp)
// alone: they are written from the upload path via SetRepoVisibility, and
// a settings save carrying the values it loaded minutes ago must not be
// able to revert a concurrent refresh (a private repo would reopen to
// anonymous visitors).
func (s *Store) UpdateRepo(ctx context.Context, r *store.Repo) error {
	return affected(s.pool.Exec(ctx, `
		UPDATE repos SET forge = $2, slug = $3, token = $4,
			default_branch = $5,
			min_coverage = $6, min_diff_coverage = $7, max_coverage_drop = $8,
			public_reports_disabled = $9, ignore_paths = $10, carryforward_parts = $11
		WHERE id = $1`,
		r.ID, r.Forge, r.Slug, r.Token, r.DefaultBranch,
		r.Gate.MinCoverage, r.Gate.MinDiffCoverage, r.Gate.MaxCoverageDrop,
		r.PublicReportsDisabled, nonNull(r.IgnorePaths), nonNull(r.CarryforwardParts)))
}

func (s *Store) PublicRepoRefs(ctx context.Context, limit int) ([]store.RepoRef, error) {
	rows, err := s.pool.Query(ctx, `SELECT forge, slug FROM repos
		WHERE visibility = 'public' AND NOT public_reports_disabled
		ORDER BY forge, slug LIMIT $1`, limitArg(limit))
	if err != nil {
		return nil, err
	}
	// AppendRows onto nil (not CollectRows) keeps "no rows" as a nil slice.
	return pgx.AppendRows([]store.RepoRef(nil), rows, pgx.RowToStructByPos[store.RepoRef])
}

// SetRepoVisibility stamps checkedAt as given (the app clock, the same
// clock the freshness windows compare against) rather than now(): the
// caller took it before asking the forge, so of two racing answers the
// later ask wins regardless of write order.
func (s *Store) SetRepoVisibility(ctx context.Context, repoID int64, visibility string, checkedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE repos SET visibility = $2, visibility_checked_at = $3
		WHERE id = $1 AND (visibility_checked_at IS NULL OR visibility_checked_at < $3)`,
		repoID, visibility, checkedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Missing repo, or a fresher answer already landed — only the
		// former is an error.
		var exists bool
		if err := s.pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM repos WHERE id = $1)`, repoID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return store.ErrNotFound
		}
	}
	return nil
}

const repoCols = `id, forge, slug, token, default_branch,
	min_coverage, min_diff_coverage, max_coverage_drop,
	visibility, public_reports_disabled, visibility_checked_at, ignore_paths, carryforward_parts, created_at`

// nonNull is a nil-safe array parameter: a nil slice would bind as
// NULL and trip the column's NOT NULL constraint.
func nonNull[E any](s []E) []E {
	if s == nil {
		return []E{}
	}
	return s
}

func (s *Store) DeleteRepo(ctx context.Context, id int64) error {
	return affected(s.pool.Exec(ctx, `DELETE FROM repos WHERE id = $1`, id))
}

func (s *Store) RepoByID(ctx context.Context, id int64) (*store.Repo, error) {
	return s.scanRepo(s.pool.QueryRow(ctx,
		`SELECT `+repoCols+` FROM repos WHERE id = $1`, id))
}

func (s *Store) RepoBySlug(ctx context.Context, forge, slug string) (*store.Repo, error) {
	return s.scanRepo(s.pool.QueryRow(ctx,
		`SELECT `+repoCols+` FROM repos WHERE forge = $1 AND slug = $2`, forge, slug))
}

func (s *Store) RepoByToken(ctx context.Context, token string) (*store.Repo, error) {
	return s.scanRepo(s.pool.QueryRow(ctx,
		`SELECT `+repoCols+` FROM repos WHERE token = $1`, token))
}

func (s *Store) ListRepos(ctx context.Context) ([]*store.Repo, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+repoCols+` FROM repos ORDER BY forge, slug`)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanRepo)
}

func (s *Store) ListWorkspaceRepos(ctx context.Context, forge, prefix string) ([]*store.Repo, error) {
	lo, hi := prefixRange(prefix)
	rows, err := s.pool.Query(ctx, `SELECT `+repoCols+` FROM repos
		WHERE forge = $1 AND `+underPrefix+` ORDER BY forge, slug`, forge, lo, hi)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanRepo)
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

func (s *Store) scanRepo(row rowScanner) (*store.Repo, error) {
	var r store.Repo
	var checkedAt *time.Time // NULL = the forge has never answered
	err := row.Scan(&r.ID, &r.Forge, &r.Slug, &r.Token, &r.DefaultBranch,
		&r.Gate.MinCoverage, &r.Gate.MinDiffCoverage, &r.Gate.MaxCoverageDrop,
		&r.Visibility, &r.PublicReportsDisabled, &checkedAt, &r.IgnorePaths, &r.CarryforwardParts, &r.CreatedAt)
	if checkedAt != nil {
		r.VisibilityCheckedAt = *checkedAt
	}
	if len(r.IgnorePaths) == 0 {
		r.IgnorePaths = nil // an empty array reads back as the zero value
	}
	if len(r.CarryforwardParts) == 0 {
		r.CarryforwardParts = nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

const workspaceCols = `id, forge, prefix, token, default_branch,
	min_coverage, min_diff_coverage, max_coverage_drop, report_retention_days,
	github_installation_id, github_app_broken,
	bitbucket_grant_account, bitbucket_refresh_token, bitbucket_grant_broken,
	gitlab_grant_account, gitlab_refresh_token, gitlab_grant_broken, created_at`

func (s *Store) CreateWorkspace(ctx context.Context, w *store.Workspace) error {
	return s.createWorkspace(ctx, s.pool, w)
}

func (s *Store) createWorkspace(ctx context.Context, db querier, w *store.Workspace) error {
	// The grant lands in its forge's columns; the other forge's stay empty.
	var bb, gl store.Grant
	switch w.Forge {
	case "bitbucket":
		bb = w.Grant
	case "gitlab":
		gl = w.Grant
	}
	sealed, err := s.sealToken(bb.RefreshToken)
	if err != nil {
		return err
	}
	sealedGL, err := s.sealToken(gl.RefreshToken)
	if err != nil {
		return err
	}
	return db.QueryRow(ctx, `
		INSERT INTO workspaces (forge, prefix, token, default_branch,
			min_coverage, min_diff_coverage, max_coverage_drop, report_retention_days,
			github_installation_id, github_app_broken,
			bitbucket_grant_account, bitbucket_refresh_token, bitbucket_grant_broken,
			gitlab_grant_account, gitlab_refresh_token, gitlab_grant_broken)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING id, created_at`,
		w.Forge, w.Prefix, w.Token, w.DefaultBranch,
		w.Gate.MinCoverage, w.Gate.MinDiffCoverage, w.Gate.MaxCoverageDrop, w.ReportRetentionDays,
		w.GitHubInstallationID, w.GitHubAppBroken,
		bb.Account, sealed, bb.Broken,
		gl.Account, sealedGL, gl.Broken,
	).Scan(&w.ID, &w.CreatedAt)
}

func (s *Store) RegisterWorkspace(ctx context.Context, w *store.Workspace, userID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if err := s.createWorkspace(ctx, tx, w); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`,
		w.ID, userID, store.RoleOwner); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateWorkspace replaces the stored row with w's fields — except the
// Bitbucket and GitLab grant columns, which only SetWorkspaceGrant
// touches: the refresh tokens rotate on every use, so a full-row
// write from an earlier read would resurrect an already-invalidated
// token.
func (s *Store) UpdateWorkspace(ctx context.Context, w *store.Workspace) error {
	return affected(s.pool.Exec(ctx, `
		UPDATE workspaces SET forge = $2, prefix = $3, token = $4, default_branch = $5,
			min_coverage = $6, min_diff_coverage = $7, max_coverage_drop = $8,
			report_retention_days = $9, github_installation_id = $10, github_app_broken = $11
		WHERE id = $1`,
		w.ID, w.Forge, w.Prefix, w.Token, w.DefaultBranch,
		w.Gate.MinCoverage, w.Gate.MinDiffCoverage, w.Gate.MaxCoverageDrop,
		w.ReportRetentionDays, w.GitHubInstallationID, w.GitHubAppBroken))
}

func (s *Store) SetWorkspaceGrant(ctx context.Context, workspaceID int64, forge string, g store.Grant) error {
	return s.setWorkspaceGrant(ctx, s.pool, workspaceID, forge, g)
}

// setGrantSQL is the narrow grant write per forge: each forge's grant
// has its own columns, and the forge guard keeps a grant from landing on
// another forge's workspace.
var setGrantSQL = map[string]string{
	"bitbucket": `
		UPDATE workspaces SET bitbucket_grant_account = $2,
			bitbucket_refresh_token = $3, bitbucket_grant_broken = $4
		WHERE id = $1 AND forge = 'bitbucket'`,
	"gitlab": `
		UPDATE workspaces SET gitlab_grant_account = $2,
			gitlab_refresh_token = $3, gitlab_grant_broken = $4
		WHERE id = $1 AND forge = 'gitlab'`,
}

func (s *Store) setWorkspaceGrant(ctx context.Context, q querier, workspaceID int64, forge string, g store.Grant) error {
	sql, ok := setGrantSQL[forge]
	if !ok {
		return store.ErrNotFound
	}
	sealed, err := s.sealToken(g.RefreshToken)
	if err != nil {
		return err
	}
	return affected(q.Exec(ctx, sql, workspaceID, g.Account, sealed, g.Broken))
}

func (s *Store) SetGitHubAppBroken(ctx context.Context, workspaceID, installationID int64, broken bool) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE workspaces SET github_app_broken = $3
		WHERE id = $1 AND forge = 'github' AND github_installation_id = $2 AND github_installation_id <> 0`,
		workspaceID, installationID, broken)
	return err
}

// markGrantBrokenSQL is the flag-only grant write per forge, guarded on
// the grant still being the one that was found dead.
var markGrantBrokenSQL = map[string]string{
	"bitbucket": `
		UPDATE workspaces SET bitbucket_grant_broken = TRUE
		WHERE id = $1 AND forge = 'bitbucket' AND bitbucket_grant_account = $2
			AND bitbucket_grant_account <> '' AND bitbucket_refresh_token <> ''`,
	"gitlab": `
		UPDATE workspaces SET gitlab_grant_broken = TRUE
		WHERE id = $1 AND forge = 'gitlab' AND gitlab_grant_account = $2
			AND gitlab_grant_account <> '' AND gitlab_refresh_token <> ''`,
}

func (s *Store) MarkWorkspaceGrantBroken(ctx context.Context, workspaceID int64, forge, account string) error {
	sql, ok := markGrantBrokenSQL[forge]
	if !ok {
		return store.ErrNotFound
	}
	_, err := s.pool.Exec(ctx, sql, workspaceID, account)
	return err
}

func (s *Store) DeleteWorkspace(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The workspace prefix decides which repos belong to it — repos carry
	// no workspace_id, the tie is the slug prefix on the same forge.
	// Delete those repos first; uploads, upload_files and
	// commit_reports cascade off repos(id). Membership rows cascade off
	// the workspace row below.
	var forge, prefix string
	if err := tx.QueryRow(ctx,
		`SELECT forge, prefix FROM workspaces WHERE id = $1`, id).Scan(&forge, &prefix); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		return err
	}
	lo, hi := prefixRange(prefix)
	if _, err := tx.Exec(ctx,
		`DELETE FROM repos WHERE forge = $1 AND `+underPrefix, forge, lo, hi); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// underPrefix matches the slugs below a workspace prefix, given the bounds
// prefixRange returns as $2 and $3: a byte-wise range, which
// repos_forge_slug_c_idx serves where a LIKE pattern would scan the table.
const underPrefix = `slug COLLATE "C" >= $2 AND slug COLLATE "C" < $3`

// prefixRange bounds the slugs that start with prefix + "/": in byte
// order they sort from prefix + "/" up to, not including, prefix + "0",
// '0' being the byte after '/'. No character needs escaping, unlike in a
// LIKE pattern.
func prefixRange(prefix string) (lo, hi string) {
	return prefix + "/", prefix + "0"
}

func (s *Store) WorkspaceByPrefix(ctx context.Context, forge, prefix string) (*store.Workspace, error) {
	return s.workspaceByPrefix(ctx, s.pool, forge, prefix)
}

func (s *Store) workspaceByPrefix(ctx context.Context, q querier, forge, prefix string) (*store.Workspace, error) {
	return s.scanWorkspace(q.QueryRow(ctx,
		`SELECT `+workspaceCols+` FROM workspaces WHERE forge = $1 AND prefix = $2`, forge, prefix))
}

// WithGrantLock runs fn inside a transaction holding a transaction-scoped
// advisory lock keyed by the workspace, so a grant refresh serializes
// across all server instances sharing the database — the cross-process
// guarantee a rolling deploy needs, since Bitbucket and GitLab rotate the
// refresh token on every use. fn's read of the stored token and its write
// of the rotated one go through the locked transaction's own connection,
// so a burst of cold-cache uploads of one workspace cannot deadlock the
// pool the way a lock-on-one-connection, query-on-another design would
// (see WithCommitReportTx). The lock is released when the transaction
// ends, on commit or rollback.
func (s *Store) WithGrantLock(ctx context.Context, workspaceID int64, fn func(context.Context, store.GrantTx) error) error {
	return s.withAdvisoryLock(ctx, advisoryKey("grant", workspaceID, ""), func(tx pgx.Tx) error {
		return fn(ctx, &grantTx{s: s, tx: tx})
	})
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

// grantTx binds a refresh's token read and rotated-token write to one
// locked transaction. It satisfies store.GrantTx.
type grantTx struct {
	s  *Store
	tx pgx.Tx
}

func (g *grantTx) WorkspaceByPrefix(ctx context.Context, forge, prefix string) (*store.Workspace, error) {
	return g.s.workspaceByPrefix(ctx, g.tx, forge, prefix)
}

func (g *grantTx) SetWorkspaceGrant(ctx context.Context, workspaceID int64, forge string, grant store.Grant) error {
	return g.s.setWorkspaceGrant(ctx, g.tx, workspaceID, forge, grant)
}

func (s *Store) WorkspaceByToken(ctx context.Context, token string) (*store.Workspace, error) {
	return s.scanWorkspace(s.pool.QueryRow(ctx,
		`SELECT `+workspaceCols+` FROM workspaces WHERE token = $1`, token))
}

func (s *Store) ListWorkspaces(ctx context.Context) ([]*store.Workspace, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+workspaceCols+` FROM workspaces ORDER BY forge, prefix`)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanWorkspace)
}

func (s *Store) scanWorkspace(row rowScanner) (*store.Workspace, error) {
	var w store.Workspace
	var bb, gl store.Grant
	var sealedRefresh, sealedGLRefresh string
	err := row.Scan(&w.ID, &w.Forge, &w.Prefix, &w.Token, &w.DefaultBranch,
		&w.Gate.MinCoverage, &w.Gate.MinDiffCoverage, &w.Gate.MaxCoverageDrop, &w.ReportRetentionDays,
		&w.GitHubInstallationID, &w.GitHubAppBroken,
		&bb.Account, &sealedRefresh, &bb.Broken,
		&gl.Account, &sealedGLRefresh, &gl.Broken, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Only the workspace's own forge's columns carry its grant.
	var sealed string
	switch w.Forge {
	case "bitbucket":
		w.Grant, sealed = bb, sealedRefresh
	case "gitlab":
		w.Grant, sealed = gl, sealedGLRefresh
	}
	if token, ok := s.openToken(sealed); ok {
		w.Grant.RefreshToken = token
	} else {
		// Undecryptable (key rotated away, or missing): surface as a
		// broken connection instead of failing every workspace read.
		w.Grant.Broken = true
	}
	return &w, nil
}

func (s *Store) SetUserMemberships(ctx context.Context, userID int64, memberships []store.Membership) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// Drop memberships the forge no longer reports. An empty set matches
	// every row (<> ALL of nothing is true), clearing the user entirely.
	ids := make([]int64, len(memberships))
	for i, m := range memberships {
		ids[i] = m.WorkspaceID
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM workspace_members WHERE user_id = $1 AND workspace_id <> ALL($2)`,
		userID, ids); err != nil {
		return err
	}
	// Add the current set; a row that already exists only has its role
	// brought up to date, so a same-set re-sync leaves nothing changed.
	for _, m := range memberships {
		if _, err := tx.Exec(ctx,
			`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)
				ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = EXCLUDED.role`,
			m.WorkspaceID, userID, m.Role); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ListMembershipsForUser(ctx context.Context, userID int64) ([]store.Membership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT workspace_id, role FROM workspace_members
		WHERE user_id = $1 ORDER BY workspace_id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]store.Membership(nil), rows, pgx.RowToStructByPos[store.Membership])
}

func (s *Store) ListWorkspacesForUser(ctx context.Context, userID int64) ([]*store.Workspace, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+workspaceCols+` FROM workspaces
		WHERE id IN (SELECT workspace_id FROM workspace_members WHERE user_id = $1)
		ORDER BY forge, prefix`, userID)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanWorkspace)
}

const userCols = `id, forge, forge_uuid, email, display_name,
	COALESCE(forge_workspaces, 'null'::jsonb), COALESCE(forge_owned_workspaces, 'null'::jsonb),
	created_at, last_login_at`

func (s *Store) UpsertUser(ctx context.Context, u *store.User) error {
	// The forge workspace snapshot is replaced wholesale: the identity
	// fetch either succeeded as a whole or failed the login, so an empty
	// list here is the forge's answer, not a partial read.
	wss, err := marshalStrings(u.ForgeWorkspaces)
	if err != nil {
		return err
	}
	owned, err := marshalStrings(u.ForgeOwnedWorkspaces)
	if err != nil {
		return err
	}
	return s.pool.QueryRow(ctx, `
		INSERT INTO users (forge, forge_uuid, email, display_name, forge_workspaces, forge_owned_workspaces)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (forge, forge_uuid) DO UPDATE
			SET email = EXCLUDED.email,
				display_name = EXCLUDED.display_name,
				forge_workspaces = EXCLUDED.forge_workspaces,
				forge_owned_workspaces = EXCLUDED.forge_owned_workspaces,
				last_login_at = now()
		RETURNING id, created_at, last_login_at`,
		u.Forge, u.ForgeUUID, u.Email, u.DisplayName, wss, owned,
	).Scan(&u.ID, &u.CreatedAt, &u.LastLoginAt)
}

func marshalStrings(ss []string) ([]byte, error) {
	if len(ss) == 0 {
		return nil, nil
	}
	return json.Marshal(ss)
}

func (s *Store) UserByID(ctx context.Context, id int64) (*store.User, error) {
	return s.scanUser(s.pool.QueryRow(ctx,
		`SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

func (s *Store) ListUsers(ctx context.Context) ([]*store.User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUser)
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	// Sessions, MCP tokens and authorization codes go with the user via
	// ON DELETE CASCADE.
	return affected(s.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id))
}

func (s *Store) scanUser(row rowScanner) (*store.User, error) {
	var u store.User
	var wss, owned []byte
	err := row.Scan(&u.ID, &u.Forge, &u.ForgeUUID, &u.Email, &u.DisplayName,
		&wss, &owned, &u.CreatedAt, &u.LastLoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := unmarshalStrings(wss, &u.ForgeWorkspaces); err != nil {
		return nil, fmt.Errorf("user %d: bad forge_workspaces: %w", u.ID, err)
	}
	if err := unmarshalStrings(owned, &u.ForgeOwnedWorkspaces); err != nil {
		return nil, fmt.Errorf("user %d: bad forge_owned_workspaces: %w", u.ID, err)
	}
	return &u, nil
}

// unmarshalStrings is marshalStrings' inverse: a NULL column (read as
// "null") leaves dst nil.
func unmarshalStrings(raw []byte, dst *[]string) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func (s *Store) CreateSession(ctx context.Context, sess *store.Session) error {
	return s.pool.QueryRow(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, $2, $3)
		RETURNING created_at`,
		sess.TokenHash, sess.UserID, sess.ExpiresAt,
	).Scan(&sess.CreatedAt)
}

func (s *Store) UserBySession(ctx context.Context, tokenHash string) (*store.User, error) {
	// Expired sessions are simply never matched; rows are cleaned up lazily
	// when the same token is presented again.
	u, err := s.scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userCols+` FROM users
		WHERE id = (SELECT user_id FROM sessions WHERE token_hash = $1 AND expires_at > now())`,
		tokenHash))
	if errors.Is(err, store.ErrNotFound) {
		_, _ = s.pool.Exec(ctx,
			`DELETE FROM sessions WHERE token_hash = $1 AND expires_at <= now()`, tokenHash)
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	return affected(s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash))
}

func (s *Store) CreateOAuthCode(ctx context.Context, c *store.OAuthCode) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_codes (code_hash, user_id, client_id, redirect_uri, code_challenge, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		c.CodeHash, c.UserID, c.ClientID, c.RedirectURI, c.CodeChallenge, c.ExpiresAt)
	return err
}

func (s *Store) ConsumeOAuthCode(ctx context.Context, codeHash string) (*store.OAuthCode, error) {
	// The delete is the claim: of two exchanges racing on one code, one
	// gets the row and the other nothing. An expired code is deleted all
	// the same and answers as absent.
	var c store.OAuthCode
	err := s.pool.QueryRow(ctx, `
		DELETE FROM oauth_codes WHERE code_hash = $1
		RETURNING code_hash, user_id, client_id, redirect_uri, code_challenge, expires_at`,
		codeHash).Scan(&c.CodeHash, &c.UserID, &c.ClientID, &c.RedirectURI, &c.CodeChallenge, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !c.ExpiresAt.After(time.Now()) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) CreateMCPToken(ctx context.Context, t *store.MCPToken) error {
	return s.pool.QueryRow(ctx, `
		INSERT INTO mcp_tokens (token_hash, user_id, client_name, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING created_at`,
		t.TokenHash, t.UserID, t.ClientName, t.ExpiresAt,
	).Scan(&t.CreatedAt)
}

func (s *Store) UserByMCPToken(ctx context.Context, tokenHash string) (*store.User, error) {
	u, err := s.scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userCols+` FROM users
		WHERE id = (SELECT user_id FROM mcp_tokens WHERE token_hash = $1 AND expires_at > now())`,
		tokenHash))
	if errors.Is(err, store.ErrNotFound) {
		_, _ = s.pool.Exec(ctx,
			`DELETE FROM mcp_tokens WHERE token_hash = $1 AND expires_at <= now()`, tokenHash)
	}
	return u, err
}

func (s *Store) CreateUpload(ctx context.Context, u *store.Upload, files []*store.UploadFile) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var diffCov []byte
	if u.DiffCoverage != nil {
		if diffCov, err = json.Marshal(u.DiffCoverage); err != nil {
			return err
		}
	}
	meta, err := marshalUploadMeta(u.Meta)
	if err != nil {
		return err
	}
	gate, err := marshalGate(u.Gate)
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO uploads (repo_id, commit_sha, branch, pr_id, format,
			total_pct, covered_stmts, total_stmts, raw_blob_key, diff_coverage, gate_failed, gate_base_pct, gate, path_prefix, part, meta)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING id, created_at`,
		u.RepoID, u.CommitSHA, u.Branch, u.PRID, u.Format,
		u.TotalPct, u.CoveredStmts, u.TotalStmts, u.RawBlobKey, diffCov, u.GateFailed, u.GateBasePct, gate, u.PathPrefix, u.Part, meta,
	).Scan(&u.ID, &u.CreatedAt)
	if err != nil {
		return err
	}

	// One COPY for all files instead of an INSERT round trip per file. The
	// marshalled blocks bind as raw JSON bytes, as they did with INSERT.
	rowsIn := make([][]any, 0, len(files))
	for _, f := range files {
		f.UploadID = u.ID
		blocks, err := json.Marshal(f.Blocks)
		if err != nil {
			return err
		}
		rowsIn = append(rowsIn, []any{f.UploadID, f.Path, f.Pct, f.CoveredStmts, f.TotalStmts, blocks})
	}
	if len(rowsIn) > 0 {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"upload_files"},
			[]string{"upload_id", "path", "pct", "covered_stmts", "total_stmts", "blocks"},
			pgx.CopyFromRows(rowsIn)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

const uploadCols = `id, repo_id, commit_sha, branch, pr_id, format,
	total_pct, covered_stmts, total_stmts, raw_blob_key, diff_coverage, gate_failed, gate_base_pct, gate, path_prefix, part, created_at, meta`

// marshalUploadMeta encodes upload provenance for storage, returning nil
// (SQL NULL) when nothing was captured so empty uploads stay compact.
func marshalUploadMeta(m store.UploadMeta) ([]byte, error) {
	if (m == store.UploadMeta{}) {
		return nil, nil
	}
	return json.Marshal(m)
}

func (s *Store) Upload(ctx context.Context, id int64) (*store.Upload, error) {
	return s.scanUpload(s.pool.QueryRow(ctx,
		`SELECT `+uploadCols+` FROM uploads WHERE id = $1`, id))
}

func (s *Store) ListUploads(ctx context.Context, repoID int64, offset, limit int) ([]*store.Upload, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+uploadCols+` FROM uploads WHERE repo_id = $1 ORDER BY id DESC OFFSET $2 LIMIT $3`,
		repoID, offset, limitArg(limit))
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUpload)
}

func (s *Store) ListBranchUploads(ctx context.Context, repoID int64, branch string, offset, limit int) ([]*store.Upload, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+uploadCols+` FROM uploads
		 WHERE repo_id = $1 AND branch = $2 ORDER BY id DESC OFFSET $3 LIMIT $4`,
		repoID, branch, offset, limitArg(limit))
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUpload)
}

func (s *Store) RecentBranches(ctx context.Context, repoID int64, scan int) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT branch FROM (
			SELECT branch FROM uploads WHERE repo_id = $1 ORDER BY id DESC LIMIT $2
		 ) recent GROUP BY branch ORDER BY branch COLLATE "C"`,
		repoID, limitArg(scan))
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]string(nil), rows, pgx.RowTo[string])
}

func (s *Store) LatestPassedUpload(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.Upload, error) {
	return s.scanUpload(s.pool.QueryRow(ctx,
		`SELECT `+uploadCols+` FROM uploads
		 WHERE repo_id = $1 AND branch = $2 AND pr_id = '' AND NOT gate_failed
		   AND ($3 = 0 OR id < $3) AND commit_sha <> $4
		 ORDER BY id DESC LIMIT 1`,
		repoID, branch, beforeID, excludeCommit))
}

func (s *Store) scanUpload(row rowScanner) (*store.Upload, error) {
	var u store.Upload
	var diffCov, meta, gate []byte
	err := row.Scan(&u.ID, &u.RepoID, &u.CommitSHA, &u.Branch, &u.PRID, &u.Format,
		&u.TotalPct, &u.CoveredStmts, &u.TotalStmts, &u.RawBlobKey, &diffCov, &u.GateFailed, &u.GateBasePct, &gate, &u.PathPrefix, &u.Part, &u.CreatedAt, &meta)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(diffCov) > 0 {
		if err := json.Unmarshal(diffCov, &u.DiffCoverage); err != nil {
			return nil, fmt.Errorf("upload %d: bad diff_coverage: %w", u.ID, err)
		}
	}
	if len(meta) > 0 {
		if err := json.Unmarshal(meta, &u.Meta); err != nil {
			return nil, fmt.Errorf("upload %d: bad meta: %w", u.ID, err)
		}
	}
	if u.Gate, err = unmarshalGate(gate); err != nil {
		return nil, fmt.Errorf("upload %d: bad gate: %w", u.ID, err)
	}
	return &u, nil
}

func (s *Store) UploadFiles(ctx context.Context, uploadID int64) ([]*store.UploadFile, error) {
	return uploadFiles(ctx, s.pool, uploadID)
}

func uploadFiles(ctx context.Context, q querier, uploadID int64) ([]*store.UploadFile, error) {
	return queryUploadFiles(ctx, q, `
		SELECT upload_id, path, pct, covered_stmts, total_stmts, blocks
		FROM upload_files WHERE upload_id = $1 ORDER BY path`, uploadID)
}

func (s *Store) PartFiles(ctx context.Context, uploadIDs []int64) ([]*store.UploadFile, error) {
	return partFiles(ctx, s.pool, uploadIDs)
}

func partFiles(ctx context.Context, q querier, uploadIDs []int64) ([]*store.UploadFile, error) {
	return queryUploadFiles(ctx, q, `
		SELECT upload_id, path, pct, covered_stmts, total_stmts, blocks
		FROM upload_files WHERE upload_id = ANY($1)`, uploadIDs)
}

func (s *Store) UploadFile(ctx context.Context, uploadID int64, path string) (*store.UploadFile, error) {
	files, err := queryUploadFiles(ctx, s.pool, `
		SELECT upload_id, path, pct, covered_stmts, total_stmts, blocks
		FROM upload_files WHERE upload_id = $1 AND path = $2`, uploadID, path)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, store.ErrNotFound
	}
	return files[0], nil
}

// blocksColumn decodes upload_files.blocks as pgx reads it: as a
// pgtype.BytesScanner it gets the row's bytes in place, where a []byte
// destination would copy every file's blocks first. Nothing it decodes
// keeps a reference to them.
type blocksColumn struct{ dst *[]profile.Block }

func (c blocksColumn) ScanBytes(src []byte) error {
	blocks, err := profile.UnmarshalBlocks(src)
	if err != nil {
		return fmt.Errorf("bad blocks: %w", err)
	}
	*c.dst = blocks
	return nil
}

// queryUploadFiles runs a query over upload_files' columns and decodes
// every row's blocks.
func queryUploadFiles(ctx context.Context, q querier, sql string, args ...any) ([]*store.UploadFile, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.UploadFile
	for rows.Next() {
		var f store.UploadFile
		if err := rows.Scan(&f.UploadID, &f.Path, &f.Pct, &f.CoveredStmts, &f.TotalStmts, blocksColumn{&f.Blocks}); err != nil {
			return nil, fmt.Errorf("upload %d file %s: %w", f.UploadID, f.Path, err)
		}
		out = append(out, &f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		// Distinguish "upload has no files" from "upload does not exist"
		// is not needed by callers; return empty slice.
		out = []*store.UploadFile{}
	}
	return out, nil
}

// LatestUploadsPerPart returns the newest upload of each distinct part for a
// commit — the inputs to the merged report. DISTINCT ON keeps only the
// highest id per part, so a re-uploaded part supersedes its predecessors.
func (s *Store) LatestUploadsPerPart(ctx context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	return s.latestUploadsPerPart(ctx, s.pool, repoID, commitSHA)
}

// CommitParts returns the distinct part names for a commit, reading only the
// part column — the parts cap needs a count and a membership test, not the
// full upload rows (which carry blocks and diff-coverage JSON).
func (s *Store) CommitParts(ctx context.Context, repoID int64, commitSHA string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT part FROM uploads WHERE repo_id = $1 AND commit_sha = $2`,
		repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]string(nil), rows, pgx.RowTo[string])
}

func (s *Store) latestUploadsPerPart(ctx context.Context, q querier, repoID int64, commitSHA string) ([]*store.Upload, error) {
	rows, err := q.Query(ctx,
		`SELECT DISTINCT ON (part) `+uploadCols+` FROM uploads
		 WHERE repo_id = $1 AND commit_sha = $2
		 ORDER BY part, id DESC`,
		repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUpload)
}

// ReportUploads returns the commit's latest upload of each part and the
// uploads its report carries forward, in one round trip. A carried upload
// whose part the commit has since uploaded itself is left out, so a read
// between that upload and its recompute never counts the part twice.
func (s *Store) ReportUploads(ctx context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	return s.reportUploads(ctx, s.pool, repoID, commitSHA)
}

func (s *Store) reportUploads(ctx context.Context, q querier, repoID int64, commitSHA string) ([]*store.Upload, error) {
	rows, err := q.Query(ctx,
		`WITH own AS (
			SELECT DISTINCT ON (part) `+uploadCols+` FROM uploads
			WHERE repo_id = $1 AND commit_sha = $2
			ORDER BY part, id DESC
		 )
		 SELECT `+uploadCols+` FROM own
		 UNION ALL
		 SELECT `+uploadCols+` FROM uploads
		 WHERE repo_id = $1
		   AND id IN (SELECT unnest(carried_upload_ids) FROM commit_reports WHERE repo_id = $1 AND commit_sha = $2)
		   AND part NOT IN (SELECT part FROM own)
		 ORDER BY id`,
		repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUpload)
}

// CarrySources finds every part in one statement: the newest depth
// reports on the branch before the commit's (commit_reports_repo_branch_idx),
// each one's own uploads and carried ones of the parts asked for, and per
// part the first by report — newest first, its own upload before a carried
// one, its latest own upload first.
func (s *Store) CarrySources(ctx context.Context, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*store.Upload, error) {
	return s.carrySources(ctx, s.pool, repoID, branch, commitSHA, parts, depth)
}

func (s *Store) carrySources(ctx context.Context, q querier, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*store.Upload, error) {
	rows, err := q.Query(ctx,
		`WITH recent AS (
			SELECT id, commit_sha, carried_upload_ids FROM commit_reports
			WHERE repo_id = $1 AND branch = $2 AND commit_sha <> $3
			  AND id < COALESCE((SELECT id FROM commit_reports WHERE repo_id = $1 AND commit_sha = $3), 9223372036854775807)
			  AND (pr_id = '' OR $2 <> (SELECT default_branch FROM repos WHERE id = $1))
			ORDER BY id DESC LIMIT $5
		 ), found AS (
			SELECT DISTINCT ON (u.part) u.id FROM recent r
			CROSS JOIN LATERAL (
				SELECT id, part, false AS carried FROM uploads
				WHERE repo_id = $1 AND commit_sha = r.commit_sha AND part = ANY($4)
				UNION ALL
				SELECT id, part, true FROM uploads
				WHERE repo_id = $1 AND id = ANY(r.carried_upload_ids) AND part = ANY($4)
			) u
			ORDER BY u.part, r.id DESC, u.carried, u.id DESC
		 )
		 SELECT `+uploadCols+` FROM uploads WHERE id IN (SELECT id FROM found)`,
		repoID, branch, commitSHA, parts, depth)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUpload)
}

// WithCommitReportTx runs fn inside a transaction that holds a
// transaction-scoped Postgres advisory lock keyed by the commit, so the
// recompute of one commit's merged report serializes across all server
// instances sharing the database. Every query fn issues through the passed
// CommitTx runs on that same transaction's single connection — critically,
// the lock does not tie up one pooled connection while the reads reach for a
// second, which would deadlock the pool under enough concurrent uploads of
// one commit. pg_advisory_xact_lock releases automatically when the
// transaction ends, on commit or rollback. Different commits hash to
// different keys and never contend (a collision only costs an occasional
// extra wait, never correctness).
func (s *Store) WithCommitReportTx(ctx context.Context, repoID int64, commitSHA string, fn func(context.Context, store.CommitTx) error) error {
	return s.withAdvisoryLock(ctx, advisoryKey("recompute", repoID, commitSHA), func(tx pgx.Tx) error {
		return fn(ctx, &commitReportTx{s: s, tx: tx})
	})
}

// commitReportTx binds the recompute's reads and upsert to one locked
// transaction. It satisfies store.CommitTx.
type commitReportTx struct {
	s  *Store
	tx pgx.Tx
}

func (c *commitReportTx) LatestUploadsPerPart(ctx context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	return c.s.latestUploadsPerPart(ctx, c.tx, repoID, commitSHA)
}

func (c *commitReportTx) ReportUploads(ctx context.Context, repoID int64, commitSHA string) ([]*store.Upload, error) {
	return c.s.reportUploads(ctx, c.tx, repoID, commitSHA)
}

func (c *commitReportTx) PartFiles(ctx context.Context, uploadIDs []int64) ([]*store.UploadFile, error) {
	return partFiles(ctx, c.tx, uploadIDs)
}

func (c *commitReportTx) LatestPassedCommitReport(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.CommitReport, error) {
	return c.s.latestPassedCommitReport(ctx, c.tx, repoID, branch, beforeID, excludeCommit)
}

func (c *commitReportTx) CarrySources(ctx context.Context, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*store.Upload, error) {
	return c.s.carrySources(ctx, c.tx, repoID, branch, commitSHA, parts, depth)
}

func (c *commitReportTx) BranchBuild(ctx context.Context, repoID int64, commitSHA, branch string) (int64, error) {
	var id int64
	err := c.tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM uploads
		 WHERE repo_id = $1 AND commit_sha = $2 AND branch = $3 AND pr_id = ''`,
		repoID, commitSHA, branch).Scan(&id)
	return id, err
}

func (c *commitReportTx) UpsertCommitReport(ctx context.Context, cr *store.CommitReport) error {
	return c.s.upsertCommitReport(ctx, c.tx, cr)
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

const commitReportCols = `id, repo_id, commit_sha, branch, pr_id, total_pct,
	covered_stmts, total_stmts, gate_failed, gate_base_pct, gate, diff_coverage, part_count, upload_id,
	carried_upload_ids, created_at, updated_at`

func (s *Store) UpsertCommitReport(ctx context.Context, cr *store.CommitReport) error {
	return s.upsertCommitReport(ctx, s.pool, cr)
}

func (s *Store) upsertCommitReport(ctx context.Context, q querier, cr *store.CommitReport) error {
	var diffCov []byte
	if cr.DiffCoverage != nil {
		var err error
		if diffCov, err = json.Marshal(cr.DiffCoverage); err != nil {
			return err
		}
	}
	gate, err := marshalGate(cr.Gate)
	if err != nil {
		return err
	}
	// The first-seen created_at survives the conflict update; only the
	// derived fields and updated_at move.
	return q.QueryRow(ctx, `
		INSERT INTO commit_reports (repo_id, commit_sha, branch, pr_id, total_pct,
			covered_stmts, total_stmts, gate_failed, gate_base_pct, gate, diff_coverage, part_count, upload_id,
			carried_upload_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (repo_id, commit_sha) DO UPDATE SET
			branch = EXCLUDED.branch,
			pr_id = EXCLUDED.pr_id,
			total_pct = EXCLUDED.total_pct,
			covered_stmts = EXCLUDED.covered_stmts,
			total_stmts = EXCLUDED.total_stmts,
			gate_failed = EXCLUDED.gate_failed,
			gate_base_pct = EXCLUDED.gate_base_pct,
			gate = EXCLUDED.gate,
			diff_coverage = EXCLUDED.diff_coverage,
			part_count = EXCLUDED.part_count,
			upload_id = EXCLUDED.upload_id,
			carried_upload_ids = EXCLUDED.carried_upload_ids,
			updated_at = now()
		RETURNING id, created_at, updated_at`,
		cr.RepoID, cr.CommitSHA, cr.Branch, cr.PRID, cr.TotalPct,
		cr.CoveredStmts, cr.TotalStmts, cr.GateFailed, cr.GateBasePct, gate, diffCov, cr.PartCount, cr.UploadID,
		nonNull(cr.CarriedUploadIDs),
	).Scan(&cr.ID, &cr.CreatedAt, &cr.UpdatedAt)
}

func (s *Store) CommitReport(ctx context.Context, repoID int64, commitSHA string) (*store.CommitReport, error) {
	return s.scanCommitReport(s.pool.QueryRow(ctx,
		`SELECT `+commitReportCols+` FROM commit_reports WHERE repo_id = $1 AND commit_sha = $2`,
		repoID, commitSHA))
}

func (s *Store) LatestPassedCommitReport(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.CommitReport, error) {
	return s.latestPassedCommitReport(ctx, s.pool, repoID, branch, beforeID, excludeCommit)
}

func (s *Store) latestPassedCommitReport(ctx context.Context, q querier, repoID int64, branch string, beforeID int64, excludeCommit string) (*store.CommitReport, error) {
	return s.scanCommitReport(q.QueryRow(ctx,
		`SELECT `+commitReportCols+` FROM commit_reports
		 WHERE repo_id = $1 AND branch = $2 AND commit_sha <> $3 AND NOT gate_failed
		   AND pr_id = '' AND ($4 = 0 OR id < $4)
		 ORDER BY id DESC LIMIT 1`,
		repoID, branch, excludeCommit, beforeID))
}

// ClaimPush takes the commit's push lease in one statement, so claims
// from both tasks of a rolling deploy serialize on the report row's lock
// for that statement only — never across the forge calls. A free lease
// (none, or lapsed) is taken; a held one is left as it is, and the claim
// writes nothing.
func (s *Store) ClaimPush(ctx context.Context, repoID int64, commitSHA string, version int64, lease time.Duration) (store.PushClaim, time.Time, error) {
	var free bool
	var until *time.Time
	err := s.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT push_lease_until IS NULL OR push_lease_until <= now() AS free
			FROM commit_reports
			WHERE repo_id = $1 AND commit_sha = $2 AND status_pushed_version <= $3
			FOR UPDATE
		), taken AS (
			UPDATE commit_reports c SET push_lease_until = now() + make_interval(secs => $4)
			FROM cur
			WHERE cur.free AND c.repo_id = $1 AND c.commit_sha = $2
			RETURNING c.push_lease_until
		)
		SELECT cur.free, (SELECT push_lease_until FROM taken) FROM cur`,
		repoID, commitSHA, version, lease.Seconds()).Scan(&free, &until)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return store.PushSuperseded, time.Time{}, nil // no report, or a newer push landed
	case err != nil:
		return 0, time.Time{}, err
	case free && until != nil:
		return store.PushClaimed, *until, nil
	default:
		return store.PushQueued, time.Time{}, nil
	}
}

// FinishPush records the version, releases the lease if it is still the
// caller's (its expiry is the token) and says whether the commit has a
// newer upload, all in one statement.
func (s *Store) FinishPush(ctx context.Context, repoID int64, commitSHA string, version int64, lease time.Time, pushed bool) (bool, error) {
	var again bool
	err := s.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT push_lease_until IS NOT DISTINCT FROM $4::timestamptz AS mine
			FROM commit_reports
			WHERE repo_id = $1 AND commit_sha = $2
			FOR UPDATE
		)
		UPDATE commit_reports c SET
			status_pushed_version = CASE WHEN $5 THEN GREATEST(c.status_pushed_version, $3) ELSE c.status_pushed_version END,
			push_lease_until = CASE WHEN cur.mine THEN NULL ELSE c.push_lease_until END
		FROM cur
		WHERE c.repo_id = $1 AND c.commit_sha = $2
		RETURNING cur.mine AND EXISTS (
			SELECT 1 FROM uploads u WHERE u.repo_id = $1 AND u.commit_sha = $2 AND u.id > $3)`,
		repoID, commitSHA, version, lease, pushed).Scan(&again)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // the report is gone
	}
	return again, err
}

func (s *Store) ClaimTokenlessUpload(ctx context.Context, repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO tokenless_claims (repo_id, kind, run_id, run_attempt, part)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		repoID, string(kind), runID, runAttempt, part)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) ReleaseTokenlessUpload(ctx context.Context, repoID int64, kind store.ClaimKind, runID, runAttempt int64, part string) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM tokenless_claims
		 WHERE repo_id = $1 AND kind = $2 AND run_id = $3 AND run_attempt = $4 AND part = $5`,
		repoID, string(kind), runID, runAttempt, part)
	return err
}

// keptOnDefault is true, in an upsert of test_runs, when the stored run is
// its repo's default-branch build — which a later upload of the same
// commit's part from another branch or a PR must not move.
const keptOnDefault = `(test_runs.pr_id = '' AND test_runs.branch = (SELECT default_branch FROM repos WHERE id = test_runs.repo_id))`

func (s *Store) ReplaceTestRun(ctx context.Context, run *store.TestRun, cases []store.TestCase) error {
	run.Count(cases)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// The upsert locks an existing run's row, so concurrent uploads of one
	// part replace its cases one after the other: the last to commit wins
	// whole, never a mix.
	err = tx.QueryRow(ctx, `
		INSERT INTO test_runs (repo_id, commit_sha, branch, pr_id, part, cases, failed, skipped)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (repo_id, commit_sha, part) DO UPDATE SET
			branch = CASE WHEN `+keptOnDefault+` THEN test_runs.branch ELSE EXCLUDED.branch END,
			pr_id = CASE WHEN `+keptOnDefault+` THEN test_runs.pr_id ELSE EXCLUDED.pr_id END,
			cases = EXCLUDED.cases, failed = EXCLUDED.failed, skipped = EXCLUDED.skipped,
			updated_at = now()
		RETURNING id, branch, pr_id, updated_at`,
		run.RepoID, run.CommitSHA, run.Branch, run.PRID, run.Part, run.Cases, run.Failed, run.Skipped,
	).Scan(&run.ID, &run.Branch, &run.PRID, &run.UpdatedAt)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM test_cases WHERE run_id = $1`, run.ID); err != nil {
		return err
	}
	// Rows are encoded as the COPY goes, not built up front: an upload may
	// carry a hundred thousand cases.
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"test_cases"},
		[]string{"run_id", "suite", "name", "duration_us", "outcome", "message"},
		pgx.CopyFromSlice(len(cases), func(i int) ([]any, error) {
			c := cases[i]
			return []any{run.ID, c.Suite, c.Name, c.Duration.Microseconds(), string(c.Outcome), c.Message}, nil
		})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CommitTestParts(ctx context.Context, repoID int64, commitSHA string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT part FROM test_runs WHERE repo_id = $1 AND commit_sha = $2`,
		repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]string(nil), rows, pgx.RowTo[string])
}

func (s *Store) SlowestTests(ctx context.Context, repoID int64, branch string, limit int) (*store.TestSnapshot, error) {
	// The latest tested commit is the one of the branch's newest run, with
	// ListBranchCommitReports' rule for PR builds; every part of it counts.
	rows, err := s.pool.Query(ctx, `
		SELECT id, commit_sha, cases, failed, skipped, updated_at FROM test_runs
		WHERE repo_id = $1 AND commit_sha = (
			SELECT commit_sha FROM test_runs
			WHERE repo_id = $1 AND branch = $2
			  AND (pr_id = '' OR $2 <> (SELECT default_branch FROM repos WHERE id = $1))
			ORDER BY id DESC LIMIT 1)`,
		repoID, branch)
	if err != nil {
		return nil, err
	}
	snap := &store.TestSnapshot{}
	var (
		runIDs []int64
		run    store.TestRun
	)
	_, err = pgx.ForEachRow(rows, []any{&run.ID, &snap.CommitSHA, &run.Cases, &run.Failed, &run.Skipped, &run.UpdatedAt}, func() error {
		runIDs = append(runIDs, run.ID)
		snap.Add(&run)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(runIDs) == 0 {
		return nil, store.ErrNotFound
	}
	// Each part's slowest come from its own index range, (run_id,
	// duration_us DESC), and only those are merged: ordering all of a
	// commit's cases by duration would read every one of them, up to a
	// hundred thousand a part, on every view of the page. COLLATE "C"
	// breaks duration ties in byte order, whatever the database's
	// collation, as the in-memory store does.
	rows, err = s.pool.Query(ctx, `
		SELECT c.suite, c.name, c.duration_us, c.outcome, c.message
		FROM unnest($1::bigint[]) AS r(id)
		CROSS JOIN LATERAL (
			SELECT suite, name, duration_us, outcome, message FROM test_cases
			WHERE run_id = r.id
			ORDER BY duration_us DESC, suite COLLATE "C", name COLLATE "C"
			LIMIT $2
		) c
		ORDER BY c.duration_us DESC, c.suite COLLATE "C", c.name COLLATE "C"
		LIMIT $2`,
		runIDs, limitArg(limit))
	if err != nil {
		return nil, err
	}
	snap.Slowest, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.TestCase, error) {
		var c store.TestCase
		var us int64
		err := row.Scan(&c.Suite, &c.Name, &us, &c.Outcome, &c.Message)
		c.Duration = time.Duration(us) * time.Microsecond
		return c, err
	})
	if err != nil {
		return nil, err
	}
	return snap, nil
}

func (s *Store) ListBranchCommitReports(ctx context.Context, repoID int64, branch string, limit int) ([]*store.CommitReport, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+commitReportCols+` FROM commit_reports
		 WHERE repo_id = $1 AND branch = $2
		   AND (pr_id = '' OR $2 <> (SELECT default_branch FROM repos WHERE id = $1))
		 ORDER BY id DESC LIMIT $3`,
		repoID, branch, limitArg(limit))
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanCommitReport)
}

// defaultBranchCols is commitReportCols as the default-branch reads select
// them, from a lateral named cr: diff_coverage is the one heavy column, and
// nothing that reads these needs it.
var defaultBranchCols = func() string {
	var cols []string
	for c := range strings.SplitSeq(commitReportCols, ",") {
		c = strings.TrimSpace(c)
		if c == "diff_coverage" {
			cols = append(cols, "NULL::jsonb")
		} else {
			cols = append(cols, "cr."+c)
		}
	}
	return strings.Join(cols, ", ")
}()

// DefaultBranchReports walks each repo's index lateral, all in one round
// trip.
func (s *Store) DefaultBranchReports(ctx context.Context, repoIDs []int64, limit int) (map[int64][]*store.CommitReport, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+defaultBranchCols+` FROM repos r CROSS JOIN LATERAL (
			SELECT * FROM commit_reports
			WHERE repo_id = r.id AND branch = r.default_branch AND pr_id = ''
			ORDER BY id DESC LIMIT $2
		) cr
		WHERE r.id = ANY($1)
		ORDER BY cr.repo_id, cr.id DESC`, repoIDs, limitArg(limit))
	if err != nil {
		return nil, err
	}
	reports, err := collect(rows, s.scanCommitReport)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]*store.CommitReport)
	for _, cr := range reports {
		out[cr.RepoID] = append(out[cr.RepoID], cr)
	}
	return out, nil
}

// DefaultBranchStandings finds each repo's standing at the first moment,
// the newest id seen by then; every report after it has a higher id (none
// seen by then does), so the rest is a range scan on the index rather than
// a walk of the repo's whole history. Each of those reports belongs to the
// first moment at or after it, and only the newest of a moment's comes
// back; a moment none landed in keeps the one before it.
func (s *Store) DefaultBranchStandings(ctx context.Context, repoIDs []int64, at []time.Time) (map[int64][]*store.CommitReport, error) {
	out := map[int64][]*store.CommitReport{}
	if len(at) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT cr.moment, `+defaultBranchCols+` FROM repos r
		LEFT JOIN LATERAL (
			SELECT id FROM commit_reports
			WHERE repo_id = r.id AND branch = r.default_branch AND pr_id = ''
			  AND created_at <= ($2::timestamptz[])[1]
			ORDER BY id DESC LIMIT 1
		) standing ON true
		CROSS JOIN LATERAL (
			SELECT 1::bigint AS moment, * FROM commit_reports WHERE id = standing.id
			UNION ALL
			(SELECT DISTINCT ON (moment) * FROM (
				SELECT (SELECT min(m.i) FROM unnest($2::timestamptz[]) WITH ORDINALITY m(at, i)
				        WHERE m.at >= c.created_at) AS moment, c.*
				FROM commit_reports c
				WHERE c.repo_id = r.id AND c.branch = r.default_branch AND c.pr_id = ''
				  AND c.id > coalesce(standing.id, 0)
			) later WHERE moment IS NOT NULL ORDER BY moment, id DESC)
		) cr
		WHERE r.id = ANY($1)`, repoIDs, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var moment int64
		cr, err := s.scanCommitReport(momentRow{rows, &moment})
		if err != nil {
			return nil, err
		}
		standings := out[cr.RepoID]
		if standings == nil {
			standings = make([]*store.CommitReport, len(at))
			out[cr.RepoID] = standings
		}
		standings[moment-1] = cr
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, standings := range out {
		for i := 1; i < len(standings); i++ {
			if standings[i] == nil {
				standings[i] = standings[i-1]
			}
		}
	}
	return out, nil
}

// momentRow scans a row that leads with the moment it answers before the
// commit report's own columns.
type momentRow struct {
	rowScanner
	moment *int64
}

func (r momentRow) Scan(dest ...any) error {
	return r.rowScanner.Scan(append([]any{r.moment}, dest...)...)
}

func (s *Store) scanCommitReport(row rowScanner) (*store.CommitReport, error) {
	var cr store.CommitReport
	var diffCov, gate []byte
	var uploadID *int64
	err := row.Scan(&cr.ID, &cr.RepoID, &cr.CommitSHA, &cr.Branch, &cr.PRID, &cr.TotalPct,
		&cr.CoveredStmts, &cr.TotalStmts, &cr.GateFailed, &cr.GateBasePct, &gate, &diffCov, &cr.PartCount, &uploadID,
		&cr.CarriedUploadIDs, &cr.CreatedAt, &cr.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if uploadID != nil {
		cr.UploadID = *uploadID
	}
	if len(cr.CarriedUploadIDs) == 0 {
		cr.CarriedUploadIDs = nil // an empty array reads back as the zero value
	}
	if len(diffCov) > 0 {
		if err := json.Unmarshal(diffCov, &cr.DiffCoverage); err != nil {
			return nil, fmt.Errorf("commit report %d: bad diff_coverage: %w", cr.ID, err)
		}
	}
	if cr.Gate, err = unmarshalGate(gate); err != nil {
		return nil, fmt.Errorf("commit report %d: bad gate: %w", cr.ID, err)
	}
	return &cr, nil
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
