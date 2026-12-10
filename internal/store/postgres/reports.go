package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/store"
)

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
