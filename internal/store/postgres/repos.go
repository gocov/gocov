package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/store"
)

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
