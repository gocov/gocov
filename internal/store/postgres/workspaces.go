package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/forge"
	"github.com/gocov/gocov/internal/store"
)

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
	case forge.Bitbucket:
		bb = w.Grant
	case forge.GitLab:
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

func (s *Store) SetWorkspaceGrant(ctx context.Context, workspaceID int64, forgeName string, g store.Grant) error {
	return s.setWorkspaceGrant(ctx, s.pool, workspaceID, forgeName, g)
}

// setGrantSQL is the narrow grant write per forge: each forge's grant
// has its own columns, and the forge guard keeps a grant from landing on
// another forge's workspace.
var setGrantSQL = map[string]string{
	forge.Bitbucket: `
		UPDATE workspaces SET bitbucket_grant_account = $2,
			bitbucket_refresh_token = $3, bitbucket_grant_broken = $4
		WHERE id = $1 AND forge = 'bitbucket'`,
	forge.GitLab: `
		UPDATE workspaces SET gitlab_grant_account = $2,
			gitlab_refresh_token = $3, gitlab_grant_broken = $4
		WHERE id = $1 AND forge = 'gitlab'`,
}

func (s *Store) setWorkspaceGrant(ctx context.Context, q querier, workspaceID int64, forgeName string, g store.Grant) error {
	sql, ok := setGrantSQL[forgeName]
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
	forge.Bitbucket: `
		UPDATE workspaces SET bitbucket_grant_broken = TRUE
		WHERE id = $1 AND forge = 'bitbucket' AND bitbucket_grant_account = $2
			AND bitbucket_grant_account <> '' AND bitbucket_refresh_token <> ''`,
	forge.GitLab: `
		UPDATE workspaces SET gitlab_grant_broken = TRUE
		WHERE id = $1 AND forge = 'gitlab' AND gitlab_grant_account = $2
			AND gitlab_grant_account <> '' AND gitlab_refresh_token <> ''`,
}

func (s *Store) MarkWorkspaceGrantBroken(ctx context.Context, workspaceID int64, forgeName, account string) error {
	sql, ok := markGrantBrokenSQL[forgeName]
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
	var forgeName, prefix string
	if err := tx.QueryRow(ctx,
		`SELECT forge, prefix FROM workspaces WHERE id = $1`, id).Scan(&forgeName, &prefix); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		return err
	}
	lo, hi := prefixRange(prefix)
	if _, err := tx.Exec(ctx,
		`DELETE FROM repos WHERE forge = $1 AND `+underPrefix, forgeName, lo, hi); err != nil {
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

func (s *Store) WorkspaceByPrefix(ctx context.Context, forgeName, prefix string) (*store.Workspace, error) {
	return s.workspaceByPrefix(ctx, s.pool, forgeName, prefix)
}

func (s *Store) workspaceByPrefix(ctx context.Context, q querier, forgeName, prefix string) (*store.Workspace, error) {
	return s.scanWorkspace(q.QueryRow(ctx,
		`SELECT `+workspaceCols+` FROM workspaces WHERE forge = $1 AND prefix = $2`, forgeName, prefix))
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

// grantTx binds a refresh's token read and rotated-token write to one
// locked transaction. It satisfies store.GrantTx.
type grantTx struct {
	s  *Store
	tx pgx.Tx
}

func (g *grantTx) WorkspaceByPrefix(ctx context.Context, forgeName, prefix string) (*store.Workspace, error) {
	return g.s.workspaceByPrefix(ctx, g.tx, forgeName, prefix)
}

func (g *grantTx) SetWorkspaceGrant(ctx context.Context, workspaceID int64, forgeName string, grant store.Grant) error {
	return g.s.setWorkspaceGrant(ctx, g.tx, workspaceID, forgeName, grant)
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
	case forge.Bitbucket:
		w.Grant, sealed = bb, sealedRefresh
	case forge.GitLab:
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
