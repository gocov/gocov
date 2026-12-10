package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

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
